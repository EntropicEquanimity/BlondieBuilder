package workspace

import (
	"path/filepath"
	"testing"
)

func TestLocalPath(t *testing.T) {
	dir := t.TempDir()
	for _, repo := range []string{dir, GitURL(dir)} {
		got, ok := LocalPath(repo)
		if !ok || !samePath(got, dir) {
			t.Errorf("LocalPath(%q) = %q, %v; want %q", repo, got, ok, dir)
		}
	}
	for _, remote := range []string{"https://github.com/me/game.git", "git@github.com:me/game.git", filepath.Join(dir, "missing")} {
		if _, ok := LocalPath(remote); ok {
			t.Errorf("LocalPath(%q) said local", remote)
		}
	}
}

func samePath(a, b string) bool {
	ea, _ := filepath.EvalSymlinks(a)
	eb, _ := filepath.EvalSymlinks(b)
	return filepath.Clean(ea) == filepath.Clean(eb)
}
