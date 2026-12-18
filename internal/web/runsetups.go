package web

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
)

// Build with parameters, and the setups saved from it: the project's build default (what "Build now" runs) and
// named templates that fill the form when picked.

// runForm is what the Build with parameters form shows.
type runForm struct {
	Ref         string
	Note        string
	RunTests    bool
	Suites      []string
	Filter      string
	RunBuild    bool
	Kind        engine.BuildKind
	Targets     []engine.Target
	AutoPublish bool
	CredGit     string
	CredWebhook string
	CredItch    string
	CredEnv     []string
}

// formFromConfig is the form filled from the project's Configure settings.
func formFromConfig(c model.Config) runForm {
	f := runForm{
		RunTests: c.Test.Enabled, Suites: append([]string{}, c.Test.Suites...),
		RunBuild: c.Build.Enabled, Kind: c.Build.Kind, Targets: c.Build.Targets, AutoPublish: true,
		CredGit: c.GitCredential, CredWebhook: c.WebhookCredential, CredEnv: c.Credentials,
	}
	if c.Test.DotnetSolution != "" {
		f.Suites = append([]string{"dotnet"}, f.Suites...)
	}
	return f
}

// formFromParams is the form filled from saved run parameters; anything they leave empty comes from the config.
func formFromParams(c model.Config, p model.JobParams) runForm {
	f := formFromConfig(c)
	f.Ref, f.Note, f.Filter = p.Ref, p.Note, p.Filter
	f.RunTests, f.RunBuild, f.AutoPublish = !p.SkipTests, !p.SkipBuild, !p.NoPublish
	if len(p.Suites) > 0 {
		f.Suites = p.Suites
	}
	if p.Kind != "" {
		f.Kind = p.Kind
	}
	if len(p.Targets) > 0 {
		f.Targets = p.Targets
	}
	if rc := p.Creds; rc != nil {
		f.CredGit, f.CredWebhook, f.CredItch, f.CredEnv = rc.Git, rc.Webhook, rc.Itch, rc.Env
	}
	return f
}

// parseRunForm reads the Build with parameters form.
func (s *Server) parseRunForm(r *http.Request) (model.JobParams, error) {
	r.ParseForm()
	p := model.JobParams{
		Ref:       strings.TrimSpace(r.FormValue("ref")),
		Kind:      engine.BuildKind(r.FormValue("kind")),
		SkipTests: r.FormValue("runTests") != "on",
		SkipBuild: r.FormValue("runBuild") != "on",
		Suites:    r.Form["suites"],
		Filter:    strings.TrimSpace(r.FormValue("filter")),
		NoPublish: r.FormValue("autoPublish") != "on",
		Note:      strings.TrimSpace(r.FormValue("note")),
	}
	for _, t := range r.Form["targets"] {
		p.Targets = append(p.Targets, engine.Target(t))
	}
	if r.FormValue("credsSet") != "" {
		p.Creds = &model.RunCredentials{
			Git:     r.FormValue("credGit"),
			Webhook: r.FormValue("credWebhook"),
			Itch:    r.FormValue("credItch"),
			Env:     r.Form["credEnv"],
		}
		for _, n := range p.Creds.Names() {
			if !s.Vault.Has(n) {
				return p, fmt.Errorf("credential %s does not exist", n)
			}
		}
	}
	if !p.SkipBuild && len(p.Targets) == 0 {
		return p, errors.New("pick at least one target, or untick Build")
	}
	if p.Kind == engine.KindCompile {
		p.NoPublish = true
	}
	return p, nil
}

// buildForm shows Build with parameters, filled from ?template=, else the build default, else Configure.
// ?from=config starts from Configure even when a default is saved.
func (s *Server) buildForm(w http.ResponseWriter, r *http.Request) {
	p, e, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	cfg := p.Config
	selected := "config"
	form := formFromConfig(cfg)
	if id := r.URL.Query().Get("template"); id != "" {
		if t, ok := cfg.Template(id); ok {
			form, selected = formFromParams(cfg, t.Params), t.ID
		}
	} else if cfg.DefaultRun != nil && r.URL.Query().Get("from") != "config" {
		form, selected = formFromParams(cfg, cfg.DefaultRun.Params), "default"
	}
	creds, _ := s.Vault.List()
	hasItch := false
	for _, d := range cfg.Publish {
		hasItch = hasItch || d.Type == "itch"
	}
	s.render(w, r, "build", "Build with parameters", "home", map[string]any{
		"P": p, "Caps": s.withTargets(p, e), "Kinds": engine.Kinds, "Credentials": creds, "HasItch": hasItch,
		"F": form, "Selected": selected, "Default": cfg.DefaultRun, "Templates": cfg.Templates,
	})
}

// buildStart starts a run: from the form, or (quick) from the build default or Configure. Quick buttons may pick
// a kind on top.
func (s *Server) buildStart(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.ParseForm()
	var params model.JobParams
	if r.FormValue("quick") == "" {
		var err error
		if params, err = s.parseRunForm(r); err != nil {
			redirectErr(w, r, fmt.Sprintf("/projects/%d/build", p.ID), err)
			return
		}
	} else {
		if d := p.Config.DefaultRun; d != nil {
			params = d.Params
		}
		if k := r.FormValue("kind"); k != "" {
			params.Kind = engine.BuildKind(k)
			if params.SkipBuild && engine.BuildKind(k) != "" {
				params.SkipBuild = false // a quick kind button means "build"
			}
		}
		if params.Kind == engine.KindCompile {
			params.NoPublish = true
		}
	}
	j, err := s.Store.CreateJob(p.ID, model.JobPipeline, params, actor(r))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.Store.Audit(actor(r), "start build", p.ID, fmt.Sprintf("#%d", j.Number))
	s.Queue.Wake()
	redirect(w, r, fmt.Sprintf("/projects/%d/jobs/%d", p.ID, j.Number), "")
}

func (s *Server) saveDefaultRun(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	back := fmt.Sprintf("/projects/%d/build", p.ID)
	params, err := s.parseRunForm(r)
	if err != nil {
		redirectErr(w, r, back, err)
		return
	}
	p.Config.DefaultRun = &model.RunTemplate{ID: "default", Name: "Build default", Params: params, SavedAt: time.Now()}
	if err := s.Store.UpdateProject(&p); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.Store.Audit(actor(r), "save build default", p.ID, summary(params))
	redirect(w, r, back, "Saved as build default")
}

func (s *Server) deleteDefaultRun(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	p.Config.DefaultRun = nil
	s.Store.UpdateProject(&p)
	s.Store.Audit(actor(r), "remove build default", p.ID, "")
	redirect(w, r, fmt.Sprintf("/projects/%d/build", p.ID), "Build default removed")
}

func (s *Server) saveTemplate(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	back := fmt.Sprintf("/projects/%d/build", p.ID)
	params, err := s.parseRunForm(r)
	if err != nil {
		redirectErr(w, r, back, err)
		return
	}
	name := strings.TrimSpace(r.FormValue("templateName"))
	if name == "" {
		name = summary(params)
	}
	if len([]rune(name)) > 80 {
		name = string([]rune(name)[:80])
	}
	t := model.RunTemplate{ID: newTemplateID(p.Config.Templates), Name: name, Params: params, SavedAt: time.Now()}
	p.Config.Templates = append(p.Config.Templates, t)
	if err := s.Store.UpdateProject(&p); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.Store.Audit(actor(r), "save build template", p.ID, name)
	redirect(w, r, back+"?template="+t.ID, "Saved as template: "+name)
}

func (s *Server) deleteTemplate(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	id := r.PathValue("tid")
	t, found := p.Config.Template(id)
	if !found {
		http.NotFound(w, r)
		return
	}
	var keep []model.RunTemplate
	for _, x := range p.Config.Templates {
		if x.ID != id {
			keep = append(keep, x)
		}
	}
	p.Config.Templates = keep
	s.Store.UpdateProject(&p)
	s.Store.Audit(actor(r), "delete build template", p.ID, t.Name)
	redirect(w, r, fmt.Sprintf("/projects/%d/build", p.ID), "Template deleted: "+t.Name)
}

// summary names a setup when the user gives no name: "release · windows, webgl · main".
func summary(p model.JobParams) string {
	var parts []string
	if p.SkipBuild {
		parts = append(parts, "tests only")
	} else {
		k := string(p.Kind)
		if k == "" {
			k = "build"
		}
		ts := make([]string, len(p.Targets))
		for i, t := range p.Targets {
			ts[i] = string(t)
		}
		parts = append(parts, k+" · "+strings.Join(ts, ", "))
	}
	if p.Ref != "" {
		parts = append(parts, p.Ref)
	}
	return strings.Join(parts, " · ")
}

// newTemplateID makes a template id from the time, unique among the project's templates: two saved in the same
// millisecond (an agent and a person, or a quick double save) must not share one, or deleting one deletes both.
func newTemplateID(existing []model.RunTemplate) string {
	n := time.Now().UnixMilli()
	for {
		id := fmt.Sprintf("t%d", n)
		taken := false
		for _, t := range existing {
			taken = taken || t.ID == id
		}
		if !taken {
			return id
		}
		n++
	}
}
