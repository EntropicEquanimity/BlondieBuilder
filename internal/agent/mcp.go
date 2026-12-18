package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
)

// MCP serves the Model Context Protocol over HTTP (the "streamable HTTP" transport, answering each request with
// JSON). Every request needs an agent key: Authorization: Bearer bbk_...

// MCP is the HTTP handler for /mcp.
type MCP struct {
	Service *Service
	Store   *store.Store
	Version string
}

const instructions = `BlondieBuilder runs headless tests and builds for game projects on this PC and keeps the results.
Results are already digested: failing tests come with message and file:line, failed steps with parsed compiler errors. Read get_log only when that is not enough.
New game: add_project {name, repo} (it finds the branch, folder and engine). Typical loop: list_projects -> start_build {wait:true} (or start_build then wait_for_job) -> fix what "failures" or "log.errors" point at -> push -> start_build again. rerun_failed_tests checks only the failed tests on the same commit.
Saved setups: list_templates; start_build {template:"name"}. Without one, start_build uses the project's build default, else its settings.
A person can watch and take over in the dashboard (the "url" field). If a project is under human control (lockedBy), only read tools work there.
Publishing and deleting builds always need a person: publish_build / delete_build / request_approval return a request; wait_for_approval returns the decision and any note.`

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var supportedVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

func (m *MCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "BlondieBuilder MCP: POST JSON-RPC requests here", http.StatusMethodNotAllowed)
		return
	}
	name, ok := Authenticate(m.Store, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if !ok && m.Store.Health() != nil { // the key may be fine: the database couldn't be read to check it
		http.Error(w, "BlondieBuilder can't read its database ("+m.Store.Health().Error()+"); restart it from the dashboard's Server box", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="BlondieBuilder"`)
		http.Error(w, "missing or unknown agent key: create one on the dashboard's Agents page", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	actor := "agent:" + name
	body = []byte(strings.TrimSpace(string(body)))
	if len(body) > 0 && body[0] == '[' { // a batch
		var reqs []rpcRequest
		if err := json.Unmarshal(body, &reqs); err != nil {
			writeJSON(w, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
			return
		}
		var out []rpcResponse
		for _, req := range reqs {
			if resp, ok := m.handle(r.Context(), req, actor); ok {
				out = append(out, resp)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, out)
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
		return
	}
	resp, ok := m.handle(r.Context(), req, actor)
	if !ok {
		w.WriteHeader(http.StatusAccepted) // a notification
		return
	}
	writeJSON(w, resp)
}

// handle answers one request; ok is false for notifications, which get no answer.
func (m *MCP) handle(ctx context.Context, req rpcRequest, actor string) (rpcResponse, bool) {
	if len(req.ID) == 0 || strings.HasPrefix(req.Method, "notifications/") {
		return rpcResponse{}, false
	}
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		version := supportedVersions[0]
		for _, v := range supportedVersions {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		resp.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "blondiebuilder", "version": m.Version},
			"instructions":    instructions,
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": toolList}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &rpcError{-32602, "bad params"}
			break
		}
		result, err := m.call(ctx, p.Name, p.Arguments, actor)
		if err != nil {
			resp.Result = toolResult(map[string]string{"error": err.Error()}, true)
			break
		}
		resp.Result = toolResult(result, false)
	default:
		resp.Error = &rpcError{-32601, "method not found: " + req.Method}
	}
	return resp, true
}

// toolResult wraps a value as MCP text content: compact JSON, with empty fields left out to save tokens.
func toolResult(v any, isError bool) map[string]any {
	b, _ := json.Marshal(v)
	return map[string]any{"content": []map[string]string{{"type": "text", "text": string(b)}}, "isError": isError}
}

// Call runs a tool by name (the command line uses this too, through /mcp).
func (m *MCP) call(ctx context.Context, name string, raw json.RawMessage, actor string) (any, error) {
	var a args
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, fmt.Errorf("bad arguments for %s: %v", name, err)
		}
	}
	s := m.Service
	switch name {
	case "list_projects":
		return s.Projects()
	case "start_build":
		sum, err := s.Start(RunRequest{Project: a.Project, Template: a.Template, Ref: a.Ref, Kind: a.Kind, Targets: a.Targets,
			Tests: a.Tests, Build: a.Build, Suites: a.Suites, Filter: a.Filter, AutoPublish: a.AutoPublish, Note: a.Note}, actor)
		if err != nil || !a.Wait {
			return sum, err
		}
		return s.Wait(ctx, a.Project, sum.Job, a.timeout())
	case "get_job":
		return s.Job(a.Project, a.Job)
	case "wait_for_job":
		return s.Wait(ctx, a.Project, a.Job, a.timeout())
	case "get_log":
		return s.Log(LogRequest{Project: a.Project, Job: a.Job, Mode: a.Mode, Pattern: a.Pattern, Stage: a.Stage, Lines: a.Lines})
	case "cancel_job":
		return s.Cancel(a.Project, a.Job, actor)
	case "rerun_failed_tests":
		sum, err := s.RerunFailed(a.Project, a.Job, actor)
		if err != nil || !a.Wait {
			return sum, err
		}
		return s.Wait(ctx, a.Project, sum.Job, a.timeout())
	case "list_builds":
		return s.Builds(a.Project)
	case "list_templates":
		return s.Templates(a.Project)
	case "test_history":
		return s.TestHistory(a.Project, a.Test)
	case "publish_build":
		return s.PublishBuild(a.Project, a.BuildID, a.Destination, a.Reason, actor)
	case "delete_build":
		return s.DeleteBuild(a.Project, a.BuildID, a.Reason, actor)
	case "request_approval":
		return s.RequestApproval(a.Project, a.Summary, a.Reason, actor)
	case "wait_for_approval":
		return s.WaitApproval(ctx, a.ID, a.timeout())
	case "add_project":
		return s.AddProject(ctx, AddProjectRequest{Name: a.Name, Repo: a.Repo, Branch: a.Ref, Folder: a.Folder, Engine: a.Engine,
			Kind: a.Kind, Targets: a.Targets, Tests: a.Tests, Suites: a.Suites, DotnetSolution: a.DotnetSolution, GitCredential: a.GitCredential}, actor)
	case "list_automations":
		return s.ListAutomations(a.Project)
	case "get_resources":
		return s.Resources(), nil
	case "run_automation":
		sum, err := s.RunAutomation(a.Name, actor)
		if err != nil || !a.Wait || sum.Done {
			return sum, err
		}
		return s.Wait(ctx, sum.Project, sum.Job, a.timeout())
	}
	return nil, fmt.Errorf("unknown tool %q", name)
}

// args is every tool's arguments in one struct; each tool reads what it needs.
type args struct {
	Project        string   `json:"project"`
	Job            int      `json:"job"`
	Template       string   `json:"template"`
	Ref            string   `json:"ref"`
	Kind           string   `json:"kind"`
	Targets        []string `json:"targets"`
	Tests          *bool    `json:"tests"`
	Build          *bool    `json:"build"`
	Suites         []string `json:"suites"`
	Filter         string   `json:"filter"`
	AutoPublish    *bool    `json:"auto_publish"`
	Note           string   `json:"note"`
	Wait           bool     `json:"wait"`
	Timeout        int      `json:"timeout_seconds"`
	Mode           string   `json:"mode"`
	Pattern        string   `json:"pattern"`
	Stage          string   `json:"stage"`
	Lines          int      `json:"lines"`
	Test           string   `json:"test"`
	BuildID        int64    `json:"build_id"`
	Destination    string   `json:"destination"`
	Reason         string   `json:"reason"`
	Summary        string   `json:"summary"`
	ID             int64    `json:"id"`
	Repo           string   `json:"repo"`
	Folder         string   `json:"folder"`
	Engine         string   `json:"engine"`
	DotnetSolution string   `json:"dotnet_solution"`
	GitCredential  string   `json:"git_credential"`
	Name           string   `json:"name"`
}

func (a args) timeout() time.Duration {
	t := a.Timeout
	if t <= 0 {
		t = 600
	}
	if t > 3600 {
		t = 3600
	}
	return time.Duration(t) * time.Second
}

// ---- tool definitions ----

func obj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func num(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
func boolean(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func strs(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

var (
	pProject = str("Project name or id")
	pJob     = num("Job number; omit for the newest")
	pWait    = boolean("Block until the job ends and return the result (saves polling)")
	pTimeout = num("Max seconds to wait (default 600, max 3600)")
)

var toolList = []map[string]any{
	{"name": "add_project", "description": "Register a game from a Git URL or local folder. Finds the default branch, the project folder and the engine version by itself; reports what tests and builds will need. Starts nothing.",
		"inputSchema": obj(map[string]any{"name": str("Project name"), "repo": str("Git URL or local folder"),
			"ref": str("Branch (default: the repository's default)"), "folder": str("Project folder inside the repo (default: the one nearest the root); picks that project's engine"),
			"kind": str("Default build kind"), "targets": strs("Default targets (default: windows)"), "tests": boolean("Run tests before builds (default true)"),
			"suites": strs("Test suites"), "dotnet_solution": str("Engine-free test solution to run with dotnet test"),
			"git_credential": str("Credential holding a token for a private HTTPS repo")}, "name", "repo")},
	{"name": "list_projects", "description": "Projects with their targets, saved setups, last and running job.",
		"inputSchema": obj(map[string]any{})},
	{"name": "start_build", "description": "Run tests and/or a build. Unset options come from the template, else the project's build default, else its settings. Returns a digest; with wait=true, the finished result.",
		"inputSchema": obj(map[string]any{
			"project": pProject, "template": str("Saved setup name, or \"default\""),
			"ref": str("Branch, tag or commit"), "kind": str("compile | development | debug | profiling | release"),
			"targets": strs("e.g. windows, webgl, linux, macos, android, ios"),
			"tests":   boolean("Run tests"), "build": boolean("Build"), "suites": strs("Test suites, e.g. editmode, playmode, dotnet"),
			"filter": str("Test filter (Unity: assembly name globs)"), "auto_publish": boolean("Run Auto publish destinations"),
			"note": str("Why this run"), "wait": pWait, "timeout_seconds": pTimeout,
		}, "project")},
	{"name": "wait_for_job", "description": "Block until a job ends (or the timeout), then return its digest: stages, test counts, failures with file:line, parsed errors, builds.",
		"inputSchema": obj(map[string]any{"project": pProject, "job": pJob, "timeout_seconds": pTimeout}, "project")},
	{"name": "get_job", "description": "A job's digest right now, without waiting.",
		"inputSchema": obj(map[string]any{"project": pProject, "job": pJob}, "project")},
	{"name": "get_log", "description": "Part of a job log: error lines (default), the tail, or lines matching a pattern. Only when the digest is not enough.",
		"inputSchema": obj(map[string]any{"project": pProject, "job": pJob, "mode": str("errors | tail | search"),
			"pattern": str("Text to find (search mode)"), "stage": str("Only this stage, e.g. \"Build: windows\""), "lines": num("Max lines (default 40, max 400)")}, "project")},
	{"name": "rerun_failed_tests", "description": "Run only the failed tests of a job, on the same commit, without building.",
		"inputSchema": obj(map[string]any{"project": pProject, "job": pJob, "wait": pWait, "timeout_seconds": pTimeout}, "project")},
	{"name": "cancel_job", "description": "Cancel a queued or running job; its engine processes are killed.",
		"inputSchema": obj(map[string]any{"project": pProject, "job": pJob}, "project")},
	{"name": "list_builds", "description": "Kept builds with paths and play links.",
		"inputSchema": obj(map[string]any{"project": pProject}, "project")},
	{"name": "list_templates", "description": "The project's build default and saved templates.",
		"inputSchema": obj(map[string]any{"project": pProject}, "project")},
	{"name": "test_history", "description": "One test's recent results (to tell flaky from broken).",
		"inputSchema": obj(map[string]any{"project": pProject, "test": str("Full test name")}, "project", "test")},
	{"name": "publish_build", "description": "Ask a person to publish a build (ids and destinations from list_builds). Returns an approval request; nothing uploads until they approve.",
		"inputSchema": obj(map[string]any{"project": pProject, "build_id": num("Build id"), "destination": str("Destination name"), "reason": str("Why, for the person deciding")}, "project", "build_id", "destination")},
	{"name": "delete_build", "description": "Ask a person to delete a kept build. Returns an approval request.",
		"inputSchema": obj(map[string]any{"project": pProject, "build_id": num("Build id"), "reason": str("Why")}, "project", "build_id")},
	{"name": "request_approval", "description": "Ask a person for anything the other tools don't cover, or to release a project they took control of. Their answer comes back in the note.",
		"inputSchema": obj(map[string]any{"project": pProject, "summary": str("What you want approved, in one line"), "reason": str("Why")}, "project", "summary")},
	{"name": "wait_for_approval", "description": "Block until a person approves or rejects a request (or the timeout); returns their decision and note.",
		"inputSchema": obj(map[string]any{"id": num("Approval id"), "timeout_seconds": pTimeout}, "id")},
	{"name": "list_automations", "description": "Saved automations (scheduled, on-commit or manual builds and script tasks) with when they run.",
		"inputSchema": obj(map[string]any{"project": str("Only this project (optional)")})},
	{"name": "get_resources", "description": "The PC's free memory and CPU load, and what each running job's processes use (Unity, compilers...). Check it before starting another build on a busy PC.",
		"inputSchema": obj(map[string]any{})},
	{"name": "run_automation", "description": "Run an automation now, e.g. a saved maintenance script. Skipped while its last job still runs.",
		"inputSchema": obj(map[string]any{"name": str("Automation name or id"), "wait": pWait, "timeout_seconds": pTimeout}, "name")},
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
