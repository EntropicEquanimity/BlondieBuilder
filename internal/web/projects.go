package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/inspect"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/publish"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
)

// ---- home ----

type projectRow struct {
	P           model.Project
	EngineName  string
	Recent      []model.Job // newest first, pipeline jobs only, up to 5
	Last        *model.Job
	LastSuccess *time.Time
	LastFailure *time.Time
	Active      bool
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	projects, err := s.Store.ListProjects()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	var rows []projectRow
	for _, p := range projects {
		row := projectRow{P: p, EngineName: p.Engine}
		if e, ok := engine.Get(p.Engine); ok {
			row.EngineName = e.Name()
		}
		jobs, _ := s.Store.ListJobs(p.ID, 60)
		for i := range jobs {
			j := jobs[i]
			if j.Type != model.JobPipeline {
				continue
			}
			if !j.State.Done() {
				row.Active = true
			}
			if len(row.Recent) < 5 {
				row.Recent = append(row.Recent, j)
			}
			if row.Last == nil && j.State.Done() {
				row.Last = &jobs[i]
			}
			if j.EndedAt != nil && (j.State == model.Succeeded || j.State == model.Unstable) && row.LastSuccess == nil {
				row.LastSuccess = j.EndedAt
			}
			if j.EndedAt != nil && j.State == model.Failed && row.LastFailure == nil {
				row.LastFailure = j.EndedAt
			}
		}
		rows = append(rows, row)
	}
	s.render(w, r, "home", "Dashboard", "home", map[string]any{"Rows": rows})
}

// ---- project page ----

type buildRow struct {
	B        model.Build
	Playable bool
	Dests    []model.Destination
}

type stageView struct {
	Columns []string
	Rows    []stageRow
}

type stageRow struct {
	Job   model.Job
	Cells []*model.Stage
}

func (s *Server) loadProject(w http.ResponseWriter, r *http.Request) (model.Project, engine.Engine, bool) {
	id, ok := pathID(r, "id")
	if !ok {
		http.NotFound(w, r)
		return model.Project{}, nil, false
	}
	p, err := s.Store.GetProject(id)
	if err != nil {
		http.NotFound(w, r)
		return model.Project{}, nil, false
	}
	e, ok := engine.Get(p.Engine)
	if !ok {
		http.Error(w, "engine "+p.Engine+" is not available in this version", 500)
		return p, nil, false
	}
	return p, e, true
}

func playableTargets(e engine.Engine) map[engine.Target]bool {
	out := map[engine.Target]bool{}
	for _, t := range e.Capabilities().Targets {
		if t.Playable {
			out[t.ID] = true
		}
	}
	return out
}

func (s *Server) buildRows(p model.Project, e engine.Engine, builds []model.Build) []buildRow {
	playable := playableTargets(e)
	var rows []buildRow
	for _, b := range builds {
		row := buildRow{B: b, Playable: playable[b.Target] && b.DeletedAt == nil}
		for _, d := range p.Config.Publish {
			if d.Accepts(b.Target, b.Kind) {
				row.Dests = append(row.Dests, d)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func (s *Server) projectPage(w http.ResponseWriter, r *http.Request) {
	p, e, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	jobs, _ := s.Store.ListJobs(p.ID, 40)
	var pipelineJobs []model.Job
	for _, j := range jobs {
		if j.Type == model.JobPipeline && len(pipelineJobs) < 10 {
			pipelineJobs = append(pipelineJobs, j)
		}
	}
	ids := make([]int64, len(pipelineJobs))
	for i, j := range pipelineJobs {
		ids[i] = j.ID
	}
	stages, _ := s.Store.StagesForJobs(ids...)

	// Columns: every stage name seen, ordered by where it usually sits.
	pos := map[string]int{}
	order := map[string]int{}
	n := 0
	for _, j := range pipelineJobs {
		for _, st := range stages[j.ID] {
			if _, seen := pos[st.Name]; !seen {
				pos[st.Name] = st.Idx
				order[st.Name] = n
				n++
			}
		}
	}
	cols := make([]string, 0, len(pos))
	for name := range pos {
		cols = append(cols, name)
	}
	sort.Slice(cols, func(a, b int) bool {
		if ra, rb := stageRank(cols[a]), stageRank(cols[b]); ra != rb {
			return ra < rb
		}
		if pos[cols[a]] != pos[cols[b]] {
			return pos[cols[a]] < pos[cols[b]]
		}
		return order[cols[a]] < order[cols[b]]
	})
	sv := stageView{Columns: cols}
	for _, j := range pipelineJobs {
		row := stageRow{Job: j, Cells: make([]*model.Stage, len(cols))}
		for _, st := range stages[j.ID] {
			for ci, c := range cols {
				if c == st.Name {
					stc := st
					row.Cells[ci] = &stc
				}
			}
		}
		sv.Rows = append(sv.Rows, row)
	}
	builds, _ := s.Store.LiveBuilds(p.ID)
	if len(builds) > 12 {
		builds = builds[:12]
	}
	s.render(w, r, "project", p.Name, "home", map[string]any{
		"P": p, "Engine": e, "Jobs": jobs, "Stages": sv, "Builds": s.buildRows(p, e, builds),
		"Kind": p.Config.Build.Kind, "Targets": p.Config.Build.Targets,
	})
}

// stageRank orders stage-view columns by pipeline phase, so a run that skipped a phase does not reorder them.
func stageRank(name string) int {
	switch {
	case name == "Checkout":
		return 0
	case strings.HasPrefix(name, "Test: "):
		return 2
	case strings.HasPrefix(name, "Build: "):
		return 4
	case strings.HasPrefix(name, "Publish"):
		return 6
	}
	return 3 // script steps sit between the phases; their position breaks ties
}

// ---- configure ----

type configForm struct {
	P           model.Project
	New         bool
	Engines     []engine.Engine
	Engine      engine.Engine
	Caps        engine.Capabilities
	Kinds       []engine.KindInfo
	Credentials []secrets.Meta
	Missing     []string
	Publishers  []publish.Publisher
	SettingsTxt string
	ConfigJSON  string
}

// withTargets returns the engine's capabilities with the project's own builds added to the targets, for the forms.
func (s *Server) withTargets(p model.Project, e engine.Engine) engine.Capabilities {
	caps := e.Capabilities()
	caps.Targets = s.Exec.Targets(p, e)
	return caps
}

func (s *Server) projectForm(w http.ResponseWriter, r *http.Request) {
	var p model.Project
	isNew := r.PathValue("id") == ""
	if isNew {
		engines := engine.All()
		p = model.Project{Branch: "main", Engine: engines[0].ID(), Config: pipeline.DefaultConfig(engines[0])}
	} else {
		var ok bool
		if p, _, ok = s.loadProject(w, r); !ok {
			return
		}
	}
	e, _ := engine.Get(p.Engine)
	creds, _ := s.Vault.List()
	f := configForm{P: p, New: isNew, Engines: engine.All(), Engine: e, Caps: s.withTargets(p, e), Kinds: engine.Kinds,
		Credentials: creds, Publishers: publish.All(), SettingsTxt: settingsText(p.Config.Settings)}
	for _, name := range pipeline.CredentialsUsedBy(p.Config) {
		if !s.Vault.Has(name) {
			f.Missing = append(f.Missing, name)
		}
	}
	b, _ := json.MarshalIndent(p.Config, "", "  ")
	f.ConfigJSON = string(b)
	title := "Configure " + p.Name
	if isNew {
		title = "New project"
	}
	s.render(w, r, "configure", title, "home", f)
}

func (s *Server) projectSave(w http.ResponseWriter, r *http.Request) {
	isNew := r.PathValue("id") == ""
	var p model.Project
	if !isNew {
		var ok bool
		if p, _, ok = s.loadProject(w, r); !ok {
			return
		}
	}
	r.ParseForm()
	engineID := r.FormValue("engine")
	e, ok := engine.Get(engineID)
	if !ok {
		http.Error(w, "unknown engine", 400)
		return
	}
	if isNew || p.Engine != engineID {
		keep := p.Config
		p.Config = pipeline.DefaultConfig(e)
		p.Config.Publish, p.Config.Steps = keep.Publish, keep.Steps
	}
	p.Name = strings.TrimSpace(r.FormValue("name"))
	p.Engine = engineID
	p.Repo = strings.TrimSpace(r.FormValue("repo"))
	p.Branch = strings.TrimSpace(r.FormValue("branch"))
	p.Subdir = strings.Trim(strings.TrimSpace(strings.ReplaceAll(r.FormValue("subdir"), "\\", "/")), "/")
	c := &p.Config
	c.KeepBuilds = atoi(r.FormValue("keepBuilds"), 10)
	c.TimeoutMinutes = atoi(r.FormValue("timeoutMinutes"), model.DefaultTimeoutMinutes)
	c.GitCredential = r.FormValue("gitCredential")
	c.WebhookCredential = r.FormValue("webhookCredential")
	c.Credentials = r.Form["credentials"]
	c.Test = model.TestConfig{
		Enabled:           r.FormValue("testEnabled") == "on",
		Suites:            r.Form["suites"],
		Filter:            strings.TrimSpace(r.FormValue("testFilter")),
		NoGraphics:        r.FormValue("noGraphics") == "on",
		DotnetSolution:    strings.TrimSpace(strings.ReplaceAll(r.FormValue("dotnetSolution"), "\\", "/")),
		ContinueOnFailure: r.FormValue("continueOnFailure") == "on",
	}
	c.Build = model.BuildConfig{
		Enabled:   r.FormValue("buildEnabled") == "on",
		Kind:      engine.BuildKind(r.FormValue("kind")),
		Profile:   strings.TrimSpace(r.FormValue("profile")),
		ExtraArgs: strings.TrimSpace(r.FormValue("extraArgs")),
	}
	for _, t := range r.Form["targets"] {
		c.Build.Targets = append(c.Build.Targets, engine.Target(t))
	}
	c.Settings = parseSettings(r.FormValue("engineSettings"))

	back := "/projects/new"
	if !isNew {
		back = fmt.Sprintf("/projects/%d/configure", p.ID)
	}
	if err := validateProject(p); err != nil {
		redirectErr(w, r, back, err)
		return
	}
	// A new project with no folder given: look inside the repository for it.
	var found *inspect.Result
	var inspectErr error
	if isNew && p.Subdir == "" {
		token := ""
		if p.Config.GitCredential != "" {
			token, _ = s.Vault.Value(p.Config.GitCredential)
		}
		res, err := inspect.Repo(r.Context(), p.Repo, p.Branch, "", token, pipeline.EngineSettings(s.Store))
		if err != nil {
			// Save anyway (a private repository may need a token added later) and say what went wrong.
			inspectErr = err
		} else {
			p.Subdir, found = res.Folder, &res
		}
	}
	var err error
	if isNew {
		err = s.Store.CreateProject(&p)
	} else {
		err = s.Store.UpdateProject(&p)
	}
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			err = errors.New("another project already has that name")
		}
		redirectErr(w, r, back, err)
		return
	}
	s.Store.Audit(actor(r), map[bool]string{true: "create project", false: "configure project"}[isNew], p.ID, p.Name)
	to := fmt.Sprintf("/projects/%d/configure", p.ID)
	if inspectErr != nil {
		http.Redirect(w, r, to+"?ok="+urlEscape(T(s.lang(r), "Saved"))+"&err="+urlEscape(T(s.lang(r), "Could not look inside the repository")+": "+inspectErr.Error()), http.StatusSeeOther)
		return
	}
	if found != nil {
		msg := fmt.Sprintf("%s: %s %s · %s", T(s.lang(r), "Saved. Found the project"), found.EngineName, found.Found.Version, folderLabel(found.Folder))
		to += "?ok=" + urlEscape(msg)
		if len(found.Found.Warnings) > 0 || len(found.Others) > 0 {
			warn := strings.Join(found.Found.Warnings, " · ")
			if len(found.Others) > 0 {
				warn = strings.TrimPrefix(warn+" · "+T(s.lang(r), "More projects in this repository:")+" "+strings.Join(found.Others, ", "), " · ")
			}
			to += "&err=" + urlEscape(warn)
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	redirect(w, r, to, "Saved")
}

func validateProject(p model.Project) error {
	switch {
	case p.Name == "":
		return errors.New("the project needs a name")
	case p.Repo == "":
		return errors.New("the project needs a repository (a Git URL or a local folder)")
	case p.Branch == "":
		return errors.New("the project needs a branch")
	case p.Config.Build.Enabled && len(p.Config.Build.Targets) == 0:
		return errors.New("pick at least one build target, or turn the Build stage off")
	case strings.Contains(p.Subdir, ".."):
		return errors.New("the project folder must be inside the repository")
	}
	if _, ok := engine.LookupKind(p.Config.Build.Kind); p.Config.Build.Enabled && !ok {
		return errors.New("pick a build kind")
	}
	return nil
}

func (s *Server) projectDelete(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	if r.FormValue("confirm") != p.Name {
		redirectErr(w, r, fmt.Sprintf("/projects/%d/configure", p.ID), errors.New("type the project name to confirm deleting it"))
		return
	}
	builds, _ := s.Store.LiveBuilds(p.ID)
	for _, b := range builds {
		os.RemoveAll(b.Path)
	}
	os.RemoveAll(s.Exec.WorkspaceDir(p))
	os.RemoveAll(s.Exec.EngineCacheDir(p))
	if err := s.Store.DeleteProject(p.ID); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.Store.Audit(actor(r), "delete project", p.ID, p.Name)
	redirect(w, r, "/", "Deleted: "+p.Name)
}

// exported is the JSON export format.
type exported struct {
	Name   string       `json:"name"`
	Engine string       `json:"engine"`
	Repo   string       `json:"repo"`
	Branch string       `json:"branch"`
	Subdir string       `json:"subdir,omitempty"`
	Config model.Config `json:"config"`
}

func (s *Server) projectExport(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.blondiebuilder.json"`, safeFile(p.Name)))
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(exported{p.Name, p.Engine, p.Repo, p.Branch, p.Subdir, p.Config})
}

func (s *Server) projectImport(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	back := fmt.Sprintf("/projects/%d/configure", p.ID)
	var in exported
	dec := json.NewDecoder(strings.NewReader(r.FormValue("json")))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		// Also accept a bare config object.
		var cfg model.Config
		d2 := json.NewDecoder(strings.NewReader(r.FormValue("json")))
		d2.DisallowUnknownFields()
		if err2 := d2.Decode(&cfg); err2 != nil {
			redirectErr(w, r, back, fmt.Errorf("not a BlondieBuilder export: %v", err))
			return
		}
		in.Config = cfg
	}
	p.Config = in.Config
	if in.Repo != "" {
		p.Repo, p.Branch, p.Subdir = in.Repo, in.Branch, in.Subdir
	}
	if in.Engine != "" {
		if _, ok := engine.Get(in.Engine); !ok {
			redirectErr(w, r, back, fmt.Errorf("unknown engine %q", in.Engine))
			return
		}
		p.Engine = in.Engine
	}
	if err := validateProject(p); err != nil {
		redirectErr(w, r, back, err)
		return
	}
	if err := s.Store.UpdateProject(&p); err != nil {
		redirectErr(w, r, back, err)
		return
	}
	s.Store.Audit(actor(r), "import project config", p.ID, p.Name)
	redirect(w, r, back, "Imported")
}

// ---- destinations ----

func (s *Server) destForm(w http.ResponseWriter, r *http.Request) {
	p, e, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	var d model.Destination
	if id := r.PathValue("dest"); id != "" {
		if d, ok = p.Config.Destination(id); !ok {
			http.NotFound(w, r)
			return
		}
	} else {
		d = model.Destination{Type: r.URL.Query().Get("type"), Mode: model.ModeAsk,
			Kinds: []engine.BuildKind{engine.KindRelease}, Settings: map[string]string{}}
	}
	pub, ok := publish.Get(d.Type)
	if !ok {
		http.Error(w, "unknown destination type", 400)
		return
	}
	creds, _ := s.Vault.List()
	s.render(w, r, "destination", "Destination", "home", map[string]any{
		"P": p, "D": d, "Pub": pub, "Caps": s.withTargets(p, e), "Kinds": engine.Kinds, "Credentials": creds,
		"IsNew": r.PathValue("dest") == "",
	})
}

func (s *Server) destSave(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.ParseForm()
	pub, ok := publish.Get(r.FormValue("type"))
	if !ok {
		http.Error(w, "unknown destination type", 400)
		return
	}
	d := model.Destination{
		ID:          r.FormValue("id"),
		Name:        strings.TrimSpace(r.FormValue("name")),
		Type:        pub.ID(),
		Mode:        r.FormValue("mode"),
		Settings:    map[string]string{},
		Credentials: r.Form["credentials"],
	}
	for _, t := range r.Form["targets"] {
		d.Targets = append(d.Targets, engine.Target(t))
	}
	for _, k := range r.Form["kinds"] {
		d.Kinds = append(d.Kinds, engine.BuildKind(k))
	}
	for _, f := range pub.Fields() {
		v := strings.TrimSpace(r.FormValue("f_" + f.Key))
		if f.Multiline {
			v = strings.ReplaceAll(r.FormValue("f_"+f.Key), "\r\n", "\n")
		}
		if v != "" {
			d.Settings[f.Key] = v
		} else if f.Required {
			redirectErr(w, r, fmt.Sprintf("/projects/%d/publish/new?type=%s", p.ID, pub.ID()), fmt.Errorf("%s is required", f.Label))
			return
		}
	}
	if d.Name == "" {
		d.Name = pub.Name()
	}
	if d.Mode != model.ModeAuto && d.Mode != model.ModeNotify {
		d.Mode = model.ModeAsk
	}
	if d.ID == "" {
		d.ID = fmt.Sprintf("%s-%d", pub.ID(), time.Now().UnixMilli()%1_000_000)
		p.Config.Publish = append(p.Config.Publish, d)
	} else {
		found := false
		for i := range p.Config.Publish {
			if p.Config.Publish[i].ID == d.ID {
				p.Config.Publish[i] = d
				found = true
			}
		}
		if !found {
			http.NotFound(w, r)
			return
		}
	}
	if err := s.Store.UpdateProject(&p); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.Store.Audit(actor(r), "save destination", p.ID, d.Name+" ("+d.Mode+")")
	redirect(w, r, fmt.Sprintf("/projects/%d/configure#publish", p.ID), "Destination saved")
}

func (s *Server) destDelete(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	id := r.PathValue("dest")
	var keep []model.Destination
	for _, d := range p.Config.Publish {
		if d.ID != id {
			keep = append(keep, d)
		}
	}
	p.Config.Publish = keep
	s.Store.UpdateProject(&p)
	s.Store.Audit(actor(r), "delete destination", p.ID, id)
	redirect(w, r, fmt.Sprintf("/projects/%d/configure#publish", p.ID), "Destination removed")
}

// ---- steps ----

func (s *Server) stepForm(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	idx := -1
	step := model.Step{When: model.StepBeforeBuild, Enabled: true, Shell: "cmd"}
	if v := r.PathValue("idx"); v != "" {
		i, err := strconv.Atoi(v)
		if err != nil || i < 0 || i >= len(p.Config.Steps) {
			http.NotFound(w, r)
			return
		}
		idx, step = i, p.Config.Steps[i]
	}
	creds, _ := s.Vault.List()
	s.render(w, r, "step", "Script step", "home", map[string]any{"P": p, "S": step, "Idx": idx, "Credentials": creds})
}

func (s *Server) stepSave(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.ParseForm()
	step := model.Step{
		Name:        strings.TrimSpace(r.FormValue("name")),
		When:        r.FormValue("when"),
		Shell:       r.FormValue("shell"),
		Command:     strings.ReplaceAll(r.FormValue("command"), "\r\n", "\n"),
		Credentials: r.Form["credentials"],
		Enabled:     r.FormValue("enabled") == "on",
	}
	switch step.When {
	case model.StepBeforeTests, model.StepBeforeBuild, model.StepAfterBuild:
	default:
		step.When = model.StepBeforeBuild
	}
	idx := atoi(r.FormValue("idx"), -1)
	if idx >= 0 && idx < len(p.Config.Steps) {
		p.Config.Steps[idx] = step
	} else {
		p.Config.Steps = append(p.Config.Steps, step)
	}
	s.Store.UpdateProject(&p)
	s.Store.Audit(actor(r), "save step", p.ID, step.Name)
	redirect(w, r, fmt.Sprintf("/projects/%d/configure#steps", p.ID), "Step saved")
}

func (s *Server) stepDelete(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	i, err := strconv.Atoi(r.PathValue("idx"))
	if err != nil || i < 0 || i >= len(p.Config.Steps) {
		http.NotFound(w, r)
		return
	}
	p.Config.Steps = append(p.Config.Steps[:i], p.Config.Steps[i+1:]...)
	s.Store.UpdateProject(&p)
	s.Store.Audit(actor(r), "delete step", p.ID, strconv.Itoa(i))
	redirect(w, r, fmt.Sprintf("/projects/%d/configure#steps", p.ID), "Step removed")
}

// ---- test history ----

func (s *Server) testHistory(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	name := r.URL.Query().Get("name")
	hist, _ := s.Store.CaseHistory(p.ID, name, 50)
	s.render(w, r, "tests", name, "home", map[string]any{"P": p, "Name": name, "History": hist})
}

// ---- helpers ----

func atoi(s string, def int) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return v
}

func settingsText(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, m[k])
	}
	return b.String()
}

func parseSettings(s string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(k) != "" {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func safeFile(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' || r == '"' || r == '*' || r == '?' || r == '<' || r == '>' || r == '|' || r < 32 {
			return '-'
		}
		return r
	}, s)
}

func folderLabel(f string) string {
	if f == "" {
		return "/"
	}
	return f
}
