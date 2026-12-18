// Package pipeline runs jobs: checkout, custom steps, tests, builds and publishing. It talks to engines only
// through the engine interface and to stores only through publishers.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/logmask"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/notify"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/proc"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/publish"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/testresults"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/workspace"
)

// Paths are where the executor keeps files.
type Paths struct {
	Workspaces string
	Builds     string
	Jobs       string
}

// Executor runs jobs.
type Executor struct {
	Store   *store.Store
	Vault   *secrets.Vault
	Paths   Paths
	Discord *notify.Discord
	// Enqueued is called after the executor queues a follow-up job (auto publishes).
	Enqueued func()

	live sync.Map // job id -> *run, while it runs
}

// LiveJob is a running job and what its processes use right now.
type LiveJob struct {
	JobID     int64
	ProjectID int64
	Number    int
	Stage     string
	Memory    int64        // the working sets of its processes, added up
	Processes []usage.Proc // largest first
}

// Live lists the running jobs with their processes, the largest memory user first.
func (x *Executor) Live() []LiveJob {
	var out []LiveJob
	x.live.Range(func(_, v any) bool {
		r := v.(*run)
		procs, mem := r.meter.Now()
		r.stageMu.Lock()
		stage := r.stageName
		r.stageMu.Unlock()
		out = append(out, LiveJob{JobID: r.job.ID, ProjectID: r.project.ID, Number: r.job.Number, Stage: stage,
			Memory: mem, Processes: procs})
		return true
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Memory > out[j].Memory })
	return out
}

// DefaultConfig is a new project's config for an engine.
func DefaultConfig(e engine.Engine) model.Config {
	caps := e.Capabilities()
	var suites []string
	for _, s := range caps.Suites {
		suites = append(suites, s.ID)
	}
	return model.Config{
		KeepBuilds:     10,
		TimeoutMinutes: model.DefaultTimeoutMinutes,
		Test:           model.TestConfig{Enabled: true, Suites: suites, NoGraphics: true},
		Build:          model.BuildConfig{Enabled: true, Kind: engine.KindDevelopment, Targets: []engine.Target{"windows"}},
	}
}

// JobDir is a job's folder (log, work files).
func (x *Executor) JobDir(projectID int64, number int) string {
	return filepath.Join(x.Paths.Jobs, strconv.FormatInt(projectID, 10), strconv.Itoa(number))
}

// LogPath is a job's log file.
func (x *Executor) LogPath(projectID int64, number int) string {
	return filepath.Join(x.JobDir(projectID, number), "log.txt")
}

// WorkspaceDir is a project's clone.
func (x *Executor) WorkspaceDir(p model.Project) string {
	return filepath.Join(x.Paths.Workspaces, fmt.Sprintf("%d-%s", p.ID, slug(p.Name)))
}

// EngineCacheDir is the engine's own folder for a project (engine.Job.CacheDir), beside its workspace.
func (x *Executor) EngineCacheDir(p model.Project) string {
	return x.WorkspaceDir(p) + ".engine"
}

// run is one job in progress.
type run struct {
	x       *Executor
	job     model.Job
	project model.Project
	ctx     context.Context
	log     io.Writer
	mask    *logmask.Writer
	runner  *proc.Runner
	secrets map[string]string
	idx     int
	workDir string
	creds   model.RunCredentials // the credentials this run uses (project config, or the run's own choice)

	meter     *usage.Meter // what this job's processes use, reset at each stage
	stageMu   sync.Mutex
	stageName string // the stage running now

	// For the end-of-run message.
	passed, failed, skipped int      // tests, across every suite
	built                   []string // targets built
	ready                   []string // builds waiting for someone to publish or upload them
}

// Run executes a job to the end and records its final state.
func (x *Executor) Run(ctx context.Context, job model.Job) {
	project, err := x.Store.GetProject(job.ProjectID)
	if err != nil {
		x.Store.FinishJob(job.ID, model.Failed, "project not found")
		return
	}
	dir := x.JobDir(project.ID, job.Number)
	os.MkdirAll(dir, 0o755)
	logFile, err := os.OpenFile(x.LogPath(project.ID, job.Number), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		x.Store.FinishJob(job.ID, model.Failed, err.Error())
		return
	}
	defer logFile.Close()
	masked := logmask.New(logFile, nil)
	defer masked.Close()

	r := &run{x: x, job: job, project: project, ctx: ctx, log: masked, mask: masked, secrets: map[string]string{},
		workDir: filepath.Join(dir, "work")}
	r.meter = usage.NewMeter()
	r.runner = &proc.Runner{Log: masked, Meter: r.meter}
	x.live.Store(job.ID, r)
	defer x.live.Delete(job.ID)
	os.MkdirAll(r.workDir, 0o755)

	r.logf("BlondieBuilder job #%d for %s, started by %s at %s", job.Number, project.Name, job.CreatedBy, time.Now().Format(time.RFC1123))

	// Decrypt every credential this project uses once, and mask all of them before anything runs.
	r.creds = effectiveCreds(project.Config, job.Params)
	if job.Params.Creds != nil {
		r.logf("Credentials chosen for this run: %s", strings.Join(job.Params.Creds.Names(), ", "))
	}
	names := append(credentialNames(project.Config), job.Params.Creds.Names()...)
	if job.Params.Task != nil {
		names = append(names, job.Params.Task.Credentials...)
	}
	for _, name := range names {
		if _, done := r.secrets[name]; done {
			continue
		}
		v, err := x.Vault.Value(name)
		if err != nil {
			r.finish(model.Failed, fmt.Sprintf("credential %s: %v (add it on the Credentials page)", name, err))
			return
		}
		r.secrets[name] = v
		masked.Add(v)
	}

	var state model.JobState
	switch job.Type {
	case model.JobPipeline:
		state, err = r.pipeline()
	case model.JobPublish:
		state, err = r.publishJob()
	case model.JobTask:
		state, err = r.taskJob()
	default:
		state, err = model.Failed, fmt.Errorf("unknown job type %s", job.Type)
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if ctx.Err() != nil {
		state = model.Cancelled
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			state, msg = model.Failed, fmt.Sprintf("timed out after %d minutes", int(project.Config.Timeout().Minutes()))
		} else {
			msg = "cancelled"
		}
	}
	r.finish(state, msg)
}

func (r *run) finish(state model.JobState, msg string) {
	if msg != "" {
		r.logf("\n%s: %s", strings.ToUpper(string(state)), msg)
	} else {
		r.logf("\nFinished: %s", strings.ToUpper(string(state)))
	}
	r.x.Store.FinishJob(r.job.ID, state, msg)
	r.notifyEnd(state, msg)
}

func (r *run) logf(format string, args ...any) { fmt.Fprintf(r.log, format+"\n", args...) }

// stage runs fn as a named stage and records its state. fn returns the stage's state and a short detail.
func (r *run) stage(name string, fn func() (model.JobState, string, error)) (model.JobState, error) {
	r.logf("\n===== %s =====", name)
	id, _ := r.x.Store.AddStage(r.job.ID, r.idx, name)
	r.idx++
	r.meter.Reset()
	r.stageMu.Lock()
	r.stageName = name
	r.stageMu.Unlock()
	state, detail, err := fn()
	if u := r.meter.Summary(); u.CPU > 0 || u.PeakMemory > 0 {
		r.x.Store.SetStageUsage(id, u)
		r.logf("Resources: %s CPU, peak %s memory", u.CPU.Round(time.Second), humanBytes(u.PeakMemory))
	}
	if err != nil {
		if r.ctx.Err() != nil {
			state = model.Cancelled
		} else {
			state = model.Failed
		}
		if detail == "" {
			detail = err.Error()
		}
		r.logf("ERROR: %v", err)
	}
	r.x.Store.FinishStage(id, state, detail)
	return state, err
}

func (r *run) pipeline() (model.JobState, error) {
	cfg, p := r.project.Config, r.job.Params
	eng, ok := engine.Get(r.project.Engine)
	if !ok {
		return model.Failed, fmt.Errorf("engine %q is not available", r.project.Engine)
	}

	// Checkout
	wsDir, commit, err := r.checkout(p.Ref)
	if err != nil {
		return model.Failed, err
	}
	projectDir := filepath.Join(wsDir, filepath.FromSlash(r.project.Subdir))
	info, ok := eng.Detect(projectDir)
	if !ok {
		return model.Failed, fmt.Errorf("no %s project found at %s (check the project folder setting)", eng.Name(), r.project.Subdir)
	}
	r.logf("%s project, version %s", eng.Name(), info.Version)

	ej := engine.Job{
		ID: fmt.Sprintf("%d-%d", r.project.ID, r.job.Number), ProjectDir: projectDir, WorkDir: r.workDir,
		CacheDir: r.x.EngineCacheDir(r.project), Run: r.runner, Log: r.log, Settings: r.engineSettings(), Env: r.envFor(r.creds.Env),
	}
	baseEnv := []string{"BB_PROJECT=" + r.project.Name, "BB_COMMIT=" + commit, "BB_JOB=" + strconv.Itoa(r.job.Number), "BB_PROJECT_DIR=" + projectDir}
	if prep, ok := eng.(engine.WorkspacePreparer); ok {
		source := ""
		if dir, local := workspace.LocalPath(r.project.Repo); local {
			source = filepath.Join(dir, filepath.FromSlash(r.project.Subdir))
		}
		if err := prep.PrepareWorkspace(ej, source); err != nil {
			return model.Failed, fmt.Errorf("preparing the checkout: %w", err)
		}
	}

	if err := r.steps(model.StepBeforeTests, wsDir, baseEnv); err != nil {
		return model.Failed, err
	}

	// Tests
	unstable := false
	if cfg.Test.Enabled && !p.SkipTests {
		failed, err := r.tests(eng, ej, wsDir)
		if err != nil {
			return model.Failed, err
		}
		if failed {
			if !cfg.Test.ContinueOnFailure {
				return model.Failed, errors.New("tests failed")
			}
			unstable = true
			r.logf("Tests failed; continuing because the project allows it.")
		}
	}

	if err := r.steps(model.StepBeforeBuild, wsDir, baseEnv); err != nil {
		return model.Failed, err
	}

	// Builds
	var builds []model.Build
	if cfg.Build.Enabled && !p.SkipBuild {
		kind := cfg.Build.Kind
		if p.Kind != "" {
			kind = p.Kind
		}
		targets := cfg.Build.Targets
		if len(p.Targets) > 0 {
			targets = p.Targets
		}
		kindInfo, ok := engine.LookupKind(kind)
		if !ok {
			return model.Failed, fmt.Errorf("unknown build kind %q", kind)
		}
		for _, t := range targets {
			b, err := r.build(eng, ej, kindInfo, t, commit)
			if err != nil {
				return model.Failed, err
			}
			if b != nil {
				builds = append(builds, *b)
				r.built = append(r.built, string(t))
			}
		}
	}

	afterEnv := append(append([]string{}, baseEnv...), "BB_BUILDS_DIR="+filepath.Join(r.x.Paths.Builds, strconv.FormatInt(r.project.ID, 10), strconv.Itoa(r.job.Number)))
	if err := r.steps(model.StepAfterBuild, wsDir, afterEnv); err != nil {
		return model.Failed, err
	}

	if len(builds) > 0 {
		r.publishStage(builds)
		r.prune()
	}
	if unstable {
		return model.Unstable, errors.New("tests failed")
	}
	return model.Succeeded, nil
}

func (r *run) tests(eng engine.Engine, ej engine.Job, wsDir string) (failed bool, err error) {
	cfg, p := r.project.Config.Test, r.job.Params
	if cfg.DotnetSolution != "" && (len(p.Suites) == 0 || contains(p.Suites, "dotnet")) {
		state, err := r.stage("Test: .NET", func() (model.JobState, string, error) {
			return r.dotnetTests(filepath.Join(wsDir, filepath.FromSlash(cfg.DotnetSolution)))
		})
		if r.ctx.Err() != nil {
			return false, err
		}
		if state == model.Failed {
			failed = true
		}
	}
	suites := cfg.Suites
	if len(p.Suites) > 0 {
		suites = p.Suites
	}
	filter := cfg.Filter
	if p.Filter != "" {
		filter = p.Filter
	}
	labels := map[string]string{}
	for _, s := range eng.Capabilities().Suites {
		labels[s.ID] = s.Label
	}
	for _, suite := range suites {
		if suite == "dotnet" {
			continue
		}
		label := labels[suite]
		if label == "" {
			label = suite
		}
		state, err := r.stage("Test: "+label, func() (model.JobState, string, error) {
			out, err := eng.Test(r.ctx, ej, engine.TestRequest{Suite: suite, Filter: filter, Tests: p.Tests, NoGraphics: cfg.NoGraphics})
			if err != nil {
				r.x.Store.AddTestRun(&model.TestRun{JobID: r.job.ID, ProjectID: r.project.ID, Suite: suite, Note: err.Error()}, nil)
				return model.Failed, "crashed", err
			}
			if out.Skipped {
				r.logf("Skipped: %s", out.SkippedReason)
				r.x.Store.AddTestRun(&model.TestRun{JobID: r.job.ID, ProjectID: r.project.ID, Suite: suite, Note: out.SkippedReason}, nil)
				return model.Skipped, out.SkippedReason, nil
			}
			return r.recordTests(suite, out.Results, out.ResultsPath)
		})
		if r.ctx.Err() != nil {
			return false, err
		}
		if state == model.Failed {
			failed = true
		}
	}
	return failed, nil
}

func (r *run) dotnetTests(solution string) (model.JobState, string, error) {
	resDir := filepath.Join(r.workDir, "dotnet-results")
	os.RemoveAll(resDir)
	args := []string{"test", solution, "--logger", "trx", "--results-directory", resDir, "--nologo"}
	if len(r.job.Params.Tests) > 0 {
		args = append(args, "--filter", dotnetFilter(r.job.Params.Tests))
	}
	code, err := r.runner.Run(r.ctx, engine.Command{
		Path: "dotnet",
		Args: args,
		Dir:  filepath.Dir(solution),
		Env:  append(r.envFor(r.creds.Env), "DOTNET_CLI_TELEMETRY_OPTOUT=1", "DOTNET_NOLOGO=1"),
	})
	if err != nil {
		return model.Failed, "", err
	}
	files, _ := filepath.Glob(filepath.Join(resDir, "*.trx"))
	if len(files) == 0 {
		return model.Failed, "", fmt.Errorf("dotnet test exited with code %d without results (does the solution build?)", code)
	}
	var all testresults.Run
	for _, f := range files {
		run, err := testresults.ParseTRXFile(f)
		if err != nil {
			return model.Failed, "", err
		}
		all.Cases = append(all.Cases, run.Cases...)
		all.Duration += run.Duration
	}
	return r.recordTests("dotnet", all, resDir)
}

func (r *run) recordTests(suite string, res testresults.Run, path string) (model.JobState, string, error) {
	pass, fail, skip := res.Counts()
	r.passed, r.failed, r.skipped = r.passed+pass, r.failed+fail, r.skipped+skip
	tr := &model.TestRun{JobID: r.job.ID, ProjectID: r.project.ID, Suite: suite, Passed: pass, Failed: fail,
		Skipped: skip, DurationMs: res.Duration.Milliseconds(), ResultsPath: path}
	cases := make([]model.TestCase, 0, len(res.Cases))
	for _, c := range res.Cases {
		cases = append(cases, model.TestCase{FullName: c.FullName, Assembly: c.Assembly, Outcome: string(c.Outcome),
			DurationMs: c.Duration.Milliseconds(), Message: c.Message, Stack: c.Stack})
	}
	if err := r.x.Store.AddTestRun(tr, cases); err != nil {
		return model.Failed, "", err
	}
	detail := fmt.Sprintf("%d passed, %d failed, %d skipped", pass, fail, skip)
	r.logf("%s", detail)
	for _, c := range res.Failures() {
		r.logf("FAILED %s\n    %s", c.FullName, firstLine(c.Message))
	}
	if fail > 0 {
		return model.Failed, detail, nil
	}
	return model.Succeeded, detail, nil
}

func (r *run) build(eng engine.Engine, ej engine.Job, kind engine.KindInfo, t engine.Target, commit string) (*model.Build, error) {
	outDir := filepath.Join(r.x.Paths.Builds, strconv.FormatInt(r.project.ID, 10), strconv.Itoa(r.job.Number), string(t))
	var result *model.Build
	_, err := r.stage(fmt.Sprintf("Build: %s (%s)", t, kind.Label), func() (model.JobState, string, error) {
		os.RemoveAll(outDir)
		out, err := eng.Build(r.ctx, ej, engine.BuildRequest{
			Target: t, Kind: kind.Kind, OutDir: outDir, Profile: r.project.Config.Build.Profile,
			ExtraArgs: strings.Fields(r.project.Config.Build.ExtraArgs),
		})
		if err != nil {
			return model.Failed, "", err
		}
		for _, e := range out.Errors {
			r.logf("BUILD ERROR: %s", e)
		}
		if !out.Success {
			return model.Failed, "", fmt.Errorf("%s build failed: %s", t, firstLine(strings.Join(out.Errors, "; ")))
		}
		if !kind.MakesPlayer {
			removeBuildDir(outDir) // a compile check leaves no files behind
			return model.Succeeded, fmt.Sprintf("compiled, %d warnings", out.Warnings), nil
		}
		b := &model.Build{JobID: r.job.ID, ProjectID: r.project.ID, JobNumber: r.job.Number, Target: t, Kind: kind.Kind,
			Commit: commit, SizeBytes: out.SizeBytes, Path: outDir, AppVersion: out.AppVersion}
		if err := r.x.Store.AddBuild(b); err != nil {
			return model.Failed, "", err
		}
		result = b
		return model.Succeeded, fmt.Sprintf("%s, %d warnings", humanBytes(out.SizeBytes), out.Warnings), nil
	})
	return result, err
}

func (r *run) steps(when, wsDir string, env []string) error {
	for _, s := range r.project.Config.Steps {
		if !s.Enabled || s.When != when || strings.TrimSpace(s.Command) == "" {
			continue
		}
		name := s.Name
		if name == "" {
			name = "Script"
		}
		if _, err := r.stage("Step: "+name, func() (model.JobState, string, error) {
			cmd, err := proc.Script(s.Shell, s.Command, wsDir, filepath.Join(r.workDir, "scripts"))
			if err != nil {
				return model.Failed, "", err
			}
			cmd.Env = append(append([]string{}, env...), r.envFor(s.Credentials)...)
			code, err := r.runner.Run(r.ctx, cmd)
			if err != nil {
				return model.Failed, "", err
			}
			if code != 0 {
				return model.Failed, "", fmt.Errorf("step %q exited with code %d", name, code)
			}
			return model.Succeeded, "", nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// publishStage queues auto publishes and announces builds waiting for a click or a manual upload.
func (r *run) publishStage(builds []model.Build) {
	var queued, ask, manual []string
	for _, b := range builds {
		for _, d := range r.project.Config.Publish {
			if !d.Accepts(b.Target, b.Kind) {
				continue
			}
			label := fmt.Sprintf("%s (%s)", d.Name, b.Target)
			switch d.Mode {
			case model.ModeAuto:
				if r.job.Params.NoPublish {
					ask = append(ask, label)
					continue
				}
				j, err := r.x.Store.CreateJob(r.project.ID, model.JobPublish, model.JobParams{BuildID: b.ID, Dest: d.ID, Creds: r.job.Params.Creds},
					fmt.Sprintf("auto (job #%d)", r.job.Number))
				if err == nil {
					queued = append(queued, fmt.Sprintf("%s as #%d", label, j.Number))
				}
			case model.ModeNotify:
				manual = append(manual, label)
			default:
				ask = append(ask, label)
			}
		}
	}
	if len(queued)+len(ask)+len(manual) == 0 {
		return
	}
	r.stage("Publish", func() (model.JobState, string, error) {
		var parts []string
		if len(queued) > 0 {
			parts = append(parts, "queued "+strings.Join(queued, ", "))
		}
		if len(ask) > 0 {
			parts = append(parts, "ready to publish: "+strings.Join(ask, ", "))
		}
		if len(manual) > 0 {
			parts = append(parts, "upload yourself: "+strings.Join(manual, ", "))
		}
		detail := strings.Join(parts, "; ")
		r.logf("%s", detail)
		return model.Succeeded, detail, nil
	})
	if len(queued) > 0 && r.x.Enqueued != nil {
		r.x.Enqueued()
	}
	r.ready = append(append(r.ready, ask...), manual...) // told in the end-of-run message
}

func (r *run) publishJob() (model.JobState, error) {
	b, err := r.x.Store.GetBuild(r.job.Params.BuildID)
	if err != nil {
		return model.Failed, fmt.Errorf("build %d not found", r.job.Params.BuildID)
	}
	if b.DeletedAt != nil {
		return model.Failed, fmt.Errorf("build #%d %s was deleted by retention", b.JobNumber, b.Target)
	}
	d, ok := r.project.Config.Destination(r.job.Params.Dest)
	if !ok {
		return model.Failed, fmt.Errorf("destination %q no longer exists", r.job.Params.Dest)
	}
	pub, ok := publish.Get(d.Type)
	if !ok {
		return model.Failed, fmt.Errorf("unknown destination type %q", d.Type)
	}
	r.x.Store.SetJobCommit(r.job.ID, b.Commit)
	if rc := r.job.Params.Creds; rc != nil && rc.Itch != "" && d.Type == "itch" {
		settings := map[string]string{}
		for k, v := range d.Settings {
			settings[k] = v
		}
		settings["apiKey"] = rc.Itch // the butler key chosen for the run that made this build
		d.Settings = settings
	}
	allowed := map[string]bool{}
	for _, n := range destinationCredentials(d) {
		allowed[n] = true
	}
	var detail string
	_, err = r.stage(fmt.Sprintf("Publish: %s (%s)", d.Name, b.Target), func() (model.JobState, string, error) {
		r.logf("Publishing build #%d %s (%s) from %s", b.JobNumber, b.Target, b.Kind, b.Path)
		det, err := pub.Publish(r.ctx, publish.Request{
			Dest: d, Build: b, Project: r.project, Run: r.runner, Log: r.log, TmpDir: filepath.Join(r.workDir, "scripts"),
			Version: publish.Expand("{version}", b, r.project),
			Secret: func(name string) (string, bool) {
				if !allowed[name] {
					return "", false
				}
				v, ok := r.secrets[name]
				return v, ok
			},
			Settings: r.x.Store.Setting,
		})
		detail = det
		if err != nil {
			return model.Failed, "", err
		}
		return model.Succeeded, det, nil
	})
	if err != nil {
		return model.Failed, err
	}
	r.discord(fmt.Sprintf("🚀 **%s** build #%d %s published to %s: %s", r.project.Name, b.JobNumber, b.Target, d.Name, detail))
	return model.Succeeded, nil
}

// removeBuildDir deletes a build folder and its job folder when that is left empty. It reports an error
// unless the build folder is really gone, so callers never record a build as deleted while its files remain.
func removeBuildDir(dir string) error {
	removeErr := os.RemoveAll(dir)
	if _, err := os.Stat(dir); err == nil {
		if removeErr == nil {
			removeErr = fmt.Errorf("%s still exists", dir)
		}
		return removeErr
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	os.Remove(filepath.Dir(dir)) // refuses a folder that still holds other targets
	return nil
}

// prune deletes builds beyond the project's keep count, per target.
func (r *run) prune() {
	keep := r.project.Config.KeepBuilds
	if keep <= 0 {
		return
	}
	builds, err := r.x.Store.LiveBuilds(r.project.ID)
	if err != nil {
		return
	}
	perTarget := map[engine.Target]int{}
	for _, b := range builds { // newest first
		perTarget[b.Target]++
		if perTarget[b.Target] <= keep {
			continue
		}
		if err := removeBuildDir(b.Path); err != nil {
			r.logf("Retention: could not delete build #%d %s, will retry: %v", b.JobNumber, b.Target, err)
			continue
		}
		r.x.Store.MarkBuildDeleted(b.ID)
		r.logf("Retention: deleted build #%d %s", b.JobNumber, b.Target)
	}
}

// SettingPostPasses is the Settings key for posting runs that pass: "on" (the default) or "".
const SettingPostPasses = "notify.passes"

// notifyEnd posts one message when a run ends: failures always, passes unless Settings turns them off.
func (r *run) notifyEnd(state model.JobState, msg string) {
	if text := r.endMessage(state, msg, r.x.Store.Setting(SettingPostPasses, "on") == "on"); text != "" {
		r.discord(text)
	}
}

// endMessage is the end-of-run message, or "" for none. Publish jobs post their own message when they
// succeed, and script tasks only post when they fail, so a task an automation runs every hour doesn't fill
// the channel. Cancelled runs post nothing: whoever cancelled one knows.
func (r *run) endMessage(state model.JobState, msg string, postPasses bool) string {
	head := fmt.Sprintf("**%s** #%d", r.project.Name, r.job.Number)
	var lines []string
	switch state {
	case model.Failed:
		lines = append(lines, fmt.Sprintf("❌ %s failed: %s", head, firstLine(msg)))
	case model.Unstable:
		lines = append(lines, fmt.Sprintf("⚠️ %s finished with failing tests", head))
	case model.Succeeded:
		if r.job.Type != model.JobPipeline || !postPasses {
			return ""
		}
		lines = append(lines, fmt.Sprintf("✅ %s passed", head))
	default:
		return ""
	}
	var facts []string
	if r.passed+r.failed+r.skipped > 0 {
		f := fmt.Sprintf("%d tests passed", r.passed)
		if r.failed > 0 {
			f += fmt.Sprintf(", %d failed", r.failed)
		}
		facts = append(facts, f)
	}
	if len(r.built) > 0 {
		facts = append(facts, "built "+strings.Join(r.built, ", "))
	}
	if len(facts) > 0 {
		lines = append(lines, strings.Join(facts, " · "))
	}
	if len(r.ready) > 0 {
		lines = append(lines, "📦 Ready to publish: "+strings.Join(r.ready, ", "))
	}
	return strings.Join(append(lines, r.jobURL()), "\n")
}

func (r *run) discord(text string) {
	sender := r.x.Discord
	if name := r.creds.Webhook; name != "" { // this project's or this run's own webhook
		sender = &notify.Discord{Webhook: func() string { return r.secrets[name] }}
	}
	if err := sender.Send(context.Background(), logmask.String(text, values(r.secrets))); err != nil {
		r.logf("Discord: %v", err)
	}
}

func (r *run) jobURL() string {
	base := strings.TrimRight(r.x.Store.Setting("dashboard.url", "http://127.0.0.1:7420"), "/")
	return fmt.Sprintf("%s/projects/%d/jobs/%d", base, r.project.ID, r.job.Number)
}

// GlobalEngineSettings are the Settings-page values engines read: Unity's Editor folders; Entro's repository, SDK and
// the BlondieUtils repository its games may build on.
var GlobalEngineSettings = []string{"unity.editorRoots", "entro.repo", "entro.dotnet", "blondie.repo"}

// EngineSettings returns the global engine settings, for inspection and runs.
func EngineSettings(st *store.Store) map[string]string {
	s := map[string]string{}
	for _, k := range GlobalEngineSettings {
		s[k] = st.Setting(k, "")
	}
	return s
}

func (r *run) engineSettings() map[string]string {
	s := EngineSettings(r.x.Store)
	for k, v := range r.project.Config.Settings {
		s[k] = v
	}
	return s
}

func (r *run) envFor(names []string) []string {
	var env []string
	for _, n := range names {
		if v, ok := r.secrets[n]; ok {
			env = append(env, n+"="+v)
		}
	}
	return env
}

// effectiveCreds is what a run uses: the run's own choice from Build with parameters, else the project's config.
func effectiveCreds(c model.Config, p model.JobParams) model.RunCredentials {
	if p.Creds != nil {
		return *p.Creds
	}
	return model.RunCredentials{Git: c.GitCredential, Webhook: c.WebhookCredential, Env: c.Credentials}
}

// credentialNames lists every credential a project uses, including credential fields of its destinations.
func credentialNames(c model.Config) []string {
	names := c.AllCredentials()
	seen := map[string]bool{}
	for _, n := range names {
		seen[n] = true
	}
	for _, d := range c.Publish {
		for _, n := range destinationCredentials(d) {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	return names
}

// destinationCredentials are the credentials a destination may read: its list plus its credential fields.
func destinationCredentials(d model.Destination) []string {
	out := append([]string{}, d.Credentials...)
	if p, ok := publish.Get(d.Type); ok {
		for _, f := range p.Fields() {
			if f.Credential && d.Settings[f.Key] != "" {
				out = append(out, d.Settings[f.Key])
			}
		}
	}
	return out
}

// CredentialsUsedBy reports which credential names a project refers to (for the Credentials page).
func CredentialsUsedBy(c model.Config) []string { return credentialNames(c) }

func contains[T comparable](list []T, v T) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func values(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if s == "" {
		return "project"
	}
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

func short(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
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

// checkout updates the project's clone to ref (the project branch when empty) as its own stage.
func (r *run) checkout(ref string) (wsDir, commit string, err error) {
	if ref == "" {
		ref = r.project.Branch
	}
	wsDir = r.x.WorkspaceDir(r.project)
	_, err = r.stage("Checkout", func() (model.JobState, string, error) {
		token := ""
		if r.creds.Git != "" {
			token = r.secrets[r.creds.Git]
			if _, mask := workspace.AuthEnv(workspace.GitURL(r.project.Repo), token); mask != "" {
				r.mask.Add(mask)
			}
		}
		c, err := workspace.Prepare(r.ctx, r.runner, workspace.Checkout{Dir: wsDir, Repo: r.project.Repo, Ref: ref, Token: token})
		if err != nil {
			return model.Failed, "", err
		}
		commit = c
		r.x.Store.SetJobCommit(r.job.ID, c)
		return model.Succeeded, ref + " @ " + short(c), nil
	})
	return wsDir, commit, err
}

// taskJob runs a script task: optionally in a fresh checkout, with only the credentials it names.
func (r *run) taskJob() (model.JobState, error) {
	t := r.job.Params.Task
	if t == nil || strings.TrimSpace(t.Script) == "" {
		return model.Failed, errors.New("the task has no script")
	}
	dir := filepath.Join(r.workDir, "task")
	os.MkdirAll(dir, 0o755)
	env := []string{"BB_PROJECT=" + r.project.Name, "BB_JOB=" + strconv.Itoa(r.job.Number),
		"BB_BUILDS_DIR=" + filepath.Join(r.x.Paths.Builds, strconv.FormatInt(r.project.ID, 10))}
	if t.Checkout {
		wsDir, commit, err := r.checkout(r.job.Params.Ref)
		if err != nil {
			return model.Failed, err
		}
		dir = wsDir
		env = append(env, "BB_COMMIT="+commit, "BB_PROJECT_DIR="+filepath.Join(wsDir, filepath.FromSlash(r.project.Subdir)))
	}
	name := t.Name
	if name == "" {
		name = "Script"
	}
	if _, err := r.stage("Task: "+name, func() (model.JobState, string, error) {
		cmd, err := proc.Script(t.Shell, t.Script, dir, filepath.Join(r.workDir, "scripts"))
		if err != nil {
			return model.Failed, "", err
		}
		cmd.Env = append(env, r.envFor(t.Credentials)...)
		code, err := r.runner.Run(r.ctx, cmd)
		if err != nil {
			return model.Failed, "", err
		}
		if code != 0 {
			return model.Failed, "", fmt.Errorf("task %q exited with code %d", name, code)
		}
		return model.Succeeded, "exit 0", nil
	}); err != nil {
		return model.Failed, err
	}
	return model.Succeeded, nil
}
