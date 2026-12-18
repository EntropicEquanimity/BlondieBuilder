package unity

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverAndSelect(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "ProjectSettings", "ProjectVersion.txt"), "m_EditorVersion: 6000.6.3f1\nm_EditorVersionWithRevision: x\n")
	write(t, filepath.Join(dir, "Assets", "Game", "Game.asmdef"), `{"name":"Game"}`)
	write(t, filepath.Join(dir, "Assets", "Tests", "Edit", "Game.Tests.EditMode.asmdef"),
		"\xEF\xBB\xBF"+`{"name":"Game.Tests.EditMode","references":["UnityEngine.TestRunner","UnityEditor.TestRunner","Game"],"includePlatforms":["Editor"]}`)
	write(t, filepath.Join(dir, "Assets", "Tests", "Play", "Game.Tests.PlayMode.asmdef"),
		`{"name":"Game.Tests.PlayMode","references":["GUID:27619889b8ba8c24980f49ee34dbb44a"],"includePlatforms":[]}`)
	write(t, filepath.Join(dir, "Packages", "com.me.tool", "Tests", "Me.Tool.Tests.asmdef"),
		`{"name":"Me.Tool.Tests","precompiledReferences":["nunit.framework.dll"],"includePlatforms":["Editor"]}`)
	write(t, filepath.Join(dir, "Assets", "Samples~", "Hidden.Tests.asmdef"),
		`{"name":"Hidden.Tests","references":["UnityEngine.TestRunner"],"includePlatforms":["Editor"]}`)

	u := New()
	info, ok := u.Detect(dir)
	if !ok || info.Version != "6000.6.3f1" {
		t.Fatalf("detect = %+v %v", info, ok)
	}
	all, err := DiscoverTestAssemblies(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("found %+v", all)
	}
	if got := SelectAssemblies(all, true, ""); !reflect.DeepEqual(got, []string{"Game.Tests.EditMode", "Me.Tool.Tests"}) {
		t.Errorf("editmode = %v", got)
	}
	if got := SelectAssemblies(all, false, ""); !reflect.DeepEqual(got, []string{"Game.Tests.PlayMode"}) {
		t.Errorf("playmode = %v", got)
	}
	if got := SelectAssemblies(all, true, "Game.*; !*.PlayMode"); !reflect.DeepEqual(got, []string{"Game.Tests.EditMode"}) {
		t.Errorf("filtered = %v", got)
	}
	if got := SelectAssemblies(all, true, "!Me.*"); !reflect.DeepEqual(got, []string{"Game.Tests.EditMode"}) {
		t.Errorf("exclude only = %v", got)
	}
}

func TestTestFilterEscapesParameterisedNames(t *testing.T) {
	got := TestFilter([]string{"A.B.Run(Direct)", "A.B.Plain"})
	want := `^A\.B\.Run\(Direct\)$;^A\.B\.Plain$`
	if got != want {
		t.Fatalf("filter = %s, want %s", got, want)
	}
}

func TestFindEditorReportsVersion(t *testing.T) {
	root := t.TempDir()
	_, err := FindEditor("1234.5.6f1", root)
	if err == nil {
		t.Fatal("found a missing editor")
	}
	exe := editorExe(filepath.Join(root, "1234.5.6f1"))
	write(t, exe, "")
	got, err := FindEditor("1234.5.6f1", root)
	if err != nil || got != exe {
		t.Fatalf("editor = %q, %v", got, err)
	}
}
