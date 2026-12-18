// Package inspect looks inside a repository before it is cloned: its default branch, which folder holds a game
// project, and what the engine reports about it. It reads only commit and tree data plus the few files it needs.
package inspect

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/workspace"
)

// Result is what was found.
type Result struct {
	Branch     string            `json:"branch"`
	Folder     string            `json:"folder"` // project folder inside the repository ("" = root)
	Engine     string            `json:"engine,omitempty"`
	EngineName string            `json:"engineName,omitempty"`
	Found      engine.Inspection `json:"inspection"`
	Others     []string          `json:"otherProjects,omitempty"` // more project folders in the same repository
	// Projects is every project folder found, with its engine (Folder first).
	Projects []Project `json:"projects,omitempty"`
}

// Project is one game project folder in a repository.
type Project struct {
	Folder string `json:"folder"`
	Engine string `json:"engine"`
}

// Repo inspects a repository. branch "" means its default branch; folder "" picks the project nearest the root (an
// engine's own order breaks ties), else that folder's project; token is an optional HTTPS access token.
func Repo(ctx context.Context, repo, branch, folder, token string, settings map[string]string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	repo = workspace.GitURL(repo)
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if token != "" {
		auth, _ := workspace.AuthEnv(repo, token)
		env = append(env, auth...)
	}
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.Output()
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
				return "", fmt.Errorf("%s", strings.TrimSpace(firstError(string(ee.Stderr))))
			}
			return "", err
		}
		return string(out), nil
	}

	var res Result
	// The default branch, and a check that the repository is reachable.
	out, err := git("", "ls-remote", "--symref", repo, "HEAD")
	if err != nil {
		return res, fmt.Errorf("cannot read the repository %s: %v", repo, err)
	}
	def := ""
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
			def = strings.Fields(rest)[0]
		}
	}
	res.Branch = branch
	if res.Branch == "" {
		res.Branch = def
	}
	if res.Branch == "" {
		res.Branch = "main"
	}
	if out, err := git("", "ls-remote", repo, "refs/heads/"+res.Branch); err != nil || strings.TrimSpace(out) == "" {
		return res, fmt.Errorf("the repository has no branch %q (default: %s)", res.Branch, def)
	}

	// The file list, without downloading file contents.
	tmp, err := os.MkdirTemp("", "bb-inspect-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmp)
	if _, err := git(tmp, "clone", "--quiet", "--filter=blob:none", "--no-checkout", "--depth", "1", "--branch", res.Branch, repo, "r"); err != nil {
		return res, fmt.Errorf("cannot list the repository's files: %v", err)
	}
	dir := tmp + string(os.PathSeparator) + "r"
	list, err := git(dir, "ls-tree", "-r", "--name-only", "HEAD")
	if err != nil {
		return res, err
	}
	files := strings.Split(strings.TrimSpace(list), "\n")

	read := func(p string) (string, bool) {
		out, err := git(dir, "show", "HEAD:"+p)
		return out, err == nil
	}
	projects := Find(files, read)
	if len(projects) == 0 {
		return res, fmt.Errorf("no game project found in %s on %s (looked for %s)", repo, res.Branch, lookedFor())
	}
	chosen := projects[0]
	if folder = strings.Trim(strings.ReplaceAll(folder, "\\", "/"), "/"); folder != "" {
		found := false
		for _, p := range projects {
			if p.Folder == folder {
				chosen, found = p, true
				break
			}
		}
		if !found {
			return res, fmt.Errorf("%s holds no game project on %s (projects: %s)", folder, res.Branch, folders(projects))
		}
	}
	res.Folder, res.Engine = chosen.Folder, chosen.Engine
	res.Projects = append([]Project{chosen}, without(projects, chosen)...)
	for _, p := range res.Projects[1:] {
		res.Others = append(res.Others, p.Folder)
	}
	e, _ := engine.Get(chosen.Engine)
	res.EngineName = e.Name()
	res.Found = e.(engine.Inspector).Inspect(func(rel string) (string, bool) {
		if res.Folder != "" {
			rel = path.Join(res.Folder, rel)
		}
		return read(rel)
	}, settings)
	return res, nil
}

// Find lists every engine's project folders among a repository's files: nearest the root first, and for the same
// depth in engine order (by name). Engines without an Inspector can't be found this way.
func Find(files []string, read func(path string) (string, bool)) []Project {
	var projects []Project
	for _, e := range engine.All() {
		ins, ok := e.(engine.Inspector)
		if !ok {
			continue
		}
		var folders []string
		if finder, ok := e.(engine.ProjectFinder); ok {
			folders = finder.FindProjects(files, read)
		} else {
			marker := ins.Marker()
			for _, f := range files {
				if f == marker {
					folders = append(folders, "")
				} else if strings.HasSuffix(f, "/"+marker) {
					folders = append(folders, strings.TrimSuffix(f, "/"+marker))
				}
			}
		}
		for _, f := range folders {
			projects = append(projects, Project{Folder: f, Engine: e.ID()})
		}
	}
	depth := func(f string) int {
		if f == "" {
			return 0
		}
		return strings.Count(f, "/") + 1
	}
	sort.SliceStable(projects, func(i, j int) bool {
		a, b := projects[i], projects[j]
		if depth(a.Folder) != depth(b.Folder) {
			return depth(a.Folder) < depth(b.Folder)
		}
		if len(a.Folder) != len(b.Folder) {
			return len(a.Folder) < len(b.Folder)
		}
		return a.Folder < b.Folder
	})
	return projects
}

func lookedFor() string {
	var markers []string
	for _, e := range engine.All() {
		if ins, ok := e.(engine.Inspector); ok {
			markers = append(markers, e.Name()+": "+ins.Marker())
		}
	}
	return strings.Join(markers, "; ")
}

func folders(projects []Project) string {
	var out []string
	for _, p := range projects {
		f := p.Folder
		if f == "" {
			f = "(root)"
		}
		out = append(out, f)
	}
	return strings.Join(out, ", ")
}

func without(projects []Project, p Project) []Project {
	var out []Project
	for _, q := range projects {
		if q != p {
			out = append(out, q)
		}
	}
	return out
}

// firstError is git's first stderr line that is not a warning or hint, so the message names the real problem.
func firstError(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "warning:") && !strings.HasPrefix(t, "hint:") {
			return t
		}
	}
	return lines[0]
}
