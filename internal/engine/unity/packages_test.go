package unity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePackageLinks(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string) {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk("Lib/Packages/com.me.lib")              // a sibling checkout, beside the game's folder
	mk("Games/Game/Packages/com.me.in")        // an embedded package inside the game's repository
	mk("AppData/ws/2-game/Packages/com.me.in") // the workspace clone, deeper, has the embedded one too
	src := filepath.Join(root, "Games", "Game", "Packages")
	work := filepath.Join(root, "AppData", "ws", "2-game", "Packages")

	manifest := `{"dependencies": {
  "com.me.lib": "file:../../../Lib/Packages/com.me.lib",
  "com.me.in": "file:com.me.in",
  "com.me.abs": "file:D:/Somewhere/com.me.abs",
  "com.me.gone": "file:../../../Nope/com.me.gone",
  "com.unity.ugui": "2.0.0"
}}`
	got, n := resolvePackageLinks(manifest, work, src)
	if n != 1 {
		t.Fatalf("rewrote %d links, want 1:\n%s", n, got)
	}
	want := `"file:` + filepath.ToSlash(filepath.Join(root, "Lib", "Packages", "com.me.lib")) + `"`
	if !strings.Contains(got, want) {
		t.Errorf("sibling link not resolved; want %s in\n%s", want, got)
	}
	for _, keep := range []string{`"file:com.me.in"`, `"file:D:/Somewhere/com.me.abs"`, `"file:../../../Nope/com.me.gone"`, `"2.0.0"`} {
		if !strings.Contains(got, keep) {
			t.Errorf("%s changed:\n%s", keep, got)
		}
	}
}
