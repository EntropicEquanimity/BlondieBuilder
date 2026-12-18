package inspect

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine/entro"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine/unity"
)

// gitRepo makes a committed repository from files (path -> content) on branch main.
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	for rel, content := range files {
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
	return repo
}

// A repository like BlondieUtils: a Unity project at the root and an Entro game deeper in. The root project stays the
// default (as before Entro, although Entro sorts first), and asking for the Entro folder gives the Entro engine.
func TestPicksAmongEngines(t *testing.T) {
	engine.Register(unity.New())
	engine.Register(entro.New())
	repo := gitRepo(t, map[string]string{
		"ProjectSettings/ProjectVersion.txt": "m_EditorVersion: 1234.5.6f1\n",
		"Assets/a.txt":                       "x",
		"dotnet/Lib/Lib.csproj":              `<Project Sdk="Microsoft.NET.Sdk" />`,
		"Entro/Samples/Slice/Slice.csproj":   `<Project><Import Project="$(EntroRoot)src\Entro.Runtime\build\Entro.Game.targets" /></Project>`,
		"Entro/Samples/Slice/assets/a.forma": "box",
	})
	settings := map[string]string{unity.SettingEditorRoots: t.TempDir(), entro.SettingGlobalRepo: "https://example.com/Entro.git"}
	res, err := Repo(context.Background(), repo, "", "", "", settings)
	if err != nil {
		t.Fatal(err)
	}
	if res.Engine != "unity" || res.Folder != "" || len(res.Others) != 1 || res.Others[0] != "Entro/Samples/Slice" {
		t.Fatalf("default = %+v", res)
	}
	if len(res.Projects) != 2 || res.Projects[1] != (Project{Folder: "Entro/Samples/Slice", Engine: "entro"}) {
		t.Fatalf("projects = %+v", res.Projects)
	}
	res, err = Repo(context.Background(), repo, "", `Entro\Samples\Slice\`, "", settings)
	if err != nil {
		t.Fatal(err)
	}
	if res.Engine != "entro" || res.EngineName != "Entro" || res.Folder != "Entro/Samples/Slice" || res.Found.Version != "source" {
		t.Fatalf("entro folder = %+v", res)
	}
	if strings.Contains(strings.Join(res.Found.Warnings, " "), "entroRepo") {
		t.Fatalf("warned about the Entro repository although Settings name one: %v", res.Found.Warnings)
	}
	if _, err := Repo(context.Background(), repo, "", "dotnet/Lib", "", settings); err == nil || !strings.Contains(err.Error(), "holds no game project") {
		t.Fatalf("library folder = %v", err)
	}
}

func TestFindsANestedUnityProject(t *testing.T) {
	engine.Register(unity.New())
	repo := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(repo, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(content), 0o644)
	}
	write("README.md", "game")
	write("game/ProjectSettings/ProjectVersion.txt", "m_EditorVersion: 1234.5.6f1\n")
	write("game/Packages/manifest.json", `{"dependencies":{}}`)
	write("game/Assets/a.txt", "x")
	write("tools/sample/ProjectSettings/ProjectVersion.txt", "m_EditorVersion: 1234.5.6f1\n")
	for _, a := range [][]string{{"init", "-b", "develop"}, {"add", "."}, {"commit", "-m", "init"}} {
		c := exec.Command("git", a...)
		c.Dir = repo
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	res, err := Repo(context.Background(), repo, "", "", "", map[string]string{unity.SettingEditorRoots: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Branch != "develop" || res.Folder != "game" || res.Engine != "unity" || res.Found.Version != "1234.5.6f1" {
		t.Fatalf("result = %+v", res)
	}
	if len(res.Others) != 1 || res.Others[0] != "tools/sample" {
		t.Fatalf("others = %v", res.Others)
	}
	joined := strings.Join(res.Found.Warnings, " | ")
	if res.Found.Installed || !strings.Contains(joined, "not installed") || !strings.Contains(joined, "com.blondiebuilder") {
		t.Fatalf("warnings = %v", res.Found.Warnings)
	}
	if _, err := Repo(context.Background(), repo, "nope", "", "", nil); err == nil || !strings.Contains(err.Error(), "no branch") {
		t.Fatalf("missing branch = %v", err)
	}
	if _, err := Repo(context.Background(), filepath.Join(repo, "missing"), "", "", "", nil); err == nil {
		t.Fatal("missing repo accepted")
	}
}

func TestFirstErrorSkipsWarnings(t *testing.T) {
	msg := "warning: --depth is ignored in local clones; use file:// instead.\r\nhint: something\r\nfatal: repository 'x' does not exist\r\n"
	if got := firstError(msg); got != "fatal: repository 'x' does not exist" {
		t.Fatalf("firstError = %q", got)
	}
	if got := firstError("warning: only this"); got != "warning: only this" {
		t.Fatalf("all-warning firstError = %q", got)
	}
}
