// Package agent is BlondieBuilder for AI agents: a small set of operations that return digested, compact results
// (what failed and where, not raw logs) and can wait for a job in one call instead of polling. The MCP server and
// the command line both sit on this service, so agents and scripts see exactly the same thing.
package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/automation"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/digest"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/queue"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
)

// Service runs agent operations.
type Service struct {
	Store *store.Store
	Exec  *pipeline.Executor
	Queue *queue.Queue
	// Vault reads git tokens when an agent adds a private repository (optional).
	Vault *secrets.Vault
	// Scheduler starts automations by hand (optional).
	Scheduler *automation.Scheduler
	// BaseURL is the dashboard address, for links a person can open.
	BaseURL func() string
}

// MaxFailures is how many failing tests a summary lists in full.
const MaxFailures = 20

// ---- results ----

// ProjectInfo describes a project.
type ProjectInfo struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Engine     string    `json:"engine"`
	Branch     string    `json:"branch"`
	Targets    []string  `json:"targets"`
	Suites     []string  `json:"suites,omitempty"`
	HasDefault bool      `json:"hasDefault,omitempty"`
	Templates  []string  `json:"templates,omitempty"`
	LockedBy   string    `json:"lockedBy,omitempty"` // a person has taken control: agents can only read
	Last       *JobBrief `json:"last,omitempty"`
	Running    *JobBrief `json:"running,omitempty"`
}

// JobBrief is a one-line job.
type JobBrief struct {
	Job     int    `json:"job"`
	State   string `json:"state"`
	Kind    string `json:"kind,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Seconds int    `json:"seconds,omitempty"`
	Ago     string `json:"ago,omitempty"`
}

// JobSummary is everything an agent needs about a job, digested.
type JobSummary struct {
	Project    string       `json:"project"`
	Job        int          `json:"job"`
	Type       string       `json:"type,omitempty"` // "publish" for uploads; empty for test/build runs
	State      string       `json:"state"`
	Done       bool         `json:"done"`
	Error      string       `json:"error,omitempty"`
	Ref        string       `json:"ref,omitempty"`
	Commit     string       `json:"commit,omitempty"`
	StartedBy  string       `json:"startedBy,omitempty"`
	Seconds    int          `json:"seconds,omitempty"`
	Stages     []StageBrief `json:"stages,omitempty"`
	Tests      []SuiteBrief `json:"tests,omitempty"`
	Failures   []Failure    `json:"failures,omitempty"`
	MoreFailed int          `json:"moreFailures,omitempty"`
	Log        *digest.Log  `json:"log,omitempty"` // only when something failed
	Builds     []BuildInfo  `json:"builds,omitempty"`
	URL        string       `json:"url"`
	Next       string       `json:"next,omitempty"` // what to do now, when not obvious
}

// StageBrief is one stage.
type StageBrief struct {
	Name       string `json:"name"`
	State      string `json:"state"`
	Seconds    int    `json:"seconds,omitempty"`
	Detail     string `json:"detail,omitempty"`
	CPUSeconds int    `json:"cpuSeconds,omitempty"` // processor time of the stage's processes, all cores added up
	PeakMB     int64  `json:"peakMB,omitempty"`     // the most memory they held at once
}

// SuiteBrief is one test suite's counts.
type SuiteBrief struct {
	Suite   string `json:"suite"`
	Passed  int    `json:"passed"`
	Failed  int    `json:"failed,omitempty"`
	Skipped int    `json:"skipped,omitempty"`
	Note    string `json:"note,omitempty"`
}

// Failure is one failing test.
type Failure struct {
	Test    string           `json:"test"`
	Message string           `json:"message"`
	At      *digest.Location `json:"at,omitempty"`
	Flaky   bool             `json:"flaky,omitempty"`
}

// BuildInfo is a kept build.
type BuildInfo struct {
	ID     int64  `json:"id"`
	Job    int    `json:"job"`
	Target string `json:"target"`
	Kind   string `json:"kind"`
	Commit string `json:"commit,omitempty"`
	Size   string `json:"size"`
	// Version is the game's own version, when the engine reported it.
	Version string `json:"version,omitempty"`
	Path    string `json:"path"`
	Play    string `json:"play,omitempty"`
	// PublishTo lists destinations that take this build (publish_build asks a person to approve).
	PublishTo []string `json:"publishTo,omitempty"`
}

// TemplateInfo is a saved setup.
type TemplateInfo struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Default bool     `json:"default,omitempty"`
	Ref     string   `json:"ref,omitempty"`
	Kind    string   `json:"kind,omitempty"`
	Targets []string `json:"targets,omitempty"`
	Tests   bool     `json:"tests"`
	Build   bool     `json:"build"`
}

// ---- operations ----

// Projects lists every project with its last and running job.
func (s *Service) Projects() ([]ProjectInfo, error) {
	list, err := s.Store.ListProjects()
	if err != nil {
		return nil, err
	}
	out := make([]ProjectInfo, 0, len(list))
	for _, p := range list {
		info := ProjectInfo{ID: p.ID, Name: p.Name, Engine: p.Engine, Branch: p.Branch, LockedBy: p.LockedBy,
			Targets: targetsOf(p.Config.Build.Targets), Suites: p.Config.Test.Suites, HasDefault: p.Config.DefaultRun != nil}
		for _, t := range p.Config.Templates {
			info.Templates = append(info.Templates, t.Name)
		}
		jobs, _ := s.Store.ListJobs(p.ID, 10)
		for _, j := range jobs {
			b := brief(j)
			if !j.State.Done() && info.Running == nil {
				info.Running = &b
			}
			if j.State.Done() && info.Last == nil {
				info.Last = &b
			}
		}
		out = append(out, info)
	}
	return out, nil
}

// RunRequest starts a run. Empty fields come from the template, else the project's build default, else its
// settings.
type RunRequest struct {
	Project     string   `json:"project"`
	Template    string   `json:"template,omitempty"`
	Ref         string   `json:"ref,omitempty"`
	Kind        string   `json:"kind,omitempty"`
	Targets     []string `json:"targets,omitempty"`
	Tests       *bool    `json:"tests,omitempty"`
	Build       *bool    `json:"build,omitempty"`
	Suites      []string `json:"suites,omitempty"`
	Filter      string   `json:"filter,omitempty"`
	AutoPublish *bool    `json:"autoPublish,omitempty"`
	Note        string   `json:"note,omitempty"`
}

// Start queues a run and returns its summary.
func (s *Service) Start(req RunRequest, actor string) (JobSummary, error) {
	p, err := s.project(req.Project)
	if err != nil {
		return JobSummary{}, err
	}
	if err := s.checkControl(p); err != nil {
		return JobSummary{}, err
	}
	e, ok := engine.Get(p.Engine)
	if !ok {
		return JobSummary{}, fmt.Errorf("engine %s is not available", p.Engine)
	}
	var params model.JobParams
	switch {
	case req.Template != "":
		t, err := findTemplate(p, req.Template)
		if err != nil {
			return JobSummary{}, err
		}
		params = t.Params
	case p.Config.DefaultRun != nil:
		params = p.Config.DefaultRun.Params
	}
	if req.Ref != "" {
		params.Ref = req.Ref
	}
	if req.Kind != "" {
		if _, ok := engine.LookupKind(engine.BuildKind(req.Kind)); !ok {
			return JobSummary{}, fmt.Errorf("unknown kind %q: use compile, development, debug, profiling or release", req.Kind)
		}
		params.Kind = engine.BuildKind(req.Kind)
		params.SkipBuild = false
	}
	if len(req.Targets) > 0 {
		valid := map[engine.Target]bool{}
		var names []string
		for _, t := range s.Exec.Targets(p, e) {
			valid[t.ID] = true
			names = append(names, string(t.ID))
		}
		params.Targets = nil
		for _, t := range req.Targets {
			if !valid[engine.Target(t)] {
				return JobSummary{}, fmt.Errorf("unknown target %q for %s: use %s", t, e.Name(), strings.Join(names, ", "))
			}
			params.Targets = append(params.Targets, engine.Target(t))
		}
		params.SkipBuild = false
	}
	if req.Tests != nil {
		params.SkipTests = !*req.Tests
	}
	if req.Build != nil {
		params.SkipBuild = !*req.Build
	}
	if len(req.Suites) > 0 {
		params.Suites = req.Suites
	}
	if req.Filter != "" {
		params.Filter = req.Filter
	}
	if req.AutoPublish != nil {
		params.NoPublish = !*req.AutoPublish
	}
	if req.Note != "" {
		params.Note = req.Note
	}
	if params.Kind == engine.KindCompile {
		params.NoPublish = true
	}
	if params.SkipTests && params.SkipBuild {
		return JobSummary{}, errors.New("nothing to do: both tests and build are off")
	}
	j, err := s.Store.CreateJob(p.ID, model.JobPipeline, params, actor)
	if err != nil {
		return JobSummary{}, err
	}
	s.Store.Audit(actor, "start build", p.ID, fmt.Sprintf("#%d", j.Number))
	s.Queue.Wake()
	sum, err := s.Job(p.Name, j.Number)
	sum.Next = "queued: call wait_for_job to get the result in one call"
	return sum, err
}

// Job returns a job's digested summary; number 0 means the newest job.
func (s *Service) Job(project string, number int) (JobSummary, error) {
	p, err := s.project(project)
	if err != nil {
		return JobSummary{}, err
	}
	j, err := s.job(p, number)
	if err != nil {
		return JobSummary{}, err
	}
	return s.summarize(p, j)
}

// Wait blocks until the job ends or the timeout passes, then returns its summary.
func (s *Service) Wait(ctx context.Context, project string, number int, timeout time.Duration) (JobSummary, error) {
	p, err := s.project(project)
	if err != nil {
		return JobSummary{}, err
	}
	j, err := s.job(p, number)
	if err != nil {
		return JobSummary{}, err
	}
	deadline := time.Now().Add(timeout)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for !j.State.Done() && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return JobSummary{}, ctx.Err()
		case <-t.C:
		}
		if j, err = s.Store.GetJob(j.ID); err != nil {
			return JobSummary{}, err
		}
	}
	sum, err := s.summarize(p, j)
	if !sum.Done {
		sum.Next = fmt.Sprintf("still %s after waiting %ds: call wait_for_job again", sum.State, int(timeout.Seconds()))
	}
	return sum, err
}

// Cancel cancels a queued or running job.
func (s *Service) Cancel(project string, number int, actor string) (JobSummary, error) {
	p, err := s.project(project)
	if err != nil {
		return JobSummary{}, err
	}
	j, err := s.job(p, number)
	if err != nil {
		return JobSummary{}, err
	}
	if j.State.Done() {
		return s.summarize(p, j)
	}
	if err := s.checkControl(p); err != nil {
		return JobSummary{}, err
	}
	if err := s.Queue.Cancel(j.ID); err != nil {
		return JobSummary{}, err
	}
	s.Store.Audit(actor, "cancel job", p.ID, fmt.Sprintf("#%d", j.Number))
	return s.Wait(context.Background(), p.Name, j.Number, 15*time.Second)
}

// RerunFailed runs only a job's failed tests, on the same commit, without building.
func (s *Service) RerunFailed(project string, number int, actor string) (JobSummary, error) {
	p, err := s.project(project)
	if err != nil {
		return JobSummary{}, err
	}
	j, err := s.job(p, number)
	if err != nil {
		return JobSummary{}, err
	}
	if err := s.checkControl(p); err != nil {
		return JobSummary{}, err
	}
	fails, _ := s.Store.FailedCasesForJob(j.ID)
	if len(fails) == 0 {
		return JobSummary{}, fmt.Errorf("job #%d has no failed tests", j.Number)
	}
	runs, _ := s.Store.TestRunsForJob(j.ID)
	suiteOf := map[int64]string{}
	for _, r := range runs {
		suiteOf[r.ID] = r.Suite
	}
	params := model.JobParams{Ref: j.Commit, SkipBuild: true, NoPublish: true, Note: fmt.Sprintf("failed tests of #%d", j.Number)}
	seenSuite, seenAsm := map[string]bool{}, map[string]bool{}
	var asms []string
	for _, f := range fails {
		params.Tests = append(params.Tests, f.FullName)
		if su := suiteOf[f.TestRunID]; su != "" && !seenSuite[su] {
			seenSuite[su] = true
			params.Suites = append(params.Suites, su)
		}
		if f.Assembly != "" && !seenAsm[f.Assembly] {
			seenAsm[f.Assembly] = true
			asms = append(asms, f.Assembly)
		}
	}
	params.Filter = strings.Join(asms, ";")
	nj, err := s.Store.CreateJob(p.ID, model.JobPipeline, params, actor)
	if err != nil {
		return JobSummary{}, err
	}
	s.Store.Audit(actor, "rerun failed tests", p.ID, fmt.Sprintf("#%d as #%d", j.Number, nj.Number))
	s.Queue.Wake()
	sum, err := s.Job(p.Name, nj.Number)
	sum.Next = "queued: call wait_for_job to get the result"
	return sum, err
}

// Builds lists a project's kept builds, newest first.
func (s *Service) Builds(project string) ([]BuildInfo, error) {
	p, err := s.project(project)
	if err != nil {
		return nil, err
	}
	list, err := s.Store.LiveBuilds(p.ID)
	if err != nil {
		return nil, err
	}
	return s.buildInfos(p, list), nil
}

// Templates lists a project's build default and templates.
func (s *Service) Templates(project string) ([]TemplateInfo, error) {
	p, err := s.project(project)
	if err != nil {
		return nil, err
	}
	var out []TemplateInfo
	add := func(t model.RunTemplate, def bool) {
		out = append(out, TemplateInfo{ID: t.ID, Name: t.Name, Default: def, Ref: t.Params.Ref, Kind: string(t.Params.Kind),
			Targets: targetsOf(t.Params.Targets), Tests: !t.Params.SkipTests, Build: !t.Params.SkipBuild})
	}
	if d := p.Config.DefaultRun; d != nil {
		add(*d, true)
	}
	for _, t := range p.Config.Templates {
		add(t, false)
	}
	return out, nil
}

// TestHistory returns a test's recent results, newest first.
func (s *Service) TestHistory(project, test string) ([]map[string]any, error) {
	p, err := s.project(project)
	if err != nil {
		return nil, err
	}
	hist, err := s.Store.CaseHistory(p.ID, test, 20)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		row := map[string]any{"job": h.JobNumber, "outcome": h.Outcome}
		if h.Outcome == "failed" {
			row["message"] = digest.Message(h.Message, 2)
		}
		out = append(out, row)
	}
	return out, nil
}

// LogRequest asks for part of a job log.
type LogRequest struct {
	Project string `json:"project"`
	Job     int    `json:"job,omitempty"`
	Mode    string `json:"mode,omitempty"` // "errors" (default), "tail" or "search"
	Pattern string `json:"pattern,omitempty"`
	Stage   string `json:"stage,omitempty"` // only this stage, e.g. "Build: windows"
	Lines   int    `json:"lines,omitempty"`
}

// LogSlice is the part of a log that was asked for.
type LogSlice struct {
	Lines   []string `json:"lines"`
	Matched int      `json:"matched"` // matching lines in total (more than shown when limited)
	Total   int      `json:"total"`   // lines scanned
}

var errorish = regexp.MustCompile(`(?i)(\berror\b|exception|\bfailed\b|^FAILED|fatal|aborting)`)
var notError = regexp.MustCompile(`(?i)(\b0 errors\b|0 failed|memorysetup-|##utp:)`)

// Log returns errors, the tail, or matches from a job log, never the whole thing.
func (s *Service) Log(req LogRequest) (LogSlice, error) {
	p, err := s.project(req.Project)
	if err != nil {
		return LogSlice{}, err
	}
	j, err := s.job(p, req.Job)
	if err != nil {
		return LogSlice{}, err
	}
	limit := req.Lines
	if limit <= 0 {
		limit = 40
	}
	if limit > 400 {
		limit = 400
	}
	f, err := os.Open(s.Exec.LogPath(p.ID, j.Number))
	if err != nil {
		return LogSlice{}, fmt.Errorf("job #%d has no log yet", j.Number)
	}
	defer f.Close()
	pattern := strings.ToLower(req.Pattern)
	if req.Mode == "search" && pattern == "" {
		return LogSlice{}, errors.New("search needs a pattern")
	}
	var out LogSlice
	inStage := req.Stage == ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 256*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if name, ok := strings.CutPrefix(line, "===== "); ok && strings.HasSuffix(name, " =====") {
			if req.Stage != "" {
				inStage = strings.HasPrefix(strings.ToLower(strings.TrimSuffix(name, " =====")), strings.ToLower(req.Stage))
			}
		}
		if !inStage {
			continue
		}
		out.Total++
		var keep bool
		switch req.Mode {
		case "tail":
			keep = true
		case "search":
			keep = strings.Contains(strings.ToLower(line), pattern)
		default:
			keep = errorish.MatchString(line) && !notError.MatchString(line)
		}
		if !keep {
			continue
		}
		out.Matched++
		if len(line) > 300 {
			line = line[:300] + "…"
		}
		out.Lines = append(out.Lines, line)
		if req.Mode != "tail" && len(out.Lines) > limit {
			out.Lines = out.Lines[:limit] // errors and search keep the first matches
		}
		if req.Mode == "tail" && len(out.Lines) > limit {
			out.Lines = out.Lines[1:] // tail keeps the last lines
		}
	}
	return out, sc.Err()
}

// ---- helpers ----

func (s *Service) project(ref string) (model.Project, error) {
	ref = strings.TrimSpace(ref)
	list, err := s.Store.ListProjects()
	if err != nil {
		return model.Project{}, err
	}
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		for _, p := range list {
			if p.ID == id {
				return p, nil
			}
		}
	}
	var names []string
	for _, p := range list {
		if strings.EqualFold(p.Name, ref) {
			return p, nil
		}
		names = append(names, p.Name)
	}
	if len(list) == 1 && ref == "" {
		return list[0], nil
	}
	return model.Project{}, fmt.Errorf("no project %q; projects: %s", ref, strings.Join(names, ", "))
}

func (s *Service) job(p model.Project, number int) (model.Job, error) {
	if number > 0 {
		j, err := s.Store.GetJobByNumber(p.ID, number)
		if err != nil {
			return j, fmt.Errorf("%s has no job #%d", p.Name, number)
		}
		return j, nil
	}
	jobs, err := s.Store.ListJobs(p.ID, 1)
	if err != nil || len(jobs) == 0 {
		return model.Job{}, fmt.Errorf("%s has no jobs yet", p.Name)
	}
	return jobs[0], nil
}

func findTemplate(p model.Project, ref string) (model.RunTemplate, error) {
	if strings.EqualFold(ref, "default") && p.Config.DefaultRun != nil {
		return *p.Config.DefaultRun, nil
	}
	var names []string
	for _, t := range p.Config.Templates {
		if t.ID == ref || strings.EqualFold(t.Name, ref) {
			return t, nil
		}
		names = append(names, t.Name)
	}
	if len(names) == 0 {
		return model.RunTemplate{}, fmt.Errorf("%s has no templates", p.Name)
	}
	return model.RunTemplate{}, fmt.Errorf("no template %q; templates: %s", ref, strings.Join(names, ", "))
}

func (s *Service) summarize(p model.Project, j model.Job) (JobSummary, error) {
	sum := JobSummary{Project: p.Name, Job: j.Number, State: string(j.State), Done: j.State.Done(), Error: j.Error,
		Ref: j.Params.Ref, Commit: short(j.Commit), StartedBy: j.CreatedBy, Seconds: int(j.Duration().Seconds()),
		URL: fmt.Sprintf("%s/projects/%d/jobs/%d", strings.TrimRight(s.BaseURL(), "/"), p.ID, j.Number)}
	if j.Type == model.JobPublish {
		sum.Type = "publish"
	}
	stages, _ := s.Store.StagesForJobs(j.ID)
	for _, st := range stages[j.ID] {
		sum.Stages = append(sum.Stages, StageBrief{Name: st.Name, State: string(st.State), Seconds: int(st.Duration().Seconds()), Detail: st.Detail,
			CPUSeconds: int(st.Usage.CPU.Seconds()), PeakMB: st.Usage.PeakMemory >> 20})
	}
	runs, _ := s.Store.TestRunsForJob(j.ID)
	for _, r := range runs {
		sum.Tests = append(sum.Tests, SuiteBrief{Suite: r.Suite, Passed: r.Passed, Failed: r.Failed, Skipped: r.Skipped, Note: r.Note})
	}
	fails, _ := s.Store.FailedCasesForJob(j.ID)
	if len(fails) > 0 {
		names := make([]string, len(fails))
		for i, f := range fails {
			names[i] = f.FullName
		}
		flaky, _ := s.Store.FlakyNames(p.ID, names, 10)
		root := filepath.Join(s.Exec.WorkspaceDir(p), filepath.FromSlash(p.Subdir))
		for i, f := range fails {
			if i >= MaxFailures {
				sum.MoreFailed = len(fails) - MaxFailures
				break
			}
			sum.Failures = append(sum.Failures, Failure{Test: f.FullName, Message: digest.Message(f.Message, 3),
				At: digest.TestLocation(f.Stack, root), Flaky: flaky[f.FullName]})
		}
	}
	// The log digest only when something went wrong and the tests don't already explain it.
	if j.State == model.Failed || j.State == model.Unstable || j.State == model.Cancelled {
		if j.Error != "tests failed" || len(fails) == 0 {
			if d, err := digest.Analyze(s.Exec.LogPath(p.ID, j.Number)); err == nil && (len(d.Errors) > 0 || d.FirstError != "") {
				sum.Log = &d
			}
		}
	}
	builds, _ := s.Store.BuildsForJob(j.ID)
	sum.Builds = s.buildInfos(p, builds)
	if !sum.Done {
		sum.Next = "running: call wait_for_job to block until it ends"
	} else if len(sum.Failures) > 0 {
		sum.Next = "fix the failures, push, then start_build; or rerun_failed_tests to check a fix on this commit"
	}
	return sum, nil
}

func (s *Service) buildInfos(p model.Project, list []model.Build) []BuildInfo {
	playable := map[engine.Target]bool{}
	if e, ok := engine.Get(p.Engine); ok {
		for _, t := range e.Capabilities().Targets {
			playable[t.ID] = t.Playable
		}
	}
	var out []BuildInfo
	for _, b := range list {
		if b.DeletedAt != nil {
			continue
		}
		info := BuildInfo{ID: b.ID, Job: b.JobNumber, Target: string(b.Target), Kind: string(b.Kind), Commit: short(b.Commit),
			Size: humanBytes(b.SizeBytes), Path: b.Path, Version: b.AppVersion}
		if playable[b.Target] {
			info.Play = fmt.Sprintf("%s/play/%d/", strings.TrimRight(s.BaseURL(), "/"), b.ID)
		}
		for _, d := range p.Config.Publish {
			if d.Accepts(b.Target, b.Kind) && d.Mode != model.ModeNotify {
				info.PublishTo = append(info.PublishTo, d.Name)
			}
		}
		out = append(out, info)
	}
	return out
}

func brief(j model.Job) JobBrief {
	b := JobBrief{Job: j.Number, State: string(j.State), Kind: string(j.Params.Kind), Commit: short(j.Commit), Seconds: int(j.Duration().Seconds())}
	if j.Type == model.JobPublish {
		b.Kind = "publish"
	}
	if j.EndedAt != nil {
		b.Ago = ago(time.Since(*j.EndedAt))
	}
	return b
}

func targetsOf(ts []engine.Target) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = string(t)
	}
	return out
}

func short(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
