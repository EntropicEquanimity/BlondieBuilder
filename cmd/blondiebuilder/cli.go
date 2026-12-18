package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/agent"
)

// The command line for agents and scripts that have a shell but no MCP. It calls the running service's /mcp
// endpoint with this PC's command-line key (made automatically in the data folder), so it returns exactly what
// MCP tools return: compact JSON. Exit codes: 0 success, 1 the job failed or was cancelled, 2 usage or connection
// error, 3 still running when the wait ended.

const cliHelp = `BlondieBuilder command line (talks to the running service).

  blondiebuilder projects
  blondiebuilder add <name> <repo> [--ref BRANCH] [--folder F] [--kind K] [--targets a,b]
                                   [--no-tests] [--dotnet SLN] [--git-credential NAME]
  blondiebuilder build <project> [--template NAME] [--kind K] [--targets a,b] [--ref R]
                                 [--tests-only | --no-tests] [--suites a,b] [--filter F]
                                 [--no-publish] [--note TEXT] [--wait] [--timeout SECONDS]
  blondiebuilder job <project> [number]
  blondiebuilder wait <project> [number] [--timeout SECONDS]
  blondiebuilder log <project> [number] [--tail | --grep TEXT] [--stage NAME] [--lines N]
  blondiebuilder rerun-failed <project> [number] [--wait]
  blondiebuilder cancel <project> [number]
  blondiebuilder builds <project>
  blondiebuilder templates <project>
  blondiebuilder history <project> <test name>
  blondiebuilder publish <project> <build id> <destination> [--reason TEXT]   (asks a person)
  blondiebuilder delete-build <project> <build id> [--reason TEXT]           (asks a person)
  blondiebuilder ask <project> "<what you want approved>" [--reason TEXT]
  blondiebuilder approval <id> [--wait] [--timeout SECONDS]

Output is compact JSON (--pretty to indent). Exit codes: 0 ok, 1 job failed or cancelled,
2 usage or connection error, 3 still running when --wait/--timeout ended.
Set BB_API_KEY to act as a named agent instead of "cli".`

func runCLI(cmd string, argv []string, addr, dataDir string) int {
	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		fmt.Println(cliHelp)
		return 0
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	template := fs.String("template", "", "")
	kind := fs.String("kind", "", "")
	targets := fs.String("targets", "", "")
	ref := fs.String("ref", "", "")
	testsOnly := fs.Bool("tests-only", false, "")
	noTests := fs.Bool("no-tests", false, "")
	suites := fs.String("suites", "", "")
	filter := fs.String("filter", "", "")
	noPublish := fs.Bool("no-publish", false, "")
	note := fs.String("note", "", "")
	wait := fs.Bool("wait", false, "")
	timeout := fs.Int("timeout", 0, "")
	tail := fs.Bool("tail", false, "")
	grep := fs.String("grep", "", "")
	stage := fs.String("stage", "", "")
	lines := fs.Int("lines", 0, "")
	pretty := fs.Bool("pretty", false, "")
	reason := fs.String("reason", "", "")
	folder := fs.String("folder", "", "")
	dotnet := fs.String("dotnet", "", "")
	gitCred := fs.String("git-credential", "", "")

	// Flags may come before or after the positional arguments.
	var pos []string
	for {
		if err := fs.Parse(argv); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		argv = fs.Args()[1:]
	}
	arg := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	job := 0
	if n, err := strconv.Atoi(arg(1)); err == nil {
		job = n
	}
	split := func(s string) []string {
		var out []string
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}

	args := map[string]any{"project": arg(0)}
	if job > 0 {
		args["job"] = job
	}
	if *timeout > 0 {
		args["timeout_seconds"] = *timeout
	}
	var tool string
	switch cmd {
	case "projects":
		tool, args = "list_projects", map[string]any{}
	case "add":
		tool = "add_project"
		args = map[string]any{"name": arg(0), "repo": arg(1)}
		for k, v := range map[string]string{"ref": *ref, "folder": *folder, "kind": *kind, "dotnet_solution": *dotnet, "git_credential": *gitCred} {
			if v != "" {
				args[k] = v
			}
		}
		if t := split(*targets); len(t) > 0 {
			args["targets"] = t
		}
		if *noTests {
			args["tests"] = false
		}
		if arg(1) == "" {
			fmt.Fprintln(os.Stderr, "add needs a name and a repository: blondiebuilder add \"My Game\" https://github.com/me/game.git")
			return 2
		}
	case "build":
		tool = "start_build"
		delete(args, "job")
		set := func(k, v string) {
			if v != "" {
				args[k] = v
			}
		}
		set("template", *template)
		set("kind", *kind)
		set("ref", *ref)
		set("filter", *filter)
		set("note", *note)
		if t := split(*targets); len(t) > 0 {
			args["targets"] = t
		}
		if s := split(*suites); len(s) > 0 {
			args["suites"] = s
		}
		if *testsOnly {
			args["tests"], args["build"] = true, false
		}
		if *noTests {
			args["tests"] = false
		}
		if *noPublish {
			args["auto_publish"] = false
		}
		args["wait"] = *wait
	case "job":
		tool = "get_job"
	case "wait":
		tool = "wait_for_job"
	case "log":
		tool = "get_log"
		switch {
		case *tail:
			args["mode"] = "tail"
		case *grep != "":
			args["mode"], args["pattern"] = "search", *grep
		}
		if *stage != "" {
			args["stage"] = *stage
		}
		if *lines > 0 {
			args["lines"] = *lines
		}
	case "rerun-failed":
		tool = "rerun_failed_tests"
		args["wait"] = *wait
	case "cancel":
		tool = "cancel_job"
	case "builds":
		tool = "list_builds"
	case "templates":
		tool = "list_templates"
	case "history":
		tool = "test_history"
		args["test"] = strings.Join(pos[min(1, len(pos)):], " ")
	case "publish", "delete-build":
		tool = map[string]string{"publish": "publish_build", "delete-build": "delete_build"}[cmd]
		delete(args, "job")
		id, err := strconv.ParseInt(arg(1), 10, 64)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s needs a build id (blondiebuilder builds <project>)\n", cmd)
			return 2
		}
		args["build_id"], args["reason"] = id, *reason
		if cmd == "publish" {
			args["destination"] = arg(2)
		}
	case "ask":
		tool = "request_approval"
		delete(args, "job")
		args["summary"], args["reason"] = strings.Join(pos[min(1, len(pos)):], " "), *reason
	case "approval":
		id, err := strconv.ParseInt(arg(0), 10, 64)
		if err != nil {
			fmt.Fprintln(os.Stderr, "approval needs an approval id")
			return 2
		}
		tool, args = "wait_for_approval", map[string]any{"id": id, "timeout_seconds": 1}
		if *wait {
			args["timeout_seconds"] = *timeout
			if *timeout <= 0 {
				args["timeout_seconds"] = 600
			}
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s\n", cmd, cliHelp)
		return 2
	}
	if tool != "list_projects" && tool != "wait_for_approval" && arg(0) == "" {
		fmt.Fprintf(os.Stderr, "%s needs a project name\n", cmd)
		return 2
	}

	key := os.Getenv("BB_API_KEY")
	if key == "" {
		b, err := os.ReadFile(filepath.Join(dataDir, agent.CLIKeyFile))
		if err != nil {
			fmt.Fprintln(os.Stderr, "error: BlondieBuilder has not been started on this PC yet (no command-line key). Start it first.")
			return 2
		}
		key = strings.TrimSpace(string(b))
	}
	text, isErr, err := callTool("http://"+addr+"/mcp", key, tool, args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	if *pretty {
		var buf bytes.Buffer
		if json.Indent(&buf, []byte(text), "", "  ") == nil {
			text = buf.String()
		}
	}
	fmt.Println(text)
	if isErr {
		return 2
	}
	return exitCode(text)
}

// callTool sends one tools/call request and returns the text content.
func callTool(url, key, tool string, args map[string]any) (string, bool, error) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args}})
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	client := &http.Client{Timeout: 70 * time.Minute} // waits can be long
	resp, err := client.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("BlondieBuilder is not running at %s (start it, or pass -addr)", strings.TrimSuffix(url, "/mcp"))
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return "", false, fmt.Errorf("the key was refused: restart BlondieBuilder to renew the command-line key, or check BB_API_KEY")
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return "", false, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	var out struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", false, err
	}
	if out.Error != nil {
		return "", false, fmt.Errorf("%s", out.Error.Message)
	}
	if len(out.Result.Content) == 0 {
		return "", false, fmt.Errorf("empty answer")
	}
	return out.Result.Content[0].Text, out.Result.IsError, nil
}

// exitCode reads a job summary's state: 0 for success, 1 for failure, 3 for still running.
func exitCode(text string) int {
	var s struct {
		State string `json:"state"`
		Done  *bool  `json:"done"`
	}
	if json.Unmarshal([]byte(text), &s) != nil || s.Done == nil {
		return 0
	}
	switch {
	case !*s.Done:
		return 3
	case s.State == "failed" || s.State == "cancelled" || s.State == "unstable":
		return 1
	}
	return 0
}
