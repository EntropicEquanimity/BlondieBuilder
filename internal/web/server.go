// Package web is the dashboard: server-rendered pages with a little JavaScript for live logs, polling and the
// command palette. It listens on localhost; other devices need a password (see auth.go).
package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/agent"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/automation"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/queue"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Server is the dashboard.
type Server struct {
	Store   *store.Store
	Vault   *secrets.Vault
	Exec    *pipeline.Executor
	Queue   *queue.Queue
	DataDir string
	Version string

	// Control stops or restarts the whole service (set by main).
	Control *Control
	// MCP is the agent endpoint served at /mcp (set by main).
	MCP http.Handler
	// Agents carries out takeover and approval decisions (set by main).
	Agents *agent.Service
	// Scheduler runs automations (set by main).
	Scheduler *automation.Scheduler
	// Addr is the address the dashboard listens on, for the setup commands shown to people.
	Addr string

	pages    map[string]map[string]*template.Template // language -> page -> template
	sessions sync.Map                                 // token -> expiry (time.Time)
}

// Handler returns the dashboard's HTTP handler.
func (s *Server) Handler() (http.Handler, error) {
	if err := s.parseTemplates(); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(static))))

	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginPost)
	mux.HandleFunc("POST /logout", s.logout)

	mux.HandleFunc("GET /projects/new", s.projectForm)
	mux.HandleFunc("POST /projects/new", s.projectSave)
	mux.HandleFunc("GET /projects/{id}", s.projectPage)
	mux.HandleFunc("GET /projects/{id}/configure", s.projectForm)
	mux.HandleFunc("POST /projects/{id}/configure", s.projectSave)
	mux.HandleFunc("POST /projects/{id}/delete", s.projectDelete)
	mux.HandleFunc("GET /projects/{id}/export", s.projectExport)
	mux.HandleFunc("POST /projects/{id}/import", s.projectImport)
	mux.HandleFunc("GET /projects/{id}/publish/new", s.destForm)
	mux.HandleFunc("GET /projects/{id}/publish/{dest}", s.destForm)
	mux.HandleFunc("POST /projects/{id}/publish/save", s.destSave)
	mux.HandleFunc("POST /projects/{id}/publish/{dest}/delete", s.destDelete)
	mux.HandleFunc("GET /projects/{id}/steps/new", s.stepForm)
	mux.HandleFunc("GET /projects/{id}/steps/{idx}", s.stepForm)
	mux.HandleFunc("POST /projects/{id}/steps/save", s.stepSave)
	mux.HandleFunc("POST /projects/{id}/steps/{idx}/delete", s.stepDelete)
	mux.HandleFunc("GET /projects/{id}/tests", s.testHistory)

	mux.HandleFunc("GET /projects/{id}/build", s.buildForm)
	mux.HandleFunc("POST /projects/{id}/build", s.buildStart)
	mux.HandleFunc("POST /projects/{id}/build/default", s.saveDefaultRun)
	mux.HandleFunc("POST /projects/{id}/build/default/delete", s.deleteDefaultRun)
	mux.HandleFunc("POST /projects/{id}/templates", s.saveTemplate)
	mux.HandleFunc("POST /projects/{id}/templates/{tid}/delete", s.deleteTemplate)
	mux.HandleFunc("GET /projects/{id}/jobs/{n}", s.jobPage)
	mux.HandleFunc("GET /projects/{id}/jobs/{n}/stages", s.jobStages)
	mux.HandleFunc("GET /projects/{id}/jobs/{n}/status", s.jobStatus)
	mux.HandleFunc("GET /projects/{id}/jobs/{n}/log", s.jobLogRaw)
	mux.HandleFunc("GET /projects/{id}/jobs/{n}/stream", s.jobLogStream)
	mux.HandleFunc("POST /projects/{id}/jobs/{n}/cancel", s.jobCancel)
	mux.HandleFunc("POST /projects/{id}/jobs/{n}/rerun", s.jobRerun)
	mux.HandleFunc("POST /projects/{id}/jobs/{n}/rerun-failed", s.jobRerunFailed)

	mux.HandleFunc("POST /builds/{id}/publish/{dest}", s.buildPublish)
	mux.HandleFunc("POST /builds/{id}/open", s.buildOpenFolder)
	mux.HandleFunc("GET /builds/{id}/download", s.buildDownload)
	mux.HandleFunc("GET /play/{id}/{path...}", s.playRedirect)

	mux.HandleFunc("GET /credentials", s.credentialsPage)
	mux.HandleFunc("POST /credentials", s.credentialSave)
	mux.HandleFunc("POST /credentials/{name}/delete", s.credentialDelete)
	mux.HandleFunc("POST /credentials/{name}/test", s.credentialTest)
	mux.HandleFunc("GET /settings", s.settingsPage)
	mux.HandleFunc("POST /settings", s.settingsSave)
	mux.HandleFunc("GET /activity", s.activityPage)
	mux.HandleFunc("GET /resources", s.resourcesPage)
	mux.HandleFunc("GET /partials/resources", s.resourcesPartial)
	mux.HandleFunc("POST /queue/pause", s.queuePause)
	mux.HandleFunc("POST /queue/resume", s.queueResume)
	mux.HandleFunc("GET /partials/sidebar", s.sidebarPartial)
	mux.HandleFunc("GET /lang", s.setLang)
	mux.HandleFunc("POST /projects/{id}/control", s.takeControl)
	mux.HandleFunc("POST /projects/{id}/release", s.releaseControl)
	mux.HandleFunc("GET /automations", s.automationsPage)
	mux.HandleFunc("GET /automations/new", s.automationForm)
	mux.HandleFunc("GET /automations/{aid}", s.automationForm)
	mux.HandleFunc("POST /automations/save", s.automationSave)
	mux.HandleFunc("POST /automations/{aid}/delete", s.automationDelete)
	mux.HandleFunc("POST /automations/{aid}/run", s.automationRun)
	mux.HandleFunc("POST /automations/{aid}/toggle", s.automationToggle)
	mux.HandleFunc("GET /approvals", s.approvalsPage)
	mux.HandleFunc("POST /approvals/{aid}/approve", s.approve)
	mux.HandleFunc("POST /approvals/{aid}/reject", s.reject)
	mux.HandleFunc("GET /agents", s.agentsPage)
	mux.HandleFunc("POST /agents", s.agentCreate)
	mux.HandleFunc("POST /agents/{id}/delete", s.agentDelete)
	if s.MCP != nil {
		mux.Handle("/mcp", s.MCP)
	}
	mux.HandleFunc("POST /server/stop", s.serverStop)
	mux.HandleFunc("POST /server/restart", s.serverRestart)

	csrf := http.NewCrossOriginProtection()
	return s.guard(csrf.Handler(mux)), nil
}

// PlayHandler serves WebGL builds, and nothing else, on their own port (see PlayAddr). A build is game code: on
// the dashboard's origin its scripts could post to the dashboard as you (approve their own publish requests,
// make agent keys). From another port their requests are same-site, not same-origin, so CrossOriginProtection
// and humanOnly refuse them, and the browser hides the dashboard's answers from them.
func (s *Server) PlayHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /play/{id}/{path...}", s.play)
	return s.guard(mux)
}

// PlayAddr is where WebGL builds are served for a dashboard address: the same host, the next port.
func PlayAddr(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	n, err := strconv.Atoi(port)
	if err != nil || n <= 0 || n >= 65535 {
		return "", fmt.Errorf("bad port in %s", addr)
	}
	return net.JoinHostPort(host, strconv.Itoa(n+1)), nil
}

// playRedirect sends /play links on the dashboard to the play port, on the host the browser used.
func (s *Server) playRedirect(w http.ResponseWriter, r *http.Request) {
	hostport := r.Host
	if _, _, err := net.SplitHostPort(hostport); err != nil {
		hostport = net.JoinHostPort(strings.Trim(hostport, "[]"), "80")
	}
	play, err := PlayAddr(hostport)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	target := "http://" + play + r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// ---- rendering ----

// View is what every page template gets.
type View struct {
	Title    string
	Nav      string
	Flash    string
	Error    string
	Side     Sidebar
	Palette  template.JS
	Remote   bool
	Version  string
	D        any
	Template string
	Lang     string
	Langs    []Language
	I18n     template.JS
	// DBError is a recent database error: shown so a database that can't be read doesn't pass for an empty one.
	DBError string
}

// Sidebar is the always-visible queue and executor panel.
type Sidebar struct {
	System  usage.SystemInfo // the PC's memory and CPU, for the line under the executors
	Paused  bool
	Pending int // approvals waiting for a person
	Lanes   []LaneView
	Queued  []JobRow
	Updated time.Time
}

// LaneView is one executor.
type LaneView struct {
	Name    string
	Running []JobRow // the engine lane can run several (Settings > Builds at the same time)
}

// JobRow is a job with its project name.
type JobRow struct {
	model.Job
	ProjectName string
	Stage       string
}

func (s *Server) sidebar() Sidebar {
	sb := Sidebar{Paused: s.Queue.Paused(), Updated: time.Now(), Pending: s.Store.PendingApprovals(), System: usage.Latest()}
	jobs, _ := s.Store.ActiveJobs()
	names := s.projectNames()
	engineLane := LaneView{Name: "Engine (tests and builds)"}
	uploadLane := LaneView{Name: "Uploads"}
	taskLane := LaneView{Name: "Tasks"} // script tasks run beside builds and uploads, in their own queue lane
	var runningIDs []int64
	for _, j := range jobs {
		if j.State == model.Running {
			runningIDs = append(runningIDs, j.ID)
		}
	}
	stages, _ := s.Store.StagesForJobs(runningIDs...)
	for _, j := range jobs {
		row := JobRow{Job: j, ProjectName: names[j.ProjectID]}
		if st := stages[j.ID]; len(st) > 0 {
			row.Stage = st[len(st)-1].Name
		}
		if j.State == model.Running {
			r := row
			switch j.Type {
			case model.JobPublish:
				uploadLane.Running = append(uploadLane.Running, r)
			case model.JobTask:
				taskLane.Running = append(taskLane.Running, r)
			default:
				engineLane.Running = append(engineLane.Running, r)
			}
			continue
		}
		sb.Queued = append(sb.Queued, row)
	}
	sb.Lanes = []LaneView{engineLane, uploadLane, taskLane}
	return sb
}

func (s *Server) projectNames() map[int64]string {
	out := map[int64]string{}
	list, _ := s.Store.ListProjects()
	for _, p := range list {
		out[p.ID] = p.Name
	}
	return out
}

func (s *Server) palette() template.JS {
	type item struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	var items []item
	list, _ := s.Store.ListProjects()
	for _, p := range list {
		items = append(items, item{p.ID, p.Name})
	}
	b, _ := json.Marshal(items)
	return template.JS(b)
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, page, title, nav string, data any) {
	lang := s.lang(r)
	t, ok := s.pages[lang][page]
	if !ok {
		http.Error(w, "unknown page "+page, 500)
		return
	}
	v := View{Title: T(lang, title), Nav: nav, Flash: T(lang, r.URL.Query().Get("ok")), Error: T(lang, r.URL.Query().Get("err")),
		Remote: !isLoopback(r), Version: s.Version, D: data, Template: page, Palette: "[]",
		Lang: lang, Langs: Languages, I18n: catalogJS(lang)}
	if isLoopback(r) || s.signedIn(r) { // nothing about projects before signing in
		v.Side, v.Palette = s.sidebar(), s.palette()
		if err := s.Store.Health(); err != nil {
			v.DBError = err.Error()
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, "layout", v); err != nil {
		log.Printf("render %s: %v", page, err)
	}
}

func (s *Server) partial(w http.ResponseWriter, r *http.Request, page, name string, data any) {
	t, ok := s.pages[s.lang(r)][page]
	if !ok {
		http.Error(w, "unknown page", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("partial %s/%s: %v", page, name, err)
	}
}

func (s *Server) parseTemplates() error {
	s.pages = map[string]map[string]*template.Template{}
	entries, err := templateFS.ReadDir("templates")
	if err != nil {
		return err
	}
	for _, l := range Languages {
		s.pages[l.Code] = map[string]*template.Template{}
		for _, e := range entries {
			name := e.Name()
			if name == "layout.html" {
				continue
			}
			t, err := template.New(name).Funcs(funcsFor(l.Code)).ParseFS(templateFS, "templates/layout.html", "templates/"+name)
			if err != nil {
				return fmt.Errorf("template %s: %w", name, err)
			}
			s.pages[l.Code][strings.TrimSuffix(name, ".html")] = t
		}
	}
	return nil
}

var funcs = template.FuncMap{
	"dur": func(d time.Duration) string {
		if d <= 0 {
			return "–"
		}
		return humanDuration(d)
	},
	"bytes": func(n int64) string { return humanBytes(n) },
	"pct": func(a, b int64) int {
		if b <= 0 {
			return 0
		}
		return int(min(100, max(0, a*100/b)))
	},
	"short": func(s string) string {
		if len(s) > 7 {
			return s[:7]
		}
		return s
	},
	"stamp": func(t time.Time) string { return t.Format("2 Jan 2006 15:04") },
	"has": func(list any, v any) bool {
		rv := reflect.ValueOf(list)
		if rv.Kind() != reflect.Slice {
			return false
		}
		want := fmt.Sprint(v)
		for i := 0; i < rv.Len(); i++ {
			if fmt.Sprint(rv.Index(i).Interface()) == want {
				return true
			}
		}
		return false
	},
	"join": func(list any, sep string) string {
		rv := reflect.ValueOf(list)
		if rv.Kind() != reflect.Slice {
			return ""
		}
		parts := make([]string, rv.Len())
		for i := range parts {
			parts[i] = fmt.Sprint(rv.Index(i).Interface())
		}
		return strings.Join(parts, sep)
	},
	"firstLine": func(s string) string {
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			return s[:i]
		}
		return s
	},
	"add":   func(a, b int) int { return a + b },
	"list":  func(v ...string) []string { return v },
	"lines": func(list []string) string { return strings.Join(list, "\n") },
	"dict": func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[fmt.Sprint(kv[i])] = kv[i+1]
		}
		return m
	},
	"credGroups": func(list []secrets.Meta, prefer string) []secrets.Group { return secrets.Grouped(list, prefer) },
	"credKinds":  func() []secrets.Kind { return secrets.Kinds },
	"kindOf":     func(id string) secrets.Kind { return secrets.LookupKind(id) },
}

// ---- security ----

// guard enforces where requests may come from:
//   - from this PC (loopback), the Host header must be a loopback name, which stops DNS-rebinding attacks;
//   - from any other device, a signed-in session is required (see auth.go).
//
// Cross-site form posts are stopped by net/http's CrossOriginProtection, wrapped inside.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		if isLoopback(r) {
			if !loopbackHost(r.Host) {
				http.Error(w, "BlondieBuilder only answers to localhost addresses", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		// /mcp checks its own agent keys.
		if strings.HasPrefix(r.URL.Path, "/static/") || r.URL.Path == "/login" || r.URL.Path == "/mcp" || s.signedIn(r) {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		http.Error(w, "sign in first", http.StatusUnauthorized)
	})
}

func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// actor names who did something, for the audit log.
func actor(r *http.Request) string {
	if isLoopback(r) {
		return "you (this PC)"
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return "you (" + host + ")"
}

// ---- small helpers ----

func pathID(r *http.Request, key string) (int64, bool) {
	v, err := strconv.ParseInt(r.PathValue(key), 10, 64)
	return v, err == nil
}

func redirect(w http.ResponseWriter, r *http.Request, to, okMsg string) {
	if okMsg != "" {
		sep := "?"
		if strings.Contains(to, "?") {
			sep = "&"
		}
		to += sep + "ok=" + urlEscape(okMsg)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func redirectErr(w http.ResponseWriter, r *http.Request, to string, err error) {
	sep := "?"
	if strings.Contains(to, "?") {
		sep = "&"
	}
	http.Redirect(w, r, to+sep+"err="+urlEscape(err.Error()), http.StatusSeeOther)
}

func humanDuration(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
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

// now is the clock for form validation.
func (s *Server) now() time.Time { return time.Now() }
