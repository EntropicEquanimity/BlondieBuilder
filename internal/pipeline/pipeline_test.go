package pipeline

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/notify"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/testresults"
)

// fakeEngine proves the pipeline needs nothing engine-specific.
type fakeEngine struct{}

func (fakeEngine) ID() string   { return "fake" }
func (fakeEngine) Name() string { return "Fake" }
func (fakeEngine) Capabilities() engine.Capabilities {
	return engine.Capabilities{
		Targets: []engine.TargetInfo{{ID: "windows", Label: "Windows"}, {ID: "webgl", Label: "WebGL", Playable: true}},
		Suites:  []engine.SuiteInfo{{ID: "unit", Label: "Unit"}},
	}
}
func (fakeEngine) Detect(dir string) (engine.Info, bool) {
	_, err := os.Stat(filepath.Join(dir, "fake.project"))
	return engine.Info{Version: "1.0"}, err == nil
}
func (fakeEngine) Test(_ context.Context, job engine.Job, req engine.TestRequest) (engine.TestOutcome, error) {
	job.Logf("secret seen by engine: %s", os.Getenv("NEVER_SET"))
	for _, e := range job.Env {
		job.Logf("env %s", e) // the runner must mask the value
	}
	run := testresults.Run{Cases: []testresults.Case{{FullName: "Game.Adds", Outcome: testresults.Passed}}}
	if _, err := os.Stat(filepath.Join(job.ProjectDir, "fail.txt")); err == nil {
		run.Cases = append(run.Cases, testresults.Case{FullName: "Game.Breaks", Outcome: testresults.Failed, Message: "boom"})
	}
	return engine.TestOutcome{Results: run}, nil
}
func (fakeEngine) Build(_ context.Context, job engine.Job, req engine.BuildRequest) (engine.BuildOutcome, error) {
	if req.Kind == engine.KindCompile {
		return engine.BuildOutcome{Success: true}, nil
	}
	os.MkdirAll(req.OutDir, 0o755)
	os.WriteFile(filepath.Join(req.OutDir, "game.txt"), []byte(string(req.Kind)), 0o644)
	return engine.BuildOutcome{Success: true, OutputPath: req.OutDir, SizeBytes: 4}, nil
}

func init() { engine.Register(fakeEngine{}) }

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

type fixture struct {
	x       *Executor
	s       *store.Store
	project model.Project
	repo    string
}

func setup(t *testing.T, cfg model.Config, fail bool) fixture {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	os.MkdirAll(filepath.Join(repo, "game"), 0o755)
	os.WriteFile(filepath.Join(repo, "game", "fake.project"), []byte("x"), 0o644)
	if fail {
		os.WriteFile(filepath.Join(repo, "game", "fail.txt"), []byte("x"), 0o644)
	}
	git(t, repo, "init", "-b", "main")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-m", "init")

	s, err := store.Open(filepath.Join(root, "bb.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	v, err := secrets.Open(s, root)
	if err != nil {
		t.Fatal(err)
	}
	v.Set("GAME_KEY", "", "", "s3cret-value")
	x := &Executor{Store: s, Vault: v, Paths: Paths{
		Workspaces: filepath.Join(root, "ws"), Builds: filepath.Join(root, "builds"), Jobs: filepath.Join(root, "jobs"),
	}}
	p := model.Project{Name: "Test Game", Engine: "fake", Repo: repo, Branch: "main", Subdir: "game", Config: cfg}
	if err := s.CreateProject(&p); err != nil {
		t.Fatal(err)
	}
	return fixture{x: x, s: s, project: p, repo: repo}
}

func (f fixture) run(t *testing.T, params model.JobParams) (model.Job, string) {
	t.Helper()
	j, err := f.s.CreateJob(f.project.ID, model.JobPipeline, params, "human:test")
	if err != nil {
		t.Fatal(err)
	}
	f.s.StartJob(j.ID)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	f.x.Run(ctx, j)
	j, _ = f.s.GetJob(j.ID)
	log, _ := os.ReadFile(f.x.LogPath(f.project.ID, j.Number))
	return j, string(log)
}

func baseConfig() model.Config {
	return model.Config{
		KeepBuilds:  1,
		Credentials: []string{"GAME_KEY"},
		Test:        model.TestConfig{Enabled: true, Suites: []string{"unit"}},
		Build:       model.BuildConfig{Enabled: true, Kind: engine.KindRelease, Targets: []engine.Target{"windows", "webgl"}},
		Steps:       []model.Step{{Name: "Stamp", When: model.StepBeforeBuild, Command: "echo stamping %BB_PROJECT%", Enabled: true}},
		Publish: []model.Destination{
			{ID: "auto1", Name: "Auto script", Type: "script", Mode: model.ModeAuto, Targets: []engine.Target{"webgl"},
				Settings: map[string]string{"command": "echo published %BB_TARGET% %BB_VERSION%"}},
			{ID: "ask1", Name: "Ask store", Type: "script", Mode: model.ModeAsk,
				Settings: map[string]string{"command": "echo hi"}},
		},
	}
}

func TestPipelineSucceedsAndQueuesAutoPublish(t *testing.T) {
	f := setup(t, baseConfig(), false)
	j, log := f.run(t, model.JobParams{})
	if j.State != model.Succeeded {
		t.Fatalf("state = %s (%s)\n%s", j.State, j.Error, log)
	}
	if strings.Contains(log, "s3cret-value") {
		t.Fatal("credential value leaked into the log")
	}
	if !strings.Contains(log, "env GAME_KEY=****") || !strings.Contains(log, "stamping Test Game") {
		t.Fatalf("log missing expected lines:\n%s", log)
	}
	stages, _ := f.s.StagesForJobs(j.ID)
	var names []string
	for _, st := range stages[j.ID] {
		names = append(names, st.Name+"="+string(st.State))
	}
	want := "Checkout=succeeded Test: Unit=succeeded Step: Stamp=succeeded Build: windows (Release)=succeeded Build: webgl (Release)=succeeded Publish=succeeded"
	if strings.Join(names, " ") != want {
		t.Fatalf("stages:\n%s\nwant\n%s", strings.Join(names, " "), want)
	}
	if runtime.GOOS == "windows" { // process measuring is Windows-only for now
		for _, st := range stages[j.ID] {
			if st.Name == "Step: Stamp" && (st.Usage.PeakMemory == 0 || len(st.Usage.Top) == 0) {
				t.Fatalf("the script step's resources were not recorded: %+v", st.Usage)
			}
		}
	}
	builds, _ := f.s.BuildsForJob(j.ID)
	if len(builds) != 2 {
		t.Fatalf("builds = %+v", builds)
	}
	// The auto destination takes only webgl release builds: one publish job queued.
	pub, err := f.s.NextQueued(model.JobPublish)
	if err != nil || pub.Params.Dest != "auto1" {
		t.Fatalf("publish job = %+v, %v", pub, err)
	}
	f.s.StartJob(pub.ID)
	f.x.Run(context.Background(), pub)
	pub, _ = f.s.GetJob(pub.ID)
	plog, _ := os.ReadFile(f.x.LogPath(f.project.ID, pub.Number))
	if pub.State != model.Succeeded || !strings.Contains(string(plog), "published webgl build-1-") {
		t.Fatalf("publish = %s %s\n%s", pub.State, pub.Error, plog)
	}

	// A second run: retention keeps 1 build per target.
	j2, log2 := f.run(t, model.JobParams{NoPublish: true})
	if j2.State != model.Succeeded {
		t.Fatalf("second run = %s\n%s", j2.State, log2)
	}
	live, _ := f.s.LiveBuilds(f.project.ID)
	if len(live) != 2 {
		t.Fatalf("live builds after retention = %d", len(live))
	}
	if _, err := os.Stat(builds[0].Path); !os.IsNotExist(err) {
		t.Fatal("old build folder not deleted")
	}
	if _, err := os.Stat(filepath.Dir(builds[0].Path)); !os.IsNotExist(err) {
		t.Fatal("the deleted build's job folder was left behind")
	}
}

func TestFailingTestsStopTheBuild(t *testing.T) {
	f := setup(t, baseConfig(), true)
	j, log := f.run(t, model.JobParams{})
	if j.State != model.Failed || j.Error != "tests failed" {
		t.Fatalf("state = %s (%s)\n%s", j.State, j.Error, log)
	}
	if builds, _ := f.s.BuildsForJob(j.ID); len(builds) != 0 {
		t.Fatal("built despite failing tests")
	}
	fails, _ := f.s.FailedCasesForJob(j.ID)
	if len(fails) != 1 || fails[0].Message != "boom" {
		t.Fatalf("fails = %+v", fails)
	}
}

func TestContinueOnFailureIsUnstable(t *testing.T) {
	cfg := baseConfig()
	cfg.Test.ContinueOnFailure = true
	f := setup(t, cfg, true)
	j, log := f.run(t, model.JobParams{Kind: engine.KindCompile, Targets: []engine.Target{"windows"}})
	if j.State != model.Unstable {
		t.Fatalf("state = %s\n%s", j.State, log)
	}
	if builds, _ := f.s.BuildsForJob(j.ID); len(builds) != 0 {
		t.Fatal("a compile check must not record a build")
	}
	left, _ := filepath.Glob(filepath.Join(f.x.Paths.Builds, "*", "*"))
	if len(left) != 0 {
		t.Fatalf("a compile check left folders behind: %v", left)
	}
}

func TestMissingCredentialFailsClearly(t *testing.T) {
	cfg := baseConfig()
	cfg.Credentials = []string{"NOT_THERE"}
	f := setup(t, cfg, false)
	j, _ := f.run(t, model.JobParams{})
	if j.State != model.Failed || !strings.Contains(j.Error, "NOT_THERE") {
		t.Fatalf("state = %s (%s)", j.State, j.Error)
	}
}

func TestRunCredentialsReplaceTheProjectChoice(t *testing.T) {
	f := setup(t, baseConfig(), false)
	f.x.Vault.Set("OTHER_KEY", "", "", "other-value-123")
	j, log := f.run(t, model.JobParams{SkipBuild: true, Creds: &model.RunCredentials{Env: []string{"OTHER_KEY"}}})
	if j.State != model.Succeeded {
		t.Fatalf("state = %s (%s)\n%s", j.State, j.Error, log)
	}
	if !strings.Contains(log, "env OTHER_KEY=****") {
		t.Fatalf("run credential not passed:\n%s", log)
	}
	if strings.Contains(log, "env GAME_KEY") {
		t.Fatalf("project credential passed although the run picked others:\n%s", log)
	}
	if strings.Contains(log, "other-value-123") {
		t.Fatal("run credential leaked")
	}
}

func TestScriptTaskRunsInCheckoutWithItsCredentials(t *testing.T) {
	f := setup(t, baseConfig(), false)
	j, err := f.s.CreateJob(f.project.ID, model.JobTask, model.JobParams{Task: &model.TaskSpec{
		Name: "Show", Script: "echo key=%GAME_KEY% && dir /b game", Credentials: []string{"GAME_KEY"}, Checkout: true}}, "automation:test")
	if err != nil {
		t.Fatal(err)
	}
	f.s.StartJob(j.ID)
	f.x.Run(context.Background(), j)
	j, _ = f.s.GetJob(j.ID)
	log, _ := os.ReadFile(f.x.LogPath(f.project.ID, j.Number))
	if j.State != model.Succeeded {
		t.Fatalf("task = %s %s\n%s", j.State, j.Error, log)
	}
	if !strings.Contains(string(log), "key=****") || strings.Contains(string(log), "s3cret-value") || !strings.Contains(string(log), "fake.project") {
		t.Fatalf("task log:\n%s", log)
	}
	stages, _ := f.s.StagesForJobs(j.ID)
	if len(stages[j.ID]) != 2 || stages[j.ID][1].Name != "Task: Show" {
		t.Fatalf("stages = %+v", stages[j.ID])
	}

	// A failing script fails the job.
	j2, _ := f.s.CreateJob(f.project.ID, model.JobTask, model.JobParams{Task: &model.TaskSpec{Name: "Boom", Script: "exit 4"}}, "test")
	f.s.StartJob(j2.ID)
	f.x.Run(context.Background(), j2)
	if j2, _ = f.s.GetJob(j2.ID); j2.State != model.Failed || !strings.Contains(j2.Error, "code 4") {
		t.Fatalf("failing task = %s %s", j2.State, j2.Error)
	}
}

// captureDiscord collects what would be posted to Discord.
type captureDiscord struct{ posts []string }

func (c *captureDiscord) RoundTrip(req *http.Request) (*http.Response, error) {
	var body struct{ Content string }
	json.NewDecoder(req.Body).Decode(&body)
	c.posts = append(c.posts, body.Content)
	return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

func (c *captureDiscord) take() []string { p := c.posts; c.posts = nil; return p }

func withDiscord(f *fixture) *captureDiscord {
	c := &captureDiscord{}
	f.x.Discord = &notify.Discord{Webhook: func() string { return "https://discord.com/api/webhooks/1/abc" },
		Client: &http.Client{Transport: c}}
	return c
}

func TestEveryRunPostsOneMessageAtTheEnd(t *testing.T) {
	f := setup(t, baseConfig(), false)
	d := withDiscord(&f)
	j, log := f.run(t, model.JobParams{})
	posts := d.take()
	if j.State != model.Succeeded || len(posts) != 1 {
		t.Fatalf("state %s, posts %q\n%s", j.State, posts, log)
	}
	for _, want := range []string{"✅ **Test Game** #1 passed", "tests passed", "built windows, webgl", "/projects/1/jobs/1"} {
		if !strings.Contains(posts[0], want) {
			t.Fatalf("message %q lacks %q", posts[0], want)
		}
	}

	// A publish job posts its own message once, not a second "passed" one.
	pub, err := f.s.NextQueued(model.JobPublish)
	if err != nil {
		t.Fatal(err)
	}
	f.s.StartJob(pub.ID)
	f.x.Run(context.Background(), pub)
	if posts := d.take(); len(posts) != 1 || !strings.Contains(posts[0], "🚀") {
		t.Fatalf("publish posts = %q", posts)
	}

	// Settings can turn passes off.
	f.s.SetSetting(SettingPostPasses, "")
	f.run(t, model.JobParams{NoPublish: true})
	if posts := d.take(); len(posts) != 0 {
		t.Fatalf("posted a pass with passes turned off: %q", posts)
	}
}

func TestFailuresArePostedWithTheirCounts(t *testing.T) {
	f := setup(t, baseConfig(), true)
	d := withDiscord(&f)
	f.s.SetSetting(SettingPostPasses, "") // failures are posted regardless
	f.run(t, model.JobParams{})
	posts := d.take()
	if len(posts) != 1 || !strings.Contains(posts[0], "❌ **Test Game** #1 failed: tests failed") || !strings.Contains(posts[0], "1 failed") {
		t.Fatalf("posts = %q", posts)
	}
}
