package unity

import (
	"context"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
)

func TestParseCustomBuilds(t *testing.T) {
	src := `
using BlondieBuilder.Editor;
#if HACKER_GAMEPIX
public static class Pix {
    [BlondieCustomBuild("gamepix", Label = "GamePix (.gpx)", Platform = "webgl", Defines = "HACKER_GAMEPIX")]
    public static bool Build(CustomBuildContext ctx) { return true; }

    [BlondieBuilder.Editor.BlondieCustomBuildAttribute( Platform="windows" ,Defines="A; B;;C", name: "second",
        Label = "Two, with a \"comma\" and )")]
    static void Second(CustomBuildContext ctx) { }

    [MenuItem("x"), BlondieCustomBuild("third")]
    static bool Third(CustomBuildContext ctx) => true;

    [BlondieCustomBuild("Fourth", Defines = "X", Label = "Four", Platform = "android")]
    static bool Fourth(CustomBuildContext ctx) => true;
}
#endif
`
	got := ParseCustomBuilds(src)
	want := []CustomBuild{
		{Name: "gamepix", Label: "GamePix (.gpx)", Platform: "webgl", Defines: []string{"HACKER_GAMEPIX"}},
		{Name: "second", Label: `Two, with a "comma" and )`, Platform: "windows", Defines: []string{"A", "B", "C"}},
		{Name: "third", Label: "third", Platform: "windows"},
		{Name: "Fourth", Label: "Four", Platform: "android", Defines: []string{"X"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

func TestParseCustomBuildsIgnoresWhatIsNotOne(t *testing.T) {
	for name, src := range map[string]string{
		"none":          `public class A { [MenuItem("x")] static void B() {} }`,
		"line comment":  "// [BlondieCustomBuild(\"x\")]\nclass A {}",
		"block comment": "/* [BlondieCustomBuild(\"x\")]\n */ class A {}",
		"in a string":   `var s = "[BlondieCustomBuild(\"x\")]";`,
		"constant name": `[BlondieCustomBuild(Names.X)] static void A() {}`,
		"bad name":      `[BlondieCustomBuild("has space")] static void A() {}`,
		"empty name":    `[BlondieCustomBuild("")] static void A() {}`,
		"other type":    `[NotBlondieCustomBuild("x")] static void A() {}`,
	} {
		if got := ParseCustomBuilds(src); len(got) != 0 {
			t.Errorf("%s: found %+v", name, got)
		}
	}
	// A real attribute after a comment that mentions "//" in a string still counts.
	src := "var u = \"http://x\"; // note\n[BlondieCustomBuild(\"real\")]\nstatic void A() {}"
	if got := ParseCustomBuilds(src); len(got) != 1 || got[0].Name != "real" {
		t.Errorf("after a url string: %+v", got)
	}
}

func TestScanCustomBuilds(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "Assets", "Editor", "Pix.cs"), `[BlondieCustomBuild("gamepix", Platform = "webgl", Defines = "PIX")] static bool B(CustomBuildContext c) => true;`)
	write(t, filepath.Join(dir, "Assets", "Other.cs"), `class X {}`)
	write(t, filepath.Join(dir, "Assets", "Hidden~", "Hid.cs"), `[BlondieCustomBuild("hidden")] static bool B(CustomBuildContext c) => true;`)
	write(t, filepath.Join(dir, "Packages", "manifest.json"), `{"dependencies":{"com.me.lib":"file:../../lib/com.me.lib","com.unity.x":"1.0.0"}}`)
	write(t, filepath.Join(dir, "..", "lib", "com.me.lib", "Editor", "Lib.cs"), `[BlondieCustomBuild("fromlib", Label = "From lib")] static bool B(CustomBuildContext c) => true;`)
	write(t, filepath.Join(dir, "Packages", "com.local", "Editor", "L.cs"), `[BlondieCustomBuild("embedded")] static bool B(CustomBuildContext c) => true;`)
	// The same name twice: the first found (Assets) wins.
	write(t, filepath.Join(dir, "Packages", "com.local", "Editor", "Dup.cs"), `[BlondieCustomBuild("GAMEPIX")] static bool B(CustomBuildContext c) => true;`)

	var names []string
	for _, c := range ScanCustomBuilds(dir) {
		names = append(names, c.Name)
	}
	if want := []string{"embedded", "fromlib", "gamepix"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	c, ok := FindCustomBuild(dir, "GamePix")
	if !ok || c.Platform != "webgl" || !reflect.DeepEqual(c.Defines, []string{"PIX"}) {
		t.Fatalf("find = %+v %v", c, ok)
	}
	if _, ok := FindCustomBuild(dir, "hidden"); ok {
		t.Fatal("found a build in a folder Unity ignores")
	}

	targets := New().CustomTargets(dir)
	if len(targets) != 3 || targets[1].ID != "custom-fromlib" || targets[1].Label != "From lib" || targets[1].Playable {
		t.Fatalf("targets = %+v", targets)
	}
	if got := engine.TargetsFor(New(), dir); len(got) != len(New().Capabilities().Targets)+3 {
		t.Fatalf("TargetsFor = %d targets", len(got))
	}
	if got := engine.TargetsFor(New(), ""); len(got) != len(New().Capabilities().Targets) {
		t.Fatalf("TargetsFor with no folder = %d targets", len(got))
	}
	if !engine.IsCustomTarget("custom-gamepix") || engine.IsCustomTarget("windows") || engine.IsCustomTarget("custom-") {
		t.Fatal("IsCustomTarget is wrong")
	}
}

func TestCustomBuildArgs(t *testing.T) {
	job := engine.Job{ID: "3-12", ProjectDir: `D:\ws\game`}

	defines := DefinesArgs(job, "webgl", []string{"A", "B"}, "r1.json", "l1.log")
	wantDefines := []string{"-batchmode", "-quit", "-nographics", "-projectPath", `D:\ws\game`,
		"-executeMethod", "BlondieBuilder.Editor.BuildCli.SetDefines", "-bbTarget", "webgl", "-bbDefines", "A;B",
		"-bbResult", "r1.json", "-bbJobId", "3-12", "-logFile", "l1.log"}
	if !reflect.DeepEqual(defines, wantDefines) {
		t.Errorf("launch 1 = %v", defines)
	}

	req := engine.BuildRequest{Target: "webgl", Kind: engine.KindRelease, OutDir: "out", Profile: "ignored", ExtraArgs: []string{"-x"}}
	build := BuildArgs(job, req, "WebGL", "gamepix", "r2.json", "l2.log")
	wantBuild := []string{"-batchmode", "-quit", "-nographics", "-projectPath", `D:\ws\game`, "-buildTarget", "WebGL",
		"-executeMethod", "BlondieBuilder.Editor.BuildCli.Run", "-bbTarget", "webgl", "-bbKind", "release", "-bbOut", "out",
		"-bbResult", "r2.json", "-bbJobId", "3-12", "-logFile", "l2.log", "-bbCustom", "gamepix", "-x"}
	if !reflect.DeepEqual(build, wantBuild) {
		t.Errorf("launch 2 = %v", build)
	}

	// A standard build has no -bbCustom and keeps its profile.
	std := strings.Join(BuildArgs(job, req, "WebGL", "", "r.json", "l.log"), " ")
	if strings.Contains(std, "-bbCustom") || !strings.Contains(std, "-bbProfile ignored") {
		t.Errorf("standard build = %s", std)
	}
}

// fakeRunner records the launches and writes the result file each one would.
type fakeRunner struct {
	t     *testing.T
	calls [][]string
}

func (f *fakeRunner) Run(_ context.Context, cmd engine.Command) (int, error) {
	f.calls = append(f.calls, cmd.Args)
	for i, a := range cmd.Args {
		if a == "-bbResult" {
			write(f.t, cmd.Args[i+1], `{"schema":1,"success":true,"outputPath":"out","version":"1.2.3"}`)
		}
	}
	return 0, nil
}

func TestBuildCustomRunsTwoLaunches(t *testing.T) {
	proj, work, out := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "out")
	editor := filepath.Join(work, "Unity.exe")
	write(t, editor, "")
	write(t, filepath.Join(work, "Data", "PlaybackEngines", moduleFolder["webgl"], "x"), "")
	write(t, filepath.Join(proj, "Assets", "Pix.cs"), `[BlondieCustomBuild("gamepix", Platform = "webgl", Defines = "PIX")] static bool B(CustomBuildContext c) => true;`)
	write(t, filepath.Join(proj, "Assets", "Plain.cs"), `[BlondieCustomBuild("plain")] static bool B(CustomBuildContext c) => true;`)
	r := &fakeRunner{t: t}
	job := engine.Job{ID: "1-1", ProjectDir: proj, WorkDir: work, Run: r, Log: io.Discard, Settings: map[string]string{SettingEditorPath: editor}}

	res, err := New().Build(context.Background(), job, engine.BuildRequest{Target: "custom-gamepix", Kind: engine.KindRelease, OutDir: out})
	if err != nil || !res.Success || res.AppVersion != "1.2.3" {
		t.Fatalf("build = %+v, %v", res, err)
	}
	if len(r.calls) != 2 || !slices.Contains(r.calls[0], SetDefinesMethod) ||
		!slices.Contains(r.calls[1], "-bbCustom") || !slices.Contains(r.calls[1], "WebGL") {
		t.Fatalf("launches = %v", r.calls)
	}

	// No defines: one launch. A compile check: a standard compile of the platform, no custom method.
	r.calls = nil
	if _, err := New().Build(context.Background(), job, engine.BuildRequest{Target: "custom-plain", Kind: engine.KindRelease, OutDir: out}); err != nil || len(r.calls) != 1 {
		t.Fatalf("plain build: %d launches, %v", len(r.calls), err)
	}
	r.calls = nil
	if _, err := New().Build(context.Background(), job, engine.BuildRequest{Target: "custom-gamepix", Kind: engine.KindCompile, OutDir: out}); err != nil ||
		len(r.calls) != 1 || slices.Contains(r.calls[0], "-bbCustom") || !slices.Contains(r.calls[0], "webgl") {
		t.Fatalf("compile check: %v, %v", r.calls, err)
	}
	if _, err := New().Build(context.Background(), job, engine.BuildRequest{Target: "custom-nope", Kind: engine.KindRelease, OutDir: out}); err == nil {
		t.Fatal("unknown custom build accepted")
	}
}
