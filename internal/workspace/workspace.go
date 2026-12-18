// Package workspace keeps one git clone per project and checks out the commit a job asks for. Ignored files
// (Unity's Library folder and the like) survive between jobs, so imports stay fast.
package workspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
)

// Checkout is what Prepare needs.
type Checkout struct {
	Dir  string // clone folder
	Repo string // URL or local path
	Ref  string // branch, tag or commit
	// Token, when set, is sent as an HTTPS access token (GitHub fine-grained tokens and the like).
	Token string
}

// AuthEnv returns the environment that makes git send the token to the repository's own host, and the header
// value to mask in logs. The token never appears on a command line, and it is scoped to scheme://host/ so git
// doesn't also send it to submodule or LFS servers elsewhere. Repositories not reached over HTTPS get nothing.
func AuthEnv(repo, token string) (env []string, mask string) {
	if token == "" {
		return nil, ""
	}
	u, err := url.Parse(repo)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, ""
	}
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http." + u.Scheme + "://" + u.Host + "/.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic " + basic,
	}, basic
}

// Prepare clones or updates the workspace, checks out the ref and returns the commit.
func Prepare(ctx context.Context, run engine.Runner, c Checkout) (string, error) {
	c.Repo = GitURL(c.Repo)
	env, _ := AuthEnv(c.Repo, c.Token)
	env = append(env, "GIT_TERMINAL_PROMPT=0")
	git := func(args ...string) error {
		code, err := run.Run(ctx, engine.Command{Path: "git", Args: args, Dir: c.Dir, Env: env})
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("git %s failed (exit %d)", args[0], code)
		}
		return nil
	}

	if _, err := os.Stat(filepath.Join(c.Dir, ".git")); err != nil {
		if err := os.MkdirAll(filepath.Dir(c.Dir), 0o755); err != nil {
			return "", err
		}
		os.RemoveAll(c.Dir)
		code, err := run.Run(ctx, engine.Command{Path: "git", Args: []string{"clone", "--no-checkout", c.Repo, c.Dir},
			Dir: filepath.Dir(c.Dir), Env: env})
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("git clone failed (exit %d): check the repository address and access", code)
		}
	} else if err := git("remote", "set-url", "origin", c.Repo); err != nil {
		return "", err
	}
	if err := git("fetch", "--prune", "--tags", "--force", "origin", "+refs/heads/*:refs/remotes/origin/*"); err != nil {
		return "", err
	}
	commit, err := resolve(ctx, c.Dir, c.Ref)
	if err != nil {
		return "", err
	}
	if err := git("checkout", "--force", "--detach", commit); err != nil {
		return "", err
	}
	// -ffd without -x keeps ignored files (Library, Temp, Logs) so the engine does not reimport everything.
	if err := git("clean", "-ffd"); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(c.Dir, ".gitmodules")); err == nil {
		if err := git("submodule", "update", "--init", "--recursive", "--force"); err != nil {
			return "", err
		}
	}
	if usesLFS(c.Dir) {
		if err := git("lfs", "pull"); err != nil {
			return "", err
		}
	}
	return commit, nil
}

// resolve turns a branch, tag or commit into a commit id, preferring the remote branch.
func resolve(ctx context.Context, dir, ref string) (string, error) {
	if ref == "" {
		ref = "HEAD"
	}
	for _, cand := range []string{"refs/remotes/origin/" + ref, "refs/tags/" + ref, ref} {
		cmd := exec.CommandContext(ctx, "git", "rev-parse", "--verify", "--quiet", cand+"^{commit}")
		cmd.Dir = dir
		out, err := cmd.Output()
		if err == nil {
			return strings.TrimSpace(string(out)), nil
		}
	}
	return "", fmt.Errorf("branch, tag or commit %q not found in the repository", ref)
}

func usesLFS(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, ".gitattributes"))
	return err == nil && bytes.Contains(b, []byte("filter=lfs"))
}

// GitURL turns a local folder (D:\Games\MyGame) into a file:// URL. Git clones a plain path by copying its .git
// folder, ignoring --depth and --filter with a warning, which is slow for big repositories and can fail while
// another program writes to that repository; a file:// URL goes through git's normal transport. Anything else is
// returned as it is.
func GitURL(repo string) string {
	if strings.Contains(repo, "://") || strings.HasPrefix(repo, "git@") {
		return repo
	}
	info, err := os.Stat(repo)
	if err != nil || !info.IsDir() {
		return repo
	}
	abs, err := filepath.Abs(repo)
	if err != nil {
		return repo
	}
	return "file:///" + strings.TrimPrefix(filepath.ToSlash(abs), "/")
}

// LocalPath is the folder a local repository lives in (a plain path or a file:// URL), and false for remote ones.
func LocalPath(repo string) (string, bool) {
	p := repo
	if rest, ok := strings.CutPrefix(repo, "file://"); ok {
		p = rest
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:] // file:///D:/x is D:/x on Windows
		}
	} else if strings.Contains(repo, "://") || strings.HasPrefix(repo, "git@") {
		return "", false
	}
	p = filepath.FromSlash(p)
	if info, err := os.Stat(p); err != nil || !info.IsDir() {
		return "", false
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	return abs, true
}
