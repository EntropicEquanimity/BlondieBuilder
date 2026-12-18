package workspace

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestGitURL(t *testing.T) {
	dir := t.TempDir()
	got := GitURL(dir)
	if !strings.HasPrefix(got, "file:///") || !strings.HasSuffix(got, filepath.ToSlash(filepath.Base(dir))) || strings.Contains(got, `\`) {
		t.Fatalf("GitURL(%q) = %q", dir, got)
	}
	for _, keep := range []string{"https://github.com/me/game.git", "git@github.com:me/game.git", "file:///D:/x", filepath.Join(dir, "missing")} {
		if g := GitURL(keep); g != keep {
			t.Errorf("GitURL(%q) = %q, want it unchanged", keep, g)
		}
	}
}
