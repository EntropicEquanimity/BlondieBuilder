// Package unity is the Unity engine adapter. Tests use Unity's own command line (-runTests) and need nothing in
// the game; builds call the com.blondiebuilder package's BuildCli through -executeMethod and read the result JSON
// it writes (see docs/engine-contract.md).
package unity

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/testresults"
)

// Setting keys this adapter reads from engine.Job.Settings.
const (
	SettingEditorRoots = "unity.editorRoots" // global: extra folders holding Editor versions
	SettingEditorPath  = "editorPath"        // per project: pin an exact Unity executable
)

// BuildMethod is the static method the package exposes for -executeMethod.
const BuildMethod = "BlondieBuilder.Editor.BuildCli.Run"

// Unity implements engine.Engine.
type Unity struct{}

// New returns the adapter.
func New() *Unity { return &Unity{} }

func (*Unity) ID() string   { return "unity" }
func (*Unity) Name() string { return "Unity" }

// unityTargets maps engine-neutral targets to -buildTarget names.
var unityTargets = map[engine.Target]string{
	"windows": "Win64",
	"webgl":   "WebGL",
	"linux":   "Linux64",
	"macos":   "OSXUniversal",
	"android": "Android",
	"ios":     "iOS",
}

func (*Unity) Capabilities() engine.Capabilities {
	return engine.Capabilities{
		Targets: []engine.TargetInfo{
			{ID: "windows", Label: "Windows"},
			{ID: "webgl", Label: "WebGL", Playable: true},
			{ID: "linux", Label: "Linux"},
			{ID: "macos", Label: "macOS"},
			{ID: "android", Label: "Android"},
			{ID: "ios", Label: "iOS (Xcode project)"},
		},
		Suites: []engine.SuiteInfo{
			{ID: "editmode", Label: "EditMode", Description: "Editor-only test assemblies"},
			{ID: "playmode", Label: "PlayMode", Description: "Test assemblies that run in Play Mode", NeedsGraphicsOption: true},
		},
		Kinds:          []engine.BuildKind{engine.KindCompile, engine.KindDevelopment, engine.KindDebug, engine.KindProfiling, engine.KindRelease},
		TestFilterHelp: "Test assembly names, as globs separated by ';'. Start one with ! to leave it out. Empty runs every test assembly in Assets and Packages. Example: Game.*.Tests; !Game.Slow.Tests",
	}
}

func (*Unity) Detect(dir string) (engine.Info, bool) {
	v, err := ReadVersion(dir)
	if err != nil {
		return engine.Info{}, false
	}
	if _, err := os.Stat(filepath.Join(dir, "Assets")); err != nil {
		return engine.Info{}, false
	}
	return engine.Info{Version: v}, true
}

func (u *Unity) editor(job engine.Job) (string, error) {
	if p := strings.TrimSpace(job.Settings[SettingEditorPath]); p != "" {
		if _, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("pinned Unity editor %s not found", p)
		}
		return p, nil
	}
	v, err := ReadVersion(job.ProjectDir)
	if err != nil {
		return "", fmt.Errorf("not a Unity project (%v)", err)
	}
	return FindEditor(v, job.Settings[SettingEditorRoots])
}

func (u *Unity) Test(ctx context.Context, job engine.Job, req engine.TestRequest) (engine.TestOutcome, error) {
	var platform string
	var editMode bool
	switch req.Suite {
	case "editmode":
		platform, editMode = "EditMode", true
	case "playmode":
		platform = "PlayMode"
	default:
		return engine.TestOutcome{}, fmt.Errorf("unknown Unity test suite %q", req.Suite)
	}
	all, err := DiscoverTestAssemblies(job.ProjectDir)
	if err != nil {
		return engine.TestOutcome{}, err
	}
	names := SelectAssemblies(all, editMode, req.Filter)
	if len(names) == 0 {
		reason := fmt.Sprintf("no %s test assemblies found", platform)
		if req.Filter != "" {
			reason += " matching " + req.Filter
		}
		return engine.TestOutcome{Skipped: true, SkippedReason: reason}, nil
	}
	job.Logf("%s test assemblies: %s", platform, strings.Join(names, ", "))
	editor, err := u.editor(job)
	if err != nil {
		return engine.TestOutcome{}, err
	}
	results := filepath.Join(job.WorkDir, "unity-"+req.Suite+"-results.xml")
	logFile := filepath.Join(job.WorkDir, "unity-"+req.Suite+".log")
	_ = os.Remove(results)
	args := []string{"-batchmode"}
	if req.NoGraphics {
		args = append(args, "-nographics")
	}
	args = append(args,
		"-projectPath", job.ProjectDir,
		"-runTests",
		"-testPlatform", platform,
		"-testResults", results,
		"-assemblyNames", strings.Join(names, ";"),
		"-logFile", logFile,
	)
	if len(req.Tests) > 0 {
		args = append(args, "-testFilter", TestFilter(req.Tests))
	}
	stopStrayCompilerServers(job, editor)
	code, err := job.Run.Run(ctx, engine.Command{Path: editor, Args: args, Dir: job.ProjectDir, Env: job.Env, TailFile: logFile})
	if err != nil {
		return engine.TestOutcome{}, err
	}
	if _, statErr := os.Stat(results); statErr != nil {
		return engine.TestOutcome{}, fmt.Errorf("Unity exited with code %d without writing test results%s", code, hint(logFile))
	}
	run, err := testresults.ParseNUnitFile(results)
	if err != nil {
		return engine.TestOutcome{}, err
	}
	return engine.TestOutcome{Results: run, ResultsPath: results}, nil
}

// TestFilter turns full test names into a -testFilter value. Unity reads each entry as a regular expression, so
// names with brackets or dots (parameterised tests such as "Fixture.Test(Direct)") are escaped and anchored to
// match exactly that test.
func TestFilter(names []string) string {
	parts := make([]string, len(names))
	for i, n := range names {
		parts[i] = "^" + regexp.QuoteMeta(n) + "$"
	}
	return strings.Join(parts, ";")
}

// buildResult is the JSON BuildCli writes (schema 1).
type buildResult struct {
	Schema      int      `json:"schema"`
	JobID       string   `json:"jobId"`
	Target      string   `json:"target"`
	Kind        string   `json:"kind"`
	Success     bool     `json:"success"`
	DurationSec float64  `json:"durationSec"`
	SizeBytes   int64    `json:"sizeBytes"`
	Warnings    int      `json:"warnings"`
	Errors      []string `json:"errors"`
	OutputPath  string   `json:"outputPath"`
	Version     string   `json:"version"` // added in com.blondiebuilder 0.2.0; empty from older packages
}

func (u *Unity) Build(ctx context.Context, job engine.Job, req engine.BuildRequest) (engine.BuildOutcome, error) {
	if engine.IsCustomTarget(req.Target) {
		return u.buildCustom(ctx, job, req)
	}
	ut, ok := unityTargets[req.Target]
	if !ok {
		return engine.BuildOutcome{}, fmt.Errorf("Unity cannot build target %q", req.Target)
	}
	if _, ok := engine.LookupKind(req.Kind); !ok {
		return engine.BuildOutcome{}, fmt.Errorf("unknown build kind %q", req.Kind)
	}
	editor, err := u.editor(job)
	if err != nil {
		return engine.BuildOutcome{}, err
	}
	if err := CheckModule(editor, string(req.Target)); err != nil {
		return engine.BuildOutcome{}, err
	}
	resultPath := filepath.Join(job.WorkDir, "build-"+string(req.Target)+".json")
	logFile := filepath.Join(job.WorkDir, "unity-build-"+string(req.Target)+".log")
	if err := os.MkdirAll(req.OutDir, 0o755); err != nil {
		return engine.BuildOutcome{}, err
	}
	stopStrayCompilerServers(job, editor)
	start := time.Now()
	res, code, err := u.launch(ctx, job, editor, BuildArgs(job, req, ut, "", resultPath, logFile), resultPath, logFile)
	if err != nil {
		return engine.BuildOutcome{Duration: time.Since(start)}, err
	}
	return outcome(res, code, req, time.Since(start)), nil
}

// BuildArgs is the Unity command line of one build launch. custom is the name of a [BlondieCustomBuild] to run
// instead of the standard build; target is then the platform it builds for.
func BuildArgs(job engine.Job, req engine.BuildRequest, unityTarget, custom, resultPath, logFile string) []string {
	args := []string{
		"-batchmode", "-quit", "-nographics",
		"-projectPath", job.ProjectDir,
		"-buildTarget", unityTarget, // switch platform at startup, so assets import once for the target
		"-executeMethod", BuildMethod,
		"-bbTarget", string(req.Target),
		"-bbKind", string(req.Kind),
		"-bbOut", req.OutDir,
		"-bbResult", resultPath,
		"-bbJobId", job.ID,
		"-logFile", logFile,
	}
	if custom != "" {
		args = append(args, "-bbCustom", custom)
	}
	if req.Profile != "" && custom == "" {
		args = append(args, "-bbProfile", req.Profile)
	}
	return append(args, req.ExtraArgs...)
}

// launch runs Unity once with args and reads the result JSON it wrote to resultPath. It returns an error when Unity
// could not run or wrote no result, and the result and exit code otherwise (the result says whether it worked).
func (u *Unity) launch(ctx context.Context, job engine.Job, editor string, args []string, resultPath, logFile string) (buildResult, int, error) {
	_ = os.Remove(resultPath)
	code, err := job.Run.Run(ctx, engine.Command{Path: editor, Args: args, Dir: job.ProjectDir, Env: job.Env, TailFile: logFile})
	if err != nil {
		return buildResult{}, code, err
	}
	b, readErr := os.ReadFile(resultPath)
	if readErr != nil {
		return buildResult{}, code, fmt.Errorf("Unity exited with code %d without writing a build result%s", code, hint(logFile))
	}
	var res buildResult
	if err := json.Unmarshal(b, &res); err != nil {
		return buildResult{}, code, fmt.Errorf("bad build result JSON: %w", err)
	}
	return res, code, nil
}

// outcome turns a build result into the engine's outcome.
func outcome(res buildResult, code int, req engine.BuildRequest, took time.Duration) engine.BuildOutcome {
	out := engine.BuildOutcome{
		Success:    res.Success && code == 0,
		OutputPath: res.OutputPath,
		SizeBytes:  res.SizeBytes,
		Warnings:   res.Warnings,
		Errors:     res.Errors,
		Duration:   took,
		AppVersion: strings.TrimSpace(res.Version),
	}
	if req.Kind != engine.KindCompile && out.Success {
		if size := dirSize(req.OutDir); size > 0 {
			out.SizeBytes = size
		}
	}
	if !out.Success && len(out.Errors) == 0 {
		out.Errors = []string{fmt.Sprintf("Unity exited with code %d", code)}
	}
	return out
}

// hint looks through a Unity log for the usual reasons a batch run fails before doing its work.
func hint(logFile string) string {
	f, err := os.Open(logFile)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.Contains(line, "executeMethod class") && strings.Contains(line, "could not be found"),
			strings.Contains(line, "executeMethod method") && strings.Contains(line, "could not be found"):
			return ". The com.blondiebuilder package is not installed in this project: add it in Package Manager from the Git URL (see the BlondieBuilder README)"
		case strings.Contains(line, "another Unity instance is running"),
			strings.Contains(line, "Multiple Unity instances cannot open the same project"):
			return ". Another Unity instance has this project open"
		case strings.Contains(line, "No valid Unity Editor license"), strings.Contains(line, "License is not active"):
			return ". Unity has no active licence for this Windows account: sign in to Unity Hub once"
		case strings.Contains(line, "error CS2011"):
			return ". Unity's shared C# compiler server could not read the project; it was left by another Unity run. BlondieBuilder stops such servers before each run, so run again; if it repeats, end the dotnet process running VBCSCompiler.dll from the Unity install"
		case strings.Contains(line, "Scripts have compiler errors"), strings.Contains(line, "compilation errors"):
			return ". The project has script compile errors (see the log)"
		}
	}
	return " (see the log)"
}

func dirSize(dir string) int64 {
	var total int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

var _ engine.Engine = (*Unity)(nil)

// Marker identifies a Unity project folder.
func (*Unity) Marker() string { return "ProjectSettings/ProjectVersion.txt" }

// Inspect reads a project's Editor version and checks what tests and builds will need.
func (*Unity) Inspect(read func(rel string) (string, bool), settings map[string]string) engine.Inspection {
	var in engine.Inspection
	if text, ok := read("ProjectSettings/ProjectVersion.txt"); ok {
		for _, line := range strings.Split(text, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "m_EditorVersion:"); ok {
				in.Version = strings.TrimSpace(v)
			}
		}
	}
	if in.Version != "" {
		if _, err := FindEditor(in.Version, settings[SettingEditorRoots]); err == nil {
			in.Installed = true
		} else {
			in.Warnings = append(in.Warnings, "Unity "+in.Version+" is not installed on this PC: install it with Unity Hub (with the build modules for your targets) before running tests or builds")
		}
	}
	if manifest, ok := read("Packages/manifest.json"); ok && !strings.Contains(manifest, `"com.blondiebuilder"`) {
		in.Warnings = append(in.Warnings, "builds need the com.blondiebuilder package (tests do not): in Unity, Package Manager > Install package from git URL > https://github.com/EntropicEquanimity/BlondieBuilder.git?path=/unity/com.blondiebuilder")
	}
	return in
}

var _ engine.Inspector = (*Unity)(nil)
