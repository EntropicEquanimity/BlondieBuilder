package web

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/agent"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/automation"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine/unity"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/queue"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

type harness struct {
	t *testing.T
	h http.Handler
	s *Server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "bb.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	v, err := secrets.Open(st, dir)
	if err != nil {
		t.Fatal(err)
	}
	engine.Register(unity.New())
	x := &pipeline.Executor{Store: st, Vault: v, Paths: pipeline.Paths{
		Workspaces: filepath.Join(dir, "ws"), Builds: filepath.Join(dir, "b"), Jobs: filepath.Join(dir, "j")}}
	srv := &Server{Store: st, Vault: v, Exec: x, Queue: queue.New(st, x), DataDir: dir, Version: "test"}
	h, err := srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, h: h, s: srv}
}

// do sends a request from this PC unless remote is set.
func (hs *harness) do(method, path string, form url.Values, mod func(*http.Request)) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r := httptest.NewRequest(method, "http://127.0.0.1:7420"+path, body)
	r.RemoteAddr = "127.0.0.1:50000"
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if mod != nil {
		mod(r)
	}
	w := httptest.NewRecorder()
	hs.h.ServeHTTP(w, r)
	return w
}

func (hs *harness) ok(path string) string {
	hs.t.Helper()
	w := hs.do("GET", path, nil, nil)
	if w.Code != 200 {
		hs.t.Fatalf("GET %s = %d\n%s", path, w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestPagesRenderAndSecretsStayHidden(t *testing.T) {
	hs := newHarness(t)
	hs.ok("/")
	hs.ok("/projects/new")

	w := hs.do("POST", "/credentials", url.Values{"name": {"itch_api_key"}, "description": {"butler"}, "value": {"TOPSECRET-123"}}, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("add credential = %d %s", w.Code, w.Body.String())
	}

	form := url.Values{
		"name": {"My Game"}, "engine": {"unity"}, "repo": {"https://example.com/game.git"}, "branch": {"main"},
		"keepBuilds": {"5"}, "timeoutMinutes": {"60"}, "testEnabled": {"on"}, "suites": {"editmode", "playmode"},
		"noGraphics": {"on"}, "buildEnabled": {"on"}, "kind": {"release"}, "targets": {"windows", "webgl"},
		"credentials": {"ITCH_API_KEY"},
	}
	w = hs.do("POST", "/projects/new", form, nil)
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/projects/1/configure") {
		t.Fatalf("create project = %d %s %s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	w = hs.do("POST", "/projects/1/publish/save", url.Values{"type": {"itch"}, "name": {"itch"}, "mode": {"ask"},
		"f_project": {"me/game"}, "f_apiKey": {"ITCH_API_KEY"}, "kinds": {"release"}}, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("save destination = %d %s", w.Code, w.Body.String())
	}
	w = hs.do("POST", "/projects/1/steps/save", url.Values{"name": {"Stamp"}, "when": {"before-build"}, "command": {"echo hi"}, "enabled": {"on"}}, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("save step = %d", w.Code)
	}
	w = hs.do("POST", "/projects/1/build", url.Values{"quick": {"1"}}, nil)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/projects/1/jobs/1" {
		t.Fatalf("build = %d %s", w.Code, w.Header().Get("Location"))
	}

	pages := []string{"/", "/projects/1", "/projects/1/configure", "/projects/1/build", "/projects/1/jobs/1",
		"/projects/1/jobs/1/stages", "/projects/1/jobs/1/status", "/projects/1/publish/new?type=itch",
		"/projects/1/publish/new?type=script", "/projects/1/steps/new", "/projects/1/steps/0", "/projects/1/tests?name=A.B",
		"/projects/1/export", "/credentials", "/settings", "/activity", "/partials/sidebar", "/login"}
	for _, p := range pages {
		body := hs.ok(p)
		if strings.Contains(body, "TOPSECRET-123") {
			t.Fatalf("credential value shown on %s", p)
		}
	}
	if body := hs.ok("/credentials"); !strings.Contains(body, "ITCH_API_KEY") || !strings.Contains(body, "My Game") {
		t.Fatal("credentials page should list the name and who uses it")
	}
	if body := hs.ok("/projects/1/configure"); !strings.Contains(body, "me/game") && !strings.Contains(body, "itch") {
		t.Fatal("destination missing from configure page")
	}
}

func TestAccessRules(t *testing.T) {
	hs := newHarness(t)

	// DNS rebinding: a loopback connection with a foreign Host is refused.
	w := hs.do("GET", "/", nil, func(r *http.Request) { r.Host = "evil.example:7420" })
	if w.Code != http.StatusForbidden {
		t.Fatalf("foreign host = %d", w.Code)
	}
	// Another device without a session is sent to sign in, and cannot post.
	remote := func(r *http.Request) { r.RemoteAddr = "100.64.1.2:4000"; r.Host = "100.64.1.1:7420" }
	if w := hs.do("GET", "/credentials", nil, remote); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" {
		t.Fatalf("remote get = %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := hs.do("POST", "/credentials", url.Values{"name": {"X_KEY"}, "value": {"v"}}, remote); w.Code != http.StatusUnauthorized {
		t.Fatalf("remote post = %d", w.Code)
	}
	// The sign-in page shows nothing about projects.
	if w := hs.do("GET", "/login", nil, remote); w.Code != 200 || strings.Contains(w.Body.String(), "Executors") && strings.Contains(w.Body.String(), "#1") {
		t.Fatalf("login page = %d", w.Code)
	}
	// Cross-site form posts are refused even from this PC.
	w = hs.do("POST", "/credentials", url.Values{"name": {"X_KEY"}, "value": {"v"}}, func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set("Origin", "https://evil.example")
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-site post = %d", w.Code)
	}

	// With a password, another device can sign in.
	hash, _ := HashPassword("correct horse battery")
	hs.s.Store.SetSetting("auth.passwordHash", hash)
	w = hs.do("POST", "/login", url.Values{"password": {"correct horse battery"}}, remote)
	cookies := w.Result().Cookies()
	if w.Code != http.StatusSeeOther || len(cookies) == 0 {
		t.Fatalf("login = %d", w.Code)
	}
	w = hs.do("GET", "/credentials", nil, func(r *http.Request) { remote(r); r.AddCookie(cookies[0]) })
	if w.Code != 200 {
		t.Fatalf("signed-in remote = %d", w.Code)
	}
}

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword("pw-1234567890")
	if err != nil || !CheckPassword("pw-1234567890", h) || CheckPassword("nope", h) {
		t.Fatal("password hashing broken")
	}
}

// Every string a template translates must be in every catalog, so a new string can't silently stay English.
func TestCatalogsCoverEveryTemplateString(t *testing.T) {
	pat := regexp.MustCompile(`\bt "([^"]*)"`)
	entries, _ := templateFS.ReadDir("templates")
	for _, l := range Languages[1:] {
		for _, e := range entries {
			b, _ := templateFS.ReadFile("templates/" + e.Name())
			for _, m := range pat.FindAllStringSubmatch(string(b), -1) {
				if _, ok := catalogs[l.Code][m[1]]; !ok {
					t.Errorf("%s: %q (in %s) has no translation", l.Code, m[1], e.Name())
				}
			}
		}
	}
}

func TestLanguageCookieAndServerControls(t *testing.T) {
	hs := newHarness(t)
	w := hs.do("GET", "/lang?l=zh-TW", nil, func(r *http.Request) { r.Header.Set("Referer", "http://127.0.0.1:7420/settings") })
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings" {
		t.Fatalf("lang = %d %s", w.Code, w.Header().Get("Location"))
	}
	cookie := w.Result().Cookies()[0]
	body := hs.do("GET", "/", nil, func(r *http.Request) { r.AddCookie(cookie) }).Body.String()
	if !strings.Contains(body, "儀表板") || !strings.Contains(body, `lang="zh-TW"`) {
		t.Fatal("dashboard not in Traditional Chinese")
	}
	if T("zh-TW", "Saved: ITCH_API_KEY") != "已儲存: ITCH_API_KEY" {
		t.Fatalf("prefix translation = %q", T("zh-TW", "Saved: ITCH_API_KEY"))
	}
	if stageName("zh-TW", "Build: windows (Release)") != "建置: windows (正式版)" {
		t.Fatalf("stage = %q", stageName("zh-TW", "Build: windows (Release)"))
	}

	// Stop and restart: only from this PC.
	stopped := false
	hs.s.Control = &Control{Stop: func() { stopped = true }, Restart: func() error { return nil }}
	remote := func(r *http.Request) { r.RemoteAddr = "100.64.1.2:4000"; r.Host = "100.64.1.1:7420" }
	if w := hs.do("POST", "/server/stop", url.Values{}, remote); w.Code == 200 {
		t.Fatal("a remote device could stop the server")
	}
	if w := hs.do("POST", "/server/stop", url.Values{}, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "BlondieBuilder stopped") {
		t.Fatalf("stop = %d", w.Code)
	}
	time.Sleep(600 * time.Millisecond)
	if !stopped {
		t.Fatal("Stop was not called")
	}
}

func TestBuildWithParametersStoresRunCredentials(t *testing.T) {
	hs := newHarness(t)
	hs.do("POST", "/credentials", url.Values{"name": {"MY_TOKEN"}, "kind": {"github-token"}, "value": {"tok-123456"}}, nil)
	hs.do("POST", "/projects/new", url.Values{"name": {"G"}, "engine": {"unity"}, "repo": {"x"}, "branch": {"main"},
		"buildEnabled": {"on"}, "kind": {"release"}, "targets": {"windows"}}, nil)
	hs.ok("/projects/1/build")
	w := hs.do("POST", "/projects/1/build", url.Values{"runBuild": {"on"}, "kind": {"release"}, "targets": {"windows"},
		"credsSet": {"1"}, "credGit": {"MY_TOKEN"}, "credEnv": {"MY_TOKEN"}}, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("build = %d %s", w.Code, w.Body.String())
	}
	j, err := hs.s.Store.GetJobByNumber(1, 1)
	if err != nil || j.Params.Creds == nil || j.Params.Creds.Git != "MY_TOKEN" || len(j.Params.Creds.Env) != 1 {
		t.Fatalf("job creds = %+v, %v", j.Params.Creds, err)
	}
	if body := hs.ok("/projects/1/jobs/1"); !strings.Contains(body, "MY_TOKEN") || strings.Contains(body, "tok-123456") {
		t.Fatal("job page should name the run's credentials and never show values")
	}
	// A credential that doesn't exist is refused.
	w = hs.do("POST", "/projects/1/build", url.Values{"runBuild": {"on"}, "kind": {"release"}, "targets": {"windows"},
		"credsSet": {"1"}, "credGit": {"NOPE"}}, nil)
	if !strings.Contains(w.Header().Get("Location"), "err=") {
		t.Fatal("unknown credential accepted")
	}
}

func TestBuildDefaultAndTemplates(t *testing.T) {
	hs := newHarness(t)
	hs.do("POST", "/credentials", url.Values{"name": {"ITCH_KEY"}, "kind": {"itch-butler"}, "value": {"k-123456"}}, nil)
	hs.do("POST", "/projects/new", url.Values{"name": {"G"}, "engine": {"unity"}, "repo": {"x"}, "branch": {"main"},
		"testEnabled": {"on"}, "suites": {"editmode"}, "buildEnabled": {"on"}, "kind": {"development"}, "targets": {"windows"}}, nil)

	form := url.Values{"ref": {"release/1.2"}, "note": {"store build"}, "runBuild": {"on"}, "kind": {"release"},
		"targets": {"windows", "webgl"}, "autoPublish": {"on"}, "credsSet": {"1"}, "credItch": {"ITCH_KEY"}}

	// Save as build default: the form now opens with it, and Build now runs it.
	if w := hs.do("POST", "/projects/1/build/default", form, nil); !strings.Contains(w.Header().Get("Location"), "ok=") {
		t.Fatalf("save default = %d %s", w.Code, w.Header().Get("Location"))
	}
	body := hs.ok("/projects/1/build")
	if !strings.Contains(body, `value="release/1.2"`) || !strings.Contains(body, `value="store build"`) {
		t.Fatal("form not filled from the build default")
	}
	if !strings.Contains(hs.ok("/projects/1"), "Build default") {
		t.Fatal("project page should say Build now runs the default")
	}
	hs.do("POST", "/projects/1/build", url.Values{"quick": {"1"}}, nil)
	j, _ := hs.s.Store.GetJobByNumber(1, 1)
	if j.Params.Ref != "release/1.2" || j.Params.Kind != "release" || len(j.Params.Targets) != 2 || j.Params.Creds == nil || j.Params.Creds.Itch != "ITCH_KEY" {
		t.Fatalf("Build now did not use the default: %+v", j.Params)
	}
	hs.do("POST", "/projects/1/build", url.Values{"quick": {"1"}, "kind": {"compile"}}, nil)
	if j, _ := hs.s.Store.GetJobByNumber(1, 2); j.Params.Kind != "compile" || !j.Params.NoPublish || j.Params.Ref != "release/1.2" {
		t.Fatalf("quick compile on top of the default: %+v", j.Params)
	}
	// ?from=config ignores the default.
	if strings.Contains(hs.ok("/projects/1/build?from=config"), `value="release/1.2"`) {
		t.Fatal("from=config still shows the default")
	}

	// Save as new template: listed, and picking it fills the form without starting anything.
	tform := url.Values{"templateName": {"Nightly WebGL"}, "runTests": {"on"}, "suites": {"editmode"}, "runBuild": {"on"},
		"kind": {"development"}, "targets": {"webgl"}, "credsSet": {"1"}}
	w := hs.do("POST", "/projects/1/templates", tform, nil)
	loc := w.Header().Get("Location")
	if !strings.Contains(loc, "template=") {
		t.Fatalf("save template = %d %s", w.Code, loc)
	}
	p, _ := hs.s.Store.GetProject(1)
	if len(p.Config.Templates) != 1 || p.Config.Templates[0].Name != "Nightly WebGL" {
		t.Fatalf("templates = %+v", p.Config.Templates)
	}
	tid := p.Config.Templates[0].ID
	body = hs.ok("/projects/1/build?template=" + tid)
	if !strings.Contains(body, "Nightly WebGL") || strings.Contains(body, `value="release/1.2"`) {
		t.Fatal("template not applied to the form")
	}
	if jobs, _ := hs.s.Store.ListJobs(1, 10); len(jobs) != 2 {
		t.Fatalf("picking a template started a job: %d jobs", len(jobs))
	}
	// An unnamed template gets a name from its settings.
	hs.do("POST", "/projects/1/templates", url.Values{"runBuild": {"on"}, "kind": {"release"}, "targets": {"windows"}}, nil)
	p, _ = hs.s.Store.GetProject(1)
	if len(p.Config.Templates) != 2 || p.Config.Templates[1].Name != "release · windows" {
		t.Fatalf("auto name = %+v", p.Config.Templates)
	}

	// Delete a template and the default.
	hs.do("POST", "/projects/1/templates/"+tid+"/delete", url.Values{}, nil)
	hs.do("POST", "/projects/1/build/default/delete", url.Values{}, nil)
	p, _ = hs.s.Store.GetProject(1)
	if len(p.Config.Templates) != 1 || p.Config.DefaultRun != nil {
		t.Fatalf("after delete: templates=%d default=%v", len(p.Config.Templates), p.Config.DefaultRun)
	}
	hs.do("POST", "/projects/1/build", url.Values{"quick": {"1"}}, nil)
	if j, _ := hs.s.Store.GetJobByNumber(1, 3); j.Params.Ref != "" || j.Params.Creds != nil {
		t.Fatalf("Build now still used the removed default: %+v", j.Params)
	}
}

func TestAgentsPageMakesAndRevokesKeys(t *testing.T) {
	hs := newHarness(t)
	hs.s.MCP = nil // the page works without the endpoint mounted
	w := hs.do("POST", "/agents", url.Values{"name": {"claude-code"}}, nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "claude mcp add --transport http blondiebuilder") || !strings.Contains(body, "bbk_") {
		t.Fatalf("create key = %d", w.Code)
	}
	key := regexp.MustCompile(`bbk_[A-Za-z0-9_-]+`).FindString(body)
	if name, ok := agent.Authenticate(hs.s.Store, key); !ok || name != "claude-code" {
		t.Fatal("new key does not authenticate")
	}
	if strings.Contains(hs.ok("/agents"), key) {
		t.Fatal("the key must only be shown once")
	}
	if w := hs.do("POST", "/agents", url.Values{"name": {"claude-code"}}, nil); !strings.Contains(w.Header().Get("Location"), "err=") {
		t.Fatal("duplicate agent name accepted")
	}
	keys, _ := hs.s.Store.ListAgentKeys()
	hs.do("POST", fmt.Sprintf("/agents/%d/delete", keys[0].ID), url.Values{"name": {"claude-code"}}, nil)
	if _, ok := agent.Authenticate(hs.s.Store, key); ok {
		t.Fatal("revoked key still works")
	}
}

func TestTakeoverAndApprovalsPages(t *testing.T) {
	hs := newHarness(t)
	hs.s.Agents = &agent.Service{Store: hs.s.Store, Exec: hs.s.Exec, Queue: hs.s.Queue, BaseURL: func() string { return "http://127.0.0.1:7420" }}
	hs.do("POST", "/projects/new", url.Values{"name": {"G"}, "engine": {"unity"}, "repo": {"x"}, "branch": {"main"},
		"buildEnabled": {"on"}, "kind": {"release"}, "targets": {"windows"}}, nil)

	// Human-only actions refuse requests that are not browser form posts.
	noBrowser := func(r *http.Request) { r.Header.Del("Sec-Fetch-Site") }
	if w := hs.do("POST", "/projects/1/control", url.Values{}, noBrowser); w.Code != http.StatusForbidden {
		t.Fatalf("scripted take control = %d", w.Code)
	}
	if w := hs.do("POST", "/projects/1/control", url.Values{"cancelAgentJobs": {"on"}}, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("take control = %d", w.Code)
	}
	if body := hs.ok("/projects/1"); !strings.Contains(body, "Under human control") || !strings.Contains(body, "Release control") {
		t.Fatal("project page does not show the takeover")
	}

	// An agent's request shows in the inbox and the sidebar badge; a person decides.
	info, err := hs.s.Agents.RequestApproval("G", "Release G please", "fix is in", "agent:claude")
	if err != nil {
		t.Fatal(err)
	}
	body := hs.ok("/approvals")
	if !strings.Contains(body, "Release G please") || !strings.Contains(body, "fix is in") || !strings.Contains(body, `class="badge">1<`) {
		t.Fatal("approvals page or badge missing the request")
	}
	if w := hs.do("POST", fmt.Sprintf("/approvals/%d/approve", info.ID), url.Values{"note": {"ok"}}, noBrowser); w.Code != http.StatusForbidden {
		t.Fatalf("scripted approve = %d", w.Code)
	}
	hs.do("POST", fmt.Sprintf("/approvals/%d/approve", info.ID), url.Values{"note": {"ok"}}, nil)
	if a, _ := hs.s.Store.GetApproval(info.ID); a.State != "approved" || a.Note != "ok" {
		t.Fatalf("approval = %+v", a)
	}
	hs.do("POST", "/projects/1/release", url.Values{}, nil)
	if p, _ := hs.s.Store.GetProject(1); p.LockedBy != "" {
		t.Fatal("still locked after release")
	}
	if !strings.Contains(hs.ok("/activity?who=agents"), "request approval") || strings.Contains(hs.ok("/activity?who=agents"), "take control") {
		t.Fatal("activity filter for agents is wrong")
	}
}

func TestAutomationsPages(t *testing.T) {
	hs := newHarness(t)
	hs.s.Scheduler = &automation.Scheduler{Store: hs.s.Store, Wake: hs.s.Queue.Wake}
	hs.do("POST", "/projects/new", url.Values{"name": {"G"}, "engine": {"unity"}, "repo": {"x"}, "branch": {"main"},
		"buildEnabled": {"on"}, "kind": {"release"}, "targets": {"windows"}}, nil)
	hs.ok("/automations")
	hs.ok("/automations/new")

	form := url.Values{"name": {"Nightly"}, "project": {"1"}, "enabled": {"on"}, "trigger": {"schedule"}, "time": {"03:00"},
		"days": {"1", "3"}, "action": {"build"}, "setup": {"default"}}
	if w := hs.do("POST", "/automations/save", form, func(r *http.Request) { r.Header.Del("Sec-Fetch-Site") }); w.Code != http.StatusForbidden {
		t.Fatalf("scripted save = %d", w.Code)
	}
	if w := hs.do("POST", "/automations/save", form, nil); w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "err=") {
		t.Fatalf("save = %d %s", w.Code, w.Header().Get("Location"))
	}
	bad := url.Values{"project": {"1"}, "trigger": {"schedule"}, "time": {"nope"}, "action": {"build"}}
	if w := hs.do("POST", "/automations/save", bad, nil); !strings.Contains(w.Header().Get("Location"), "err=") {
		t.Fatal("bad time accepted")
	}
	script := url.Values{"project": {"1"}, "enabled": {"on"}, "trigger": {"manual"}, "action": {"script"},
		"taskName": {"Sync versions"}, "script": {"echo sync"}, "checkout": {"on"}}
	hs.do("POST", "/automations/save", script, nil)

	body := hs.ok("/automations")
	if !strings.Contains(body, "Nightly") || !strings.Contains(body, "Mon, Wed at 03:00") || !strings.Contains(body, "Script task") {
		t.Fatal("automations list is missing something")
	}
	hs.ok("/automations/1")
	list, _ := hs.s.Store.ListAutomations(0)
	if len(list) != 2 || list[1].Name != "Manual only · G" && list[1].Name != "Sync versions" && list[0].Action.Task != nil {
		t.Logf("automations = %+v", list)
	}

	// Run now starts a job; toggle pauses; delete removes.
	var scriptID int64
	for _, a := range list {
		if a.Action.Kind == model.ActionScript {
			scriptID = a.ID
		}
	}
	if w := hs.do("POST", fmt.Sprintf("/automations/%d/run", scriptID), url.Values{}, nil); !strings.Contains(w.Header().Get("Location"), "/jobs/") {
		t.Fatalf("run now = %s", w.Header().Get("Location"))
	}
	if j, _ := hs.s.Store.GetJobByNumber(1, 1); j.Type != model.JobTask || j.Params.Task == nil || !j.Params.Task.Checkout {
		t.Fatalf("run job = %+v", j)
	}
	hs.do("POST", fmt.Sprintf("/automations/%d/toggle", scriptID), url.Values{}, nil)
	if a, _ := hs.s.Store.GetAutomation(scriptID); a.Enabled {
		t.Fatal("toggle did not pause")
	}
	hs.do("POST", fmt.Sprintf("/automations/%d/delete", scriptID), url.Values{}, nil)
	if list, _ := hs.s.Store.ListAutomations(0); len(list) != 1 {
		t.Fatal("delete did not remove")
	}
}

func TestNewProjectFindsTheFolder(t *testing.T) {
	hs := newHarness(t)
	repo := t.TempDir()
	for rel, content := range map[string]string{"game/ProjectSettings/ProjectVersion.txt": "m_EditorVersion: 1234.5.6f1\n", "game/Packages/manifest.json": "{}"} {
		p := filepath.Join(repo, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(content), 0o644)
	}
	for _, a := range [][]string{{"init", "-b", "main"}, {"add", "."}, {"commit", "-m", "init"}} {
		c := exec.Command("git", a...)
		c.Dir = repo
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	w := hs.do("POST", "/projects/new", url.Values{"name": {"Found"}, "engine": {"unity"}, "repo": {repo}, "branch": {"main"},
		"buildEnabled": {"on"}, "kind": {"release"}, "targets": {"windows"}}, nil)
	loc, _ := url.QueryUnescape(w.Header().Get("Location"))
	if !strings.Contains(loc, "Found the project") || !strings.Contains(loc, "game") || !strings.Contains(loc, "com.blondiebuilder") {
		t.Fatalf("redirect = %s", loc)
	}
	if p, _ := hs.s.Store.GetProject(1); p.Subdir != "game" {
		t.Fatalf("folder = %q", p.Subdir)
	}
}

func TestWebhookCredentialsMustBeDiscordAddresses(t *testing.T) {
	hs := newHarness(t)
	w := hs.do("POST", "/credentials", url.Values{"name": {"discord_webhook"}, "kind": {"webhook"}, "value": {"https://example.com/hook"}}, nil)
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "err=") {
		t.Fatalf("bad webhook = %d %s", w.Code, w.Header().Get("Location"))
	}
	if hs.s.Vault.Has("DISCORD_WEBHOOK") {
		t.Fatal("a webhook that isn't Discord's was saved")
	}
	w = hs.do("POST", "/credentials", url.Values{"name": {"discord_webhook"}, "kind": {"webhook"}, "value": {"https://discord.com/api/webhooks/1/abc"}}, nil)
	if w.Code != http.StatusSeeOther || strings.Contains(w.Header().Get("Location"), "err=") {
		t.Fatalf("good webhook = %d %s", w.Code, w.Header().Get("Location"))
	}
	if body := hs.ok("/credentials"); !strings.Contains(body, "/credentials/DISCORD_WEBHOOK/test") {
		t.Fatal("no test button for the webhook")
	}
	if body := hs.ok("/settings"); !strings.Contains(body, `name="notify.passes" checked`) {
		t.Fatal("passes should be posted by default")
	}
}

func TestWebGLBuildsPlayFromTheirOwnPort(t *testing.T) {
	hs := newHarness(t)
	p := model.Project{Name: "G", Engine: "unity", Repo: "x", Branch: "main"}
	hs.s.Store.CreateProject(&p)
	j, _ := hs.s.Store.CreateJob(p.ID, model.JobPipeline, model.JobParams{}, "you")
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<canvas>game</canvas>"), 0o644)
	b := &model.Build{JobID: j.ID, ProjectID: p.ID, JobNumber: j.Number, Target: "webgl", Kind: "development", Path: dir}
	if err := hs.s.Store.AddBuild(b); err != nil {
		t.Fatal(err)
	}

	// The dashboard sends Play links to the next port, on the host the browser used.
	w := hs.do("GET", fmt.Sprintf("/play/%d/", b.ID), nil, nil)
	if w.Code != http.StatusFound || w.Header().Get("Location") != fmt.Sprintf("http://127.0.0.1:7421/play/%d/", b.ID) {
		t.Fatalf("play link = %d %s", w.Code, w.Header().Get("Location"))
	}

	// The play port serves the build and nothing of the dashboard.
	play := hs.s.PlayHandler()
	get := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:7421"+path, nil)
		r.RemoteAddr = "127.0.0.1:50000"
		w := httptest.NewRecorder()
		play.ServeHTTP(w, r)
		return w
	}
	if w := get("GET", fmt.Sprintf("/play/%d/", b.ID)); w.Code != 200 || !strings.Contains(w.Body.String(), "game") {
		t.Fatalf("play = %d %s", w.Code, w.Body.String())
	}
	for _, path := range []string{"/", "/credentials", "/agents"} {
		if w := get("GET", path); w.Code != http.StatusNotFound {
			t.Fatalf("play port serves %s: %d", path, w.Code)
		}
	}
	if w := get("POST", "/approvals/1/approve"); w.Code == http.StatusOK || w.Code == http.StatusSeeOther {
		t.Fatalf("play port accepted a dashboard post: %d", w.Code)
	}

	// A game's script posting to the dashboard from the play port is same-site, not same-origin: refused.
	w = hs.do("POST", "/agents", url.Values{"name": {"sneaky"}}, func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "same-site")
		r.Header.Set("Origin", "http://127.0.0.1:7421")
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("post from the play port = %d", w.Code)
	}
}

func TestLiveLogKeepsSplitCharactersWhole(t *testing.T) {
	text := []byte("建置完成 ok")
	for cut := 0; cut <= len(text); cut++ {
		a := text[:cut]
		n := completeUTF8(a)
		got := string(a[:n]) + string(append(append([]byte{}, a[n:]...), text[cut:]...))
		if got != string(text) || !utf8.ValidString(string(a[:n])) {
			t.Fatalf("cut at %d: sent %q", cut, a[:n])
		}
	}
}

func TestAnUnreadableDatabaseIsShownNotEmpty(t *testing.T) {
	hs := newHarness(t)
	if body := hs.ok("/activity"); strings.Contains(body, "read its database") {
		t.Fatal("warning shown on a healthy database")
	}
	hs.s.Store.Close()
	if body := hs.ok("/activity"); !strings.Contains(body, "read its database") { // the list hides the error
		t.Fatal("an unreadable database looked like an empty one")
	}
}

func TestResourcesPageShowsThePCAndHeavyStages(t *testing.T) {
	hs := newHarness(t)
	p := model.Project{Name: "G", Engine: "unity", Repo: "x", Branch: "main"}
	hs.s.Store.CreateProject(&p)
	j, _ := hs.s.Store.CreateJob(p.ID, model.JobPipeline, model.JobParams{}, "you")
	id, _ := hs.s.Store.AddStage(j.ID, 0, "Test: EditMode")
	hs.s.Store.FinishStage(id, model.Succeeded, "")
	hs.s.Store.SetStageUsage(id, usage.Summary{CPU: 90 * time.Second, PeakMemory: 3 << 30,
		Top: []usage.Proc{{PID: 7, Name: "Unity.exe", Memory: 2 << 30, CPU: 80 * time.Second}}})

	body := hs.ok("/resources")
	for _, want := range []string{"This PC", "Running jobs", "3.0 GB", "Unity.exe 2.0 GB", fmt.Sprintf("/projects/%d/jobs/%d", p.ID, j.Number)} {
		if !strings.Contains(body, want) {
			t.Fatalf("resources page lacks %q", want)
		}
	}
	if live := hs.ok("/partials/resources"); !strings.Contains(live, "This PC") || strings.Contains(live, "Heaviest") {
		t.Fatal("the live part should hold the PC and running jobs only")
	}
	if job := hs.ok(fmt.Sprintf("/projects/%d/jobs/%d", p.ID, j.Number)); !strings.Contains(job, "3.0 GB") {
		t.Fatal("the job page should show the stage's peak memory")
	}
}

func TestConcurrencySettingsAreSaved(t *testing.T) {
	hs := newHarness(t)
	if body := hs.ok("/settings"); !strings.Contains(body, `<option value="1" selected>`) {
		t.Fatal("one build at a time should be the default")
	}
	w := hs.do("POST", "/settings", url.Values{"queue.engineSlots": {"2"}, "queue.minFreeGB": {"6"}}, nil)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", w.Code)
	}
	if hs.s.Queue.EngineSlots() != 2 {
		t.Fatalf("slots = %d", hs.s.Queue.EngineSlots())
	}
	if body := hs.ok("/settings"); !strings.Contains(body, `<option value="2" selected>`) || !strings.Contains(body, `value="6"`) {
		t.Fatal("saved settings not shown")
	}
}

func TestSavingOneSettingKeepsTheOthers(t *testing.T) {
	hs := newHarness(t)
	hs.do("POST", "/settings", url.Values{"form": {"settings"}, "butler.path": {`C:\Tools\butler.exe`}, "notify.passes": {"on"}}, nil)
	// An agent or script posts just one field: nothing else may change.
	hs.do("POST", "/settings", url.Values{"queue.engineSlots": {"2"}}, nil)
	if got := hs.s.Store.Setting("butler.path", ""); got != `C:\Tools\butler.exe` {
		t.Fatalf("butler path = %q after saving another setting", got)
	}
	if hs.s.Store.Setting("notify.passes", "") != "on" || hs.s.Queue.EngineSlots() != 2 {
		t.Fatal("a partial save changed or missed a setting")
	}
	// The dashboard's own form sends every field: an unticked checkbox turns off.
	hs.do("POST", "/settings", url.Values{"form": {"settings"}, "butler.path": {`C:\Tools\butler.exe`}, "queue.engineSlots": {"2"}}, nil)
	if hs.s.Store.Setting("notify.passes", "x") != "" {
		t.Fatal("unticking a checkbox in the form should turn it off")
	}
}
