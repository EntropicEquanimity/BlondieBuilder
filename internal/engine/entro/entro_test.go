package entro

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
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

const gameProject = `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><Version>0.3.1</Version></PropertyGroup>` +
	`<Import Project="..\..\src\Entro.Runtime\build\Entro.Game.targets" /></Project>`

// fakeEntro makes an Entro checkout with a game in samples/Game, and returns the checkout and the game folder.
func fakeEntro(t *testing.T) (root, game string) {
	root = t.TempDir()
	write(t, filepath.Join(root, "natives.json"), `{"libraries":[]}`)
	write(t, filepath.Join(root, "src", "Entro.Cli", "Entro.Cli.csproj"), "<Project />")
	write(t, filepath.Join(root, "Entro.slnx"), "<Solution />")
	game = filepath.Join(root, "samples", "Game")
	write(t, filepath.Join(game, "Game.csproj"), gameProject)
	os.MkdirAll(filepath.Join(root, ".git"), 0o755)
	return root, game
}

// fakeSDK makes a folder that looks like a .NET install with the SDK Entro needs.
func fakeSDK(t *testing.T) string {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "dotnet.exe"), "")
	os.MkdirAll(filepath.Join(dir, "sdk", SDKMajor+".0.100"), 0o755)
	return dir
}

func TestDetectsGameProjectsOnly(t *testing.T) {
	_, game := fakeEntro(t)
	e := New()
	info, ok := e.Detect(game)
	if !ok || info.Version != "game 0.3.1" {
		t.Fatalf("game = %+v %v", info, ok)
	}
	lib := t.TempDir()
	write(t, filepath.Join(lib, "Lib.csproj"), `<Project Sdk="Microsoft.NET.Sdk" />`)
	if _, ok := e.Detect(lib); ok {
		t.Fatal("a plain library counted as a game")
	}
	files := []string{"README.md", "samples/Game/Game.csproj", "src/Lib/Lib.csproj", "Root.csproj"}
	contents := map[string]string{"samples/Game/Game.csproj": gameProject, "src/Lib/Lib.csproj": "<Project />", "Root.csproj": gameProject}
	got := e.FindProjects(files, func(p string) (string, bool) { c, ok := contents[p]; return c, ok })
	if strings.Join(got, ",") != "samples/Game," {
		t.Fatalf("found %q", got)
	}
}

func TestFindsTheEntroCheckoutAndRepository(t *testing.T) {
	root, game := fakeEntro(t)
	if got, ok := EnclosingEntro(game); !ok || got != root {
		t.Fatalf("enclosing = %q %v", got, ok)
	}
	if _, ok := EnclosingEntro(t.TempDir()); ok {
		t.Fatal("found Entro in an empty folder")
	}

	// A BlondieUtils-like layout: GameDev/Entro beside GameDev/Blondie, the game deep inside Blondie.
	devRoot := t.TempDir()
	entroDir := filepath.Join(devRoot, "Entro")
	write(t, filepath.Join(entroDir, "natives.json"), "{}")
	write(t, filepath.Join(entroDir, "src", "Entro.Cli", "Entro.Cli.csproj"), "<Project />")
	slice := filepath.Join(devRoot, "Blondie", "Entro", "Samples", "Slice")
	os.MkdirAll(slice, 0o755)

	if got := Repo(map[string]string{}, "", slice); got != entroDir {
		t.Fatalf("sibling = %q", got)
	}
	if got := Repo(map[string]string{}, `D:\env`, slice); got != `D:\env` {
		t.Fatalf("ENTRO_ROOT should win over the sibling: %q", got)
	}
	if got := Repo(map[string]string{SettingGlobalRepo: "g", SettingRepo: "p"}, `D:\env`, slice); got != "p" {
		t.Fatalf("the project's setting should win: %q", got)
	}
	if got := Repo(map[string]string{SettingGlobalRepo: "g"}, `D:\env`, slice); got != "g" {
		t.Fatalf("the global setting should win over ENTRO_ROOT: %q", got)
	}
	if got := Repo(map[string]string{}, "", ""); got != "" {
		t.Fatalf("remote repository with nothing set = %q", got)
	}
}

func TestFindsAnSDKEntroCanUse(t *testing.T) {
	sdk := fakeSDK(t)
	if got, err := FindSDK(sdk); err != nil || got != sdk {
		t.Fatalf("pinned folder = %q %v", got, err)
	}
	if got, err := FindSDK(filepath.Join(sdk, "dotnet.exe")); err != nil || got != sdk {
		t.Fatalf("pinned exe = %q %v", got, err)
	}
	old := t.TempDir()
	write(t, filepath.Join(old, "dotnet.exe"), "")
	os.MkdirAll(filepath.Join(old, "sdk", "9.0.300"), 0o755)
	if _, err := FindSDK(old); err == nil || !strings.Contains(err.Error(), ".NET 10 SDK") {
		t.Fatalf("a .NET 9 install was accepted: %v", err)
	}
	t.Setenv("DOTNET_ROOT", sdk)
	if got, err := FindSDK(""); err != nil || got != sdk {
		t.Fatalf("DOTNET_ROOT = %q %v", got, err)
	}
}

func TestTestTargets(t *testing.T) {
	root, game := fakeEntro(t)
	got, err := TestTargets(game, root, "")
	if err != nil || len(got) != 1 || got[0] != filepath.Join(root, "Entro.slnx") {
		t.Fatalf("nearest solution = %v %v", got, err)
	}
	write(t, filepath.Join(root, "tests", "T", "T.csproj"), "<Project />")
	got, err = TestTargets(game, root, "tests/T/T.csproj; Entro.slnx")
	if err != nil || len(got) != 2 || got[0] != filepath.Join(root, "tests", "T", "T.csproj") {
		t.Fatalf("filter = %v %v", got, err)
	}
	if _, err := TestTargets(game, root, "nope.slnx"); err == nil {
		t.Fatal("a missing filter path was accepted")
	}
	lone := t.TempDir()
	if got, _ := TestTargets(lone, lone, ""); len(got) != 1 || got[0] != lone {
		t.Fatalf("no solution = %v", got)
	}
}

// BlondieUtils' solution names Entro's projects beside the repository: in a build server's checkout they aren't
// there, so its test projects run on their own.
func TestASolutionWithMissingProjectsRunsItsTests(t *testing.T) {
	repo := t.TempDir()
	write(t, filepath.Join(repo, "Entro", "Blondie.slnx"), `<Solution>
  <Project Path="../../Entro/src/Entro.Runtime/Entro.Runtime.csproj" />
  <Project Path="Lib/Lib.csproj" />
  <Project Path="Tests/Tests.csproj" />
</Solution>`)
	write(t, filepath.Join(repo, "Entro", "Lib", "Lib.csproj"), `<Project Sdk="Microsoft.NET.Sdk" />`)
	write(t, filepath.Join(repo, "Entro", "Tests", "Tests.csproj"), `<Project><ItemGroup><PackageReference Include="xunit.v3" Version="4.0.3" /></ItemGroup></Project>`)
	game := filepath.Join(repo, "Entro", "Samples", "Game")
	write(t, filepath.Join(game, "Game.csproj"), gameProject)

	got, err := TestTargets(game, repo, "")
	if err != nil || len(got) != 1 || got[0] != filepath.Join(repo, "Entro", "Tests", "Tests.csproj") {
		t.Fatalf("targets = %v %v", got, err)
	}

	sln := filepath.Join(t.TempDir(), "Old.sln")
	write(t, sln, `Project("{FAE04EC0}") = "Gone", "..\Gone\Gone.csproj", "{1}"`+"\nEndProject\n")
	if _, err := SolutionTargets(sln); err == nil || !strings.Contains(err.Error(), "Gone.csproj") {
		t.Fatalf("nothing runnable = %v", err)
	}
	write(t, filepath.Join(filepath.Dir(sln), "Whole.slnx"), `<Solution><Project Path="Lib.csproj" /></Solution>`)
	write(t, filepath.Join(filepath.Dir(sln), "Lib.csproj"), "<Project />")
	if got, err := SolutionTargets(filepath.Join(filepath.Dir(sln), "Whole.slnx")); err != nil || len(got) != 1 || !strings.HasSuffix(got[0], "Whole.slnx") {
		t.Fatalf("complete solution = %v %v", got, err)
	}
}

// runner plays dotnet and the entro command line: it records each command and writes what entro would.
type runner struct {
	t        *testing.T
	commands [][]string
	fail     bool
}

func (r *runner) Run(_ context.Context, cmd engine.Command) (int, error) {
	r.commands = append(r.commands, cmd.Args)
	args := strings.Join(cmd.Args, " ")
	value := func(flag string) string {
		for i, a := range cmd.Args {
			if a == flag && i+1 < len(cmd.Args) {
				return cmd.Args[i+1]
			}
		}
		return ""
	}
	switch {
	case strings.Contains(args, " test "):
		write(r.t, filepath.Join(value("--results"), "run.trx"), trx)
		return 1, nil // a failing test fails entro test; the results still count
	case strings.Contains(args, " build ") && value("--result") != "":
		out := value("--output")
		res := map[string]any{"schema": 1, "success": !r.fail, "warnings": 2, "errors": []string{}, "version": "0.3.1"}
		if r.fail {
			res["errors"] = []string{"Program.cs(1,1): error CS1002: ; expected"}
		} else if value("--target") == "web" {
			write(r.t, filepath.Join(out, "wwwroot", "index.html"), "<html>")
			write(r.t, filepath.Join(out, "Game.Web.dll"), "not served")
			res["outputPath"] = filepath.Join(out, "wwwroot")
		} else {
			write(r.t, filepath.Join(out, "Game.exe"), "exe")
			res["outputPath"] = filepath.Join(out, "Game.exe")
		}
		b, _ := json.Marshal(res)
		write(r.t, value("--result"), string(b))
		if r.fail {
			return 1, nil
		}
	}
	return 0, nil
}

const trx = `<TestRun xmlns="http://microsoft.com/schemas/VisualStudio/TeamTest/2010"><Results>
<UnitTestResult testName="Game.Tests.Passes" outcome="Passed" duration="00:00:00.01" />
<UnitTestResult testName="Game.Tests.Fails" outcome="Failed" duration="00:00:00.02"><Output><ErrorInfo><Message>boom</Message></ErrorInfo></Output></UnitTestResult>
</Results></TestRun>`

func job(t *testing.T, game string, r *runner) engine.Job {
	return engine.Job{ID: "1-1", ProjectDir: game, WorkDir: t.TempDir(), CacheDir: t.TempDir(), Run: r, Log: io.Discard,
		Settings: map[string]string{SettingDotnet: fakeSDK(t)}}
}

func TestRunsTestsAndBuildsThroughTheCommandLine(t *testing.T) {
	root, game := fakeEntro(t)
	r := &runner{t: t}
	j := job(t, game, r)
	e := New()
	ctx := context.Background()

	out, err := e.Test(ctx, j, engine.TestRequest{Suite: "tests", Tests: []string{"Game.Tests.Fails"}})
	if err != nil {
		t.Fatal(err)
	}
	if pass, fail, _ := out.Results.Counts(); pass != 1 || fail != 1 {
		t.Fatalf("results = %d passed, %d failed", pass, fail)
	}
	// Setup ran once, on the project's own checkout: build the command line, fetch natives, then test the solution.
	if len(r.commands) != 3 || r.commands[0][0] != "build" || r.commands[1][1] != "natives" {
		t.Fatalf("commands = %v", r.commands)
	}
	if test := strings.Join(r.commands[2], " "); !strings.Contains(test, filepath.Join(root, "Entro.slnx")) || !strings.Contains(test, "--tests Game.Tests.Fails") {
		t.Fatalf("test command = %s", test)
	}

	outDir := filepath.Join(t.TempDir(), "webgl")
	b, err := e.Build(ctx, j, engine.BuildRequest{Target: "webgl", Kind: engine.KindRelease, OutDir: outDir})
	if err != nil || !b.Success {
		t.Fatalf("web build = %+v %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "index.html")); err != nil {
		t.Fatalf("index.html isn't at the build's root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "Game.Web.dll")); err == nil {
		t.Fatal("publish leftovers came along with wwwroot")
	}
	if b.AppVersion != "0.3.1" || b.Warnings != 2 || b.OutputPath != outDir || b.SizeBytes != int64(len("<html>")) {
		t.Fatalf("web outcome = %+v", b)
	}
	build := strings.Join(r.commands[len(r.commands)-1], " ")
	if !strings.Contains(build, "--target web") || !strings.Contains(build, "--configuration Release") {
		t.Fatalf("build command = %s", build)
	}

	winDir := filepath.Join(t.TempDir(), "windows")
	b, err = e.Build(ctx, j, engine.BuildRequest{Target: "windows", Kind: engine.KindDevelopment, OutDir: winDir})
	if err != nil || !b.Success || b.OutputPath != filepath.Join(winDir, "Game.exe") {
		t.Fatalf("windows build = %+v %v", b, err)
	}
	if build := strings.Join(r.commands[len(r.commands)-1], " "); !strings.Contains(build, "--configuration Debug") {
		t.Fatalf("development build = %s", build)
	}

	r.fail = true
	b, err = e.Build(ctx, j, engine.BuildRequest{Target: "windows", Kind: engine.KindRelease, OutDir: winDir})
	if err != nil || b.Success || len(b.Errors) != 1 || !strings.Contains(b.Errors[0], "CS1002") {
		t.Fatalf("failed build = %+v %v", b, err)
	}
}

func TestRefusesWhatItCannotBuild(t *testing.T) {
	_, game := fakeEntro(t)
	r := &runner{t: t}
	e := New()
	if _, err := e.Build(context.Background(), job(t, game, r), engine.BuildRequest{Target: "android", Kind: engine.KindRelease}); err == nil {
		t.Fatal("android accepted")
	}
	if _, err := e.Build(context.Background(), job(t, game, r), engine.BuildRequest{Target: "windows", Kind: engine.KindProfiling}); err == nil {
		t.Fatal("profiling accepted")
	}
	if _, err := e.Test(context.Background(), job(t, game, r), engine.TestRequest{Suite: "playmode"}); err == nil {
		t.Fatal("playmode accepted")
	}
	if len(r.commands) != 0 {
		t.Fatalf("ran %v before refusing", r.commands)
	}
	// Outside an Entro checkout, with no repository to clone, the job says what to set.
	lone := t.TempDir()
	write(t, filepath.Join(lone, "Game.csproj"), gameProject)
	t.Setenv("ENTRO_ROOT", "")
	_, err := e.Build(context.Background(), job(t, lone, r), engine.BuildRequest{Target: "windows", Kind: engine.KindRelease, OutDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "entroRepo") {
		t.Fatalf("missing repository = %v", err)
	}
}

// fakeBlondie makes a committed BlondieUtils-like repository (its Entro layers and dotnet projects).
func fakeBlondie(t *testing.T) string {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "Entro", "Directory.Build.props"), "<Project />")
	write(t, filepath.Join(dir, "dotnet", "Blondie.Core", "Blondie.Core.csproj"), "<Project />")
	for _, a := range [][]string{{"init", "-b", "main"}, {"add", "."}, {"commit", "-m", "init"}} {
		c := exec.Command("git", a...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	return dir
}

const readsBlondie = `<Project><PropertyGroup>
  <BlondieRoot Condition="'$(BlondieRoot)' == '' and '$(BLONDIE_ROOT)' != ''">$(BLONDIE_ROOT)</BlondieRoot>
</PropertyGroup></Project>`

func TestKnowsWhenAGameBuildsOnBlondieUtils(t *testing.T) {
	repo := t.TempDir()
	game := filepath.Join(repo, "src", "Game")
	write(t, filepath.Join(game, "Game.csproj"), gameProject)
	if NeedsBlondie(game, repo, map[string]string{}) {
		t.Fatal("a game that never mentions BlondieUtils needs it")
	}
	if !NeedsBlondie(game, repo, map[string]string{SettingBlondieRepo: "x"}) {
		t.Fatal("blondieRepo set, but BlondieUtils not provided")
	}
	write(t, filepath.Join(repo, "Directory.Build.props"), readsBlondie)
	if !NeedsBlondie(game, repo, map[string]string{}) {
		t.Fatal("the repository's props read BLONDIE_ROOT, but BlondieUtils not provided")
	}
	inside := filepath.Join(fakeBlondie(t), "Entro", "Samples", "Slice")
	write(t, filepath.Join(inside, "Directory.Build.props"), readsBlondie)
	if NeedsBlondie(inside, filepath.Dir(filepath.Dir(filepath.Dir(inside))), map[string]string{}) {
		t.Fatal("a game inside BlondieUtils got another copy of it")
	}

	// Amateur Town's layout: GameDev/AmateurTown beside GameDev/BlondieUtils.
	dev := t.TempDir()
	blondie := filepath.Join(dev, "BlondieUtils")
	write(t, filepath.Join(blondie, "Entro", "Directory.Build.props"), "<Project />")
	os.MkdirAll(filepath.Join(blondie, "dotnet"), 0o755)
	town := filepath.Join(dev, "AmateurTown", "src", "Town")
	os.MkdirAll(town, 0o755)
	if got := BlondieRepo(map[string]string{}, "", town); got != blondie {
		t.Fatalf("sibling = %q", got)
	}
	if got := BlondieRepo(map[string]string{SettingGlobalBlondieRepo: "g"}, "", town); got != "g" {
		t.Fatalf("global = %q", got)
	}
}

// gitRunner runs git for real and plays everything else as runner does.
type gitRunner struct{ runner }

func (r *gitRunner) Run(ctx context.Context, cmd engine.Command) (int, error) {
	if cmd.Path != "git" {
		return r.runner.Run(ctx, cmd)
	}
	c := exec.CommandContext(ctx, "git", cmd.Args...)
	c.Dir, c.Env = cmd.Dir, append(os.Environ(), cmd.Env...)
	if out, err := c.CombinedOutput(); err != nil {
		r.t.Logf("git %v: %s", cmd.Args, out)
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), nil
		}
		return 0, err
	}
	return 0, nil
}

func TestAGameOnBlondieUtilsGetsItsOwnCopy(t *testing.T) {
	root, game := fakeEntro(t)
	write(t, filepath.Join(root, "Directory.Build.props"), readsBlondie)
	blondie := fakeBlondie(t)
	r := &gitRunner{runner{t: t}}
	j := job(t, game, &r.runner)
	j.Settings[SettingBlondieRepo] = blondie
	var env []string
	j.Run = runFunc(func(ctx context.Context, cmd engine.Command) (int, error) {
		if strings.Contains(strings.Join(cmd.Args, " "), " test ") {
			env = cmd.Env
		}
		return r.Run(ctx, cmd)
	})

	if _, err := New().Test(context.Background(), j, engine.TestRequest{Suite: "tests"}); err != nil {
		t.Fatal(err)
	}
	copyDir := filepath.Join(j.CacheDir, "blondie")
	if !IsBlondieCheckout(copyDir) {
		t.Fatalf("no BlondieUtils checkout at %s", copyDir)
	}
	if !contains(env, "BLONDIE_ROOT="+copyDir+string(filepath.Separator)) || !contains(env, "ENTRO_ROOT="+root+string(filepath.Separator)) {
		t.Fatalf("test environment = %v", env)
	}
}

type runFunc func(ctx context.Context, cmd engine.Command) (int, error)

func (f runFunc) Run(ctx context.Context, cmd engine.Command) (int, error) { return f(ctx, cmd) }

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
