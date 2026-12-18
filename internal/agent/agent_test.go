package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/automation"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/queue"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/testresults"
)

// fake is an engine whose tests fail when the project has fail.txt, with a stack pointing into the project.
type fake struct{}

func (fake) ID() string   { return "agentfake" }
func (fake) Name() string { return "AgentFake" }
func (fake) Capabilities() engine.Capabilities {
	return engine.Capabilities{Targets: []engine.TargetInfo{{ID: "windows", Label: "Windows"}}, Suites: []engine.SuiteInfo{{ID: "unit", Label: "Unit"}}}
}
func (fake) Detect(dir string) (engine.Info, bool) {
	_, err := os.Stat(filepath.Join(dir, "game.proj"))
	return engine.Info{Version: "1"}, err == nil
}
func (fake) Test(_ context.Context, job engine.Job, req engine.TestRequest) (engine.TestOutcome, error) {
	run := testresults.Run{Cases: []testresults.Case{{FullName: "Game.Adds", Outcome: testresults.Passed}}}
	if _, err := os.Stat(filepath.Join(job.ProjectDir, "fail.txt")); err == nil {
		if len(req.Tests) == 0 || req.Tests[0] == "Game.Breaks" {
			run.Cases = append(run.Cases, testresults.Case{FullName: "Game.Breaks", Outcome: testresults.Failed,
				Message: "Expected 2\nBut was 3\nmore\nand more",
				Stack:   "at NUnit.Framework.Assert.AreEqual () in /build/nunit/Assert.cs:1\nat Game.Breaks () [0x0001] in " + filepath.Join(job.ProjectDir, "Tests", "Breaks.cs") + ":17"})
		}
	}
	job.Logf("Assets/Scripts/Thing.cs(3,1): warning CS0168: unused")
	return engine.TestOutcome{Results: run}, nil
}
func (fake) Build(_ context.Context, job engine.Job, req engine.BuildRequest) (engine.BuildOutcome, error) {
	os.MkdirAll(req.OutDir, 0o755)
	os.WriteFile(filepath.Join(req.OutDir, "game.exe"), []byte("x"), 0o644)
	return engine.BuildOutcome{Success: true, SizeBytes: 1}, nil
}

func (fake) Marker() string { return "game.proj" }
func (fake) Inspect(read func(string) (string, bool), _ map[string]string) engine.Inspection {
	_, ok := read("game.proj")
	return engine.Inspection{Version: "1", Installed: ok}
}

func init() { engine.Register(fake{}) }

// lastService is the service the newest setup made, so tests can act as the person in the dashboard.
var lastService *Service

type env struct {
	t   *testing.T
	url string
	key string
	st  *store.Store
}

func setup(t *testing.T, fail bool) env {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	os.MkdirAll(repo, 0o755)
	os.WriteFile(filepath.Join(repo, "game.proj"), []byte("x"), 0o644)
	if fail {
		os.WriteFile(filepath.Join(repo, "fail.txt"), []byte("x"), 0o644)
	}
	for _, a := range [][]string{{"init", "-b", "main"}, {"add", "."}, {"commit", "-m", "init"}} {
		c := exec.Command("git", a...)
		c.Dir = repo
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	st, err := store.Open(filepath.Join(root, "bb.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	v, _ := secrets.Open(st, root)
	x := &pipeline.Executor{Store: st, Vault: v, Paths: pipeline.Paths{Workspaces: filepath.Join(root, "ws"),
		Builds: filepath.Join(root, "b"), Jobs: filepath.Join(root, "j")}}
	q := queue.New(st, x)
	x.Enqueued = q.Wake
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	q.Start(ctx)
	p := model.Project{Name: "Game", Engine: "agentfake", Repo: repo, Branch: "main", Config: model.Config{KeepBuilds: 5,
		Test:      model.TestConfig{Enabled: true, Suites: []string{"unit"}},
		Build:     model.BuildConfig{Enabled: true, Kind: engine.KindDevelopment, Targets: []engine.Target{"windows"}},
		Templates: []model.RunTemplate{{ID: "t1", Name: "Release", Params: model.JobParams{Kind: engine.KindRelease, Targets: []engine.Target{"windows"}, SkipTests: true}}},
		Publish: []model.Destination{{ID: "store", Name: "Store", Type: "script", Mode: model.ModeAsk,
			Settings: map[string]string{"command": "echo uploaded %BB_TARGET%"}}}}}
	st.CreateProject(&p)
	svc := &Service{Store: st, Exec: x, Queue: q, BaseURL: func() string { return "http://127.0.0.1:7420" },
		Scheduler: &automation.Scheduler{Store: st, Wake: q.Wake}}
	lastService = svc
	srv := httptest.NewServer(&MCP{Service: svc, Store: st, Version: "test"})
	t.Cleanup(srv.Close)
	key, err := CreateKey(st, "claude")
	if err != nil {
		t.Fatal(err)
	}
	return env{t: t, url: srv.URL, key: key, st: st}
}

func (e env) rpc(method string, params any) map[string]any {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest("POST", e.url, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+e.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return out
}

// call runs a tool and decodes its JSON text.
func (e env) call(tool string, args map[string]any, into any) bool {
	e.t.Helper()
	out := e.rpc("tools/call", map[string]any{"name": tool, "arguments": args})
	res := out["result"].(map[string]any)
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	if err := json.Unmarshal([]byte(text), into); err != nil {
		e.t.Fatalf("%s: %v\n%s", tool, err, text)
	}
	return res["isError"].(bool)
}

func TestMCPHandshakeAndAuth(t *testing.T) {
	e := setup(t, false)
	init := e.rpc("initialize", map[string]any{"protocolVersion": "2025-03-26"})
	r := init["result"].(map[string]any)
	if r["protocolVersion"] != "2025-03-26" || r["instructions"] == "" {
		t.Fatalf("initialize = %v", r)
	}
	tools := e.rpc("tools/list", nil)["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 18 {
		t.Fatalf("%d tools", len(tools))
	}
	// Notifications get 202 and no body; a wrong key gets 401.
	req, _ := http.NewRequest("POST", e.url, strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	req.Header.Set("Authorization", "Bearer "+e.key)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("notification = %d", resp.StatusCode)
	}
	req, _ = http.NewRequest("POST", e.url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer bbk_wrong")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad key = %d", resp.StatusCode)
	}
	// When the database can't be read, a good key is not called unknown: the agent is told the real reason.
	e.st.Close()
	req, _ = http.NewRequest("POST", e.url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer "+e.key)
	resp, _ := http.DefaultClient.Do(req)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "can't read its database") {
		t.Fatalf("unreadable database = %d %s", resp.StatusCode, body)
	}
}

func TestStartWaitAndDigest(t *testing.T) {
	e := setup(t, true)
	var projects []ProjectInfo
	e.call("list_projects", nil, &projects)
	if len(projects) != 1 || projects[0].Templates[0] != "Release" {
		t.Fatalf("projects = %+v", projects)
	}

	var sum JobSummary
	e.call("start_build", map[string]any{"project": "game", "wait": true, "timeout_seconds": 60}, &sum)
	if !sum.Done || sum.State != "failed" || sum.StartedBy != "agent:claude" {
		t.Fatalf("summary = %+v", sum)
	}
	if len(sum.Failures) != 1 {
		t.Fatalf("failures = %+v", sum.Failures)
	}
	f := sum.Failures[0]
	if f.Test != "Game.Breaks" || f.At == nil || f.At.File != "Tests/Breaks.cs" || f.At.Line != 17 || strings.Count(f.Message, "\n") != 3 {
		t.Fatalf("failure = %+v (at %+v)", f, f.At)
	}
	if sum.Log != nil {
		t.Fatal("tests explain the failure; the log digest should be left out")
	}
	if len(sum.Builds) != 0 {
		t.Fatal("built despite failing tests")
	}
	raw, _ := json.Marshal(sum)
	if len(raw) > 1500 {
		t.Fatalf("summary is %d bytes; it should stay small:\n%s", len(raw), raw)
	}

	// Logs come in slices, never whole.
	var slice LogSlice
	e.call("get_log", map[string]any{"project": "Game", "mode": "search", "pattern": "warning CS0168"}, &slice)
	if slice.Matched != 1 || len(slice.Lines) != 1 {
		t.Fatalf("search = %+v", slice)
	}
	e.call("get_log", map[string]any{"project": "Game", "mode": "tail", "lines": 3}, &slice)
	if len(slice.Lines) != 3 {
		t.Fatalf("tail = %+v", slice)
	}

	// Rerun only the failed test on the same commit.
	var rerun JobSummary
	e.call("rerun_failed_tests", map[string]any{"project": "Game", "job": sum.Job, "wait": true}, &rerun)
	if rerun.Job != sum.Job+1 || rerun.State != "failed" || len(rerun.Stages) == 0 {
		t.Fatalf("rerun = %+v", rerun)
	}

	// A template run: release build, no tests.
	var rel JobSummary
	e.call("start_build", map[string]any{"project": "Game", "template": "release", "wait": true}, &rel)
	if rel.State != "succeeded" || len(rel.Builds) != 1 || rel.Builds[0].Kind != "release" || len(rel.Tests) != 0 {
		t.Fatalf("template run = %+v", rel)
	}

	// Errors come back as tool errors with a hint.
	var errOut map[string]string
	if !e.call("start_build", map[string]any{"project": "Nope"}, &errOut) || !strings.Contains(errOut["error"], "projects: Game") {
		t.Fatalf("unknown project = %v", errOut)
	}
	if !e.call("start_build", map[string]any{"project": "Game", "targets": []string{"switch"}}, &errOut) || !strings.Contains(errOut["error"], "windows") {
		t.Fatalf("unknown target = %v", errOut)
	}
}

func TestWaitOnAFinishedJobReturnsAtOnce(t *testing.T) {
	e := setup(t, false)
	p, _ := e.st.ListProjects()
	j, _ := e.st.CreateJob(p[0].ID, model.JobPipeline, model.JobParams{}, "test")
	e.st.RequestCancel(j.ID) // cancelled while still queued
	start := time.Now()
	var sum JobSummary
	e.call("wait_for_job", map[string]any{"project": "Game", "job": j.Number, "timeout_seconds": 30}, &sum)
	if !sum.Done || sum.State != "cancelled" || time.Since(start) > 5*time.Second {
		t.Fatalf("wait = %+v after %v", sum, time.Since(start))
	}
}

func TestHumanTakeover(t *testing.T) {
	e := setup(t, false)
	svc := lastService
	p, _ := e.st.ListProjects()

	// Take control: changes are refused with a clear reason, reads still work.
	if _, err := svc.TakeControl(p[0].ID, "you (this PC)", true); err != nil {
		t.Fatal(err)
	}
	var errOut map[string]string
	if !e.call("start_build", map[string]any{"project": "Game"}, &errOut) || !strings.Contains(errOut["error"], "under human control") {
		t.Fatalf("locked start = %v", errOut)
	}
	var projects []ProjectInfo
	if e.call("list_projects", nil, &projects) || projects[0].LockedBy != "you (this PC)" {
		t.Fatalf("read while locked = %+v", projects)
	}
	// Asking still works: it is how an agent reaches the person.
	var ask ApprovalInfo
	e.call("request_approval", map[string]any{"project": "Game", "summary": "Please release Game", "reason": "fix ready"}, &ask)
	if ask.State != "pending" || ask.ID == 0 {
		t.Fatalf("request = %+v", ask)
	}
	svc.Reject(ask.ID, "you (this PC)", "not yet, testing by hand")
	var decided ApprovalInfo
	e.call("wait_for_approval", map[string]any{"id": ask.ID, "timeout_seconds": 5}, &decided)
	if decided.State != "rejected" || decided.Note != "not yet, testing by hand" {
		t.Fatalf("decision = %+v", decided)
	}
	svc.ReleaseControl(p[0].ID, "you (this PC)")

	// Publishing needs a person: the request waits, approval starts the upload.
	var rel JobSummary
	e.call("start_build", map[string]any{"project": "Game", "template": "Release", "wait": true}, &rel)
	if rel.State != "succeeded" || len(rel.Builds) != 1 || len(rel.Builds[0].PublishTo) != 1 {
		t.Fatalf("release = %+v", rel)
	}
	var pub ApprovalInfo
	e.call("publish_build", map[string]any{"project": "Game", "build_id": rel.Builds[0].ID, "destination": "store", "reason": "release 1.0"}, &pub)
	if pub.State != "pending" {
		t.Fatalf("publish = %+v", pub)
	}
	if jobs, _ := e.st.ListJobs(p[0].ID, 20); jobs[0].Type == model.JobPublish {
		t.Fatal("uploaded before approval")
	}
	a, err := svc.Approve(pub.ID, "you (this PC)", "go")
	if err != nil || a.JobNumber == 0 {
		t.Fatalf("approve = %+v, %v", a, err)
	}
	e.call("wait_for_approval", map[string]any{"id": pub.ID}, &decided)
	if decided.State != "approved" || decided.Job != a.JobNumber {
		t.Fatalf("approved = %+v", decided)
	}
	var upload JobSummary
	e.call("wait_for_job", map[string]any{"project": "Game", "job": decided.Job, "timeout_seconds": 60}, &upload)
	if upload.State != "succeeded" || upload.Type != "publish" || !strings.Contains(upload.StartedBy, "approved by") {
		t.Fatalf("upload = %+v", upload)
	}
	if _, err := svc.Approve(pub.ID, "you (this PC)", ""); err == nil {
		t.Fatal("a request was approved twice")
	}

	// Approving from two places at the same moment starts one upload, not two.
	var again ApprovalInfo
	e.call("publish_build", map[string]any{"project": "Game", "build_id": rel.Builds[0].ID, "destination": "store"}, &again)
	countUploads := func() int {
		jobs, _ := e.st.ListJobs(p[0].ID, 100)
		n := 0
		for _, j := range jobs {
			if j.Type == model.JobPublish {
				n++
			}
		}
		return n
	}
	before := countUploads()
	var wg sync.WaitGroup
	var approved atomic.Int32
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := svc.Approve(again.ID, "you (this PC)", ""); err == nil {
				approved.Add(1)
			}
		}()
	}
	wg.Wait()
	if approved.Load() != 1 || countUploads() != before+1 {
		t.Fatalf("%d approvals went through, %d uploads queued", approved.Load(), countUploads()-before)
	}
	e.call("wait_for_job", map[string]any{"project": "Game", "timeout_seconds": 60}, &upload)

	// Deleting a build also waits for a person.
	var del ApprovalInfo
	e.call("delete_build", map[string]any{"project": "Game", "build_id": rel.Builds[0].ID}, &del)
	if b, _ := e.st.GetBuild(rel.Builds[0].ID); b.DeletedAt != nil {
		t.Fatal("deleted before approval")
	}
	svc.Approve(del.ID, "you (this PC)", "")
	if b, _ := e.st.GetBuild(rel.Builds[0].ID); b.DeletedAt == nil {
		t.Fatal("approved delete did not delete")
	}
}

func TestAgentRunsAutomations(t *testing.T) {
	e := setup(t, false)
	p, _ := e.st.ListProjects()
	a := model.Automation{ProjectID: p[0].ID, Name: "Sync versions", Enabled: true,
		Trigger: model.AutomationTrigger{Kind: model.TriggerManual},
		Action:  model.AutomationAction{Kind: model.ActionScript, Task: &model.TaskSpec{Script: "echo synced"}}}
	e.st.SaveAutomation(&a)

	var list []AutomationInfo
	e.call("list_automations", nil, &list)
	if len(list) != 1 || list[0].When != "Manual" || list[0].Does != "script task" {
		t.Fatalf("list = %+v", list)
	}
	var sum JobSummary
	e.call("run_automation", map[string]any{"name": "sync versions", "wait": true, "timeout_seconds": 60}, &sum)
	if sum.State != "succeeded" || len(sum.Stages) != 1 || sum.Stages[0].Name != "Task: Sync versions" || sum.StartedBy != "automation:Sync versions" {
		t.Fatalf("run = %+v", sum)
	}
	// Takeover applies to automations agents start.
	lastService.TakeControl(p[0].ID, "you", false)
	var errOut map[string]string
	if !e.call("run_automation", map[string]any{"name": "Sync versions"}, &errOut) || !strings.Contains(errOut["error"], "under human control") {
		t.Fatalf("locked run = %v", errOut)
	}
}

func TestAgentAddsAProject(t *testing.T) {
	e := setup(t, false)
	repo := filepath.Join(t.TempDir(), "second")
	os.MkdirAll(filepath.Join(repo, "client"), 0o755)
	os.WriteFile(filepath.Join(repo, "client", "game.proj"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(repo, "README.md"), []byte("x"), 0o644)
	for _, a := range [][]string{{"init", "-b", "trunk"}, {"add", "."}, {"commit", "-m", "init"}} {
		c := exec.Command("git", a...)
		c.Dir = repo
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	var res AddProjectResult
	if e.call("add_project", map[string]any{"name": "Second", "repo": repo, "targets": []string{"windows"}}, &res) {
		t.Fatalf("add_project failed: %+v", res)
	}
	if res.Found.Branch != "trunk" || res.Found.Folder != "client" || res.Found.Engine != "agentfake" || res.Project.Name != "Second" {
		t.Fatalf("added = %+v", res)
	}
	var sum JobSummary
	e.call("start_build", map[string]any{"project": "second", "wait": true, "timeout_seconds": 60}, &sum)
	if sum.State != "succeeded" || len(sum.Builds) != 1 {
		t.Fatalf("first build of the added project = %+v", sum)
	}
	var errOut map[string]string
	if !e.call("add_project", map[string]any{"name": "second", "repo": repo}, &errOut) || !strings.Contains(errOut["error"], "already exists") {
		t.Fatalf("duplicate = %v", errOut)
	}
	if !e.call("add_project", map[string]any{"name": "Third", "repo": filepath.Join(repo, "nope")}, &errOut) {
		t.Fatalf("unreachable repo accepted: %v", errOut)
	}
}

func TestAgentsSeeTheResources(t *testing.T) {
	e := setup(t, false)
	var res ResourcesInfo
	if e.call("get_resources", nil, &res) {
		t.Fatalf("get_resources failed: %+v", res)
	}
	if runtime.GOOS == "windows" && (res.TotalMB == 0 || res.FreeMB == 0 || res.FreeMB > res.TotalMB) {
		t.Fatalf("resources = %+v", res)
	}
}

// customFake is an engine that finds a custom target when the project folder has custom.txt.
type customFake struct{ fake }

func (customFake) ID() string { return "agentcustom" }
func (customFake) CustomTargets(dir string) []engine.TargetInfo {
	if _, err := os.Stat(filepath.Join(dir, "custom.txt")); err != nil {
		return nil
	}
	return []engine.TargetInfo{{ID: "custom-gp", Label: "GamePix"}}
}

func init() { engine.Register(customFake{}) }

func TestStartAcceptsTheProjectsCustomTargets(t *testing.T) {
	e := setup(t, false)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "custom.txt"), []byte("x"), 0o644)
	p := model.Project{Name: "Custom", Engine: "agentcustom", Repo: dir, Branch: "main", Config: model.Config{KeepBuilds: 5,
		Build: model.BuildConfig{Enabled: true, Kind: engine.KindRelease, Targets: []engine.Target{"windows"}}}}
	if err := e.st.CreateProject(&p); err != nil {
		t.Fatal(err)
	}
	if _, err := lastService.Start(RunRequest{Project: "custom", Kind: "release", Targets: []string{"custom-gp"}}, "test"); err != nil {
		t.Fatalf("custom target refused: %v", err)
	}
	if _, err := lastService.Start(RunRequest{Project: "custom", Targets: []string{"custom-nope"}}, "test"); err == nil || !strings.Contains(err.Error(), "custom-gp") {
		t.Fatalf("unknown custom target: %v (the error should list custom-gp)", err)
	}
	// A project of an engine with no custom targets still refuses them.
	if _, err := lastService.Start(RunRequest{Project: "game", Targets: []string{"custom-gp"}}, "test"); err == nil {
		t.Fatal("custom target accepted by a project that declares none")
	}
}
