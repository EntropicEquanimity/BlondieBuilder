// Package engine defines what BlondieBuilder needs from a game engine. The core (pipeline, queue, dashboard)
// only talks to engines through this interface, so supporting a new engine means adding one adapter package
// (see engine/unity) and registering it; nothing else changes.
package engine

import (
	"context"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/testresults"
)

// BuildKind is what kind of build to make. Engines map each kind onto their own options.
type BuildKind string

const (
	// KindCompile compiles the player scripts for a target without producing a player. Fastest check that the
	// project still builds.
	KindCompile BuildKind = "compile"
	// KindDevelopment is a development player: debug symbols, development console, profiler connection.
	KindDevelopment BuildKind = "development"
	// KindDebug is a development player that also allows attaching a script debugger.
	KindDebug BuildKind = "debug"
	// KindProfiling is a development player with deep profiling support, for performance work.
	KindProfiling BuildKind = "profiling"
	// KindRelease is the optimised player you ship.
	KindRelease BuildKind = "release"
)

// KindInfo describes a build kind for the dashboard.
type KindInfo struct {
	Kind        BuildKind
	Label       string
	Description string
	// MakesPlayer is false for kinds that only check the project (no files to play, download or publish).
	MakesPlayer bool
}

// Kinds lists every build kind, in the order the dashboard shows them.
var Kinds = []KindInfo{
	{KindCompile, "Compile check", "Compiles player scripts for each target; no player is made.", false},
	{KindDevelopment, "Development", "Development player with debug symbols and the development console.", true},
	{KindDebug, "Debug", "Development player that a script debugger can attach to.", true},
	{KindProfiling, "Profiling", "Development player with deep profiling support.", true},
	{KindRelease, "Release", "Optimised player, ready to ship.", true},
}

// LookupKind returns the info for a kind, and false when the kind is unknown.
func LookupKind(k BuildKind) (KindInfo, bool) {
	for _, info := range Kinds {
		if info.Kind == k {
			return info, true
		}
	}
	return KindInfo{}, false
}

// Target is an engine-neutral build target id such as "windows" or "webgl".
type Target string

// TargetInfo describes a target an engine can build.
type TargetInfo struct {
	ID    Target
	Label string
	// Playable is true when the dashboard can host the build in the browser (WebGL and similar).
	Playable bool
}

// CustomTargetPrefix starts the id of every target a project declares itself, so it never clashes with a built-in
// target. A project's "gamepix" build is the target "custom-gamepix".
const CustomTargetPrefix = "custom-"

// SuiteInfo describes a test suite an engine can run (Unity: EditMode, PlayMode).
type SuiteInfo struct {
	ID          string
	Label       string
	Description string
	// NeedsGraphicsOption is true when the suite can run with or without a GPU and the user chooses.
	NeedsGraphicsOption bool
}

// Capabilities is what an engine offers; the dashboard builds its forms from it.
type Capabilities struct {
	Targets []TargetInfo
	Suites  []SuiteInfo
	Kinds   []BuildKind
	// TestFilterHelp explains the format of TestRequest.Filter for this engine.
	TestFilterHelp string
}

// Command is one process an engine wants to run. Engines never start processes themselves: they hand a Command
// to the Runner, which owns cancellation, killing the whole process tree, priority, secret masking and logging.
type Command struct {
	Path string
	Args []string
	Dir  string
	// Env is added to the inherited environment (KEY=VALUE).
	Env []string
	// TailFile, when set, is a file the process writes its log to (Unity's -logFile). The runner streams it into
	// the job log while the process runs.
	TailFile string
}

// Runner runs commands for an engine. It returns the process exit code; err is set when the process could not
// start, timed out or was cancelled.
type Runner interface {
	Run(ctx context.Context, cmd Command) (exitCode int, err error)
}

// Job is the context every engine call gets.
type Job struct {
	ID         string // unique job id, echoed into result files
	ProjectDir string // the engine project (for Unity, the folder holding Assets and ProjectSettings)
	WorkDir    string // a scratch folder for this job: result files, engine logs
	// CacheDir is the engine's own folder for this project, kept between jobs and removed with the project (Entro
	// keeps its engine checkout there). Engines create it when they need it.
	CacheDir string
	Run      Runner
	Log      io.Writer // the job log; already masked
	Settings map[string]string
	Env      []string // credentials and other variables to pass to engine processes (KEY=VALUE)
}

// Logf writes one line to the job log.
func (j Job) Logf(format string, args ...any) {
	fmt.Fprintf(j.Log, format+"\n", args...)
}

// TestRequest asks the engine to run one suite.
type TestRequest struct {
	Suite  string
	Filter string // engine-specific selection (Unity: assembly name globs); empty = every test assembly
	// Tests, when set, runs only these tests (full names), for "re-run failed tests".
	Tests      []string
	NoGraphics bool
}

// TestOutcome is a finished test run. Results is empty when the run crashed before writing results.
type TestOutcome struct {
	Results     testresults.Run
	ResultsPath string
	// Skipped is set when there was nothing to run (for example no test assemblies for the suite).
	Skipped       bool
	SkippedReason string
}

// BuildRequest asks the engine for one build.
type BuildRequest struct {
	Target    Target
	Kind      BuildKind
	OutDir    string
	Profile   string   // engine-specific build profile or preset name; optional
	ExtraArgs []string // extra engine command-line arguments
}

// BuildOutcome is a finished build.
type BuildOutcome struct {
	Success    bool
	OutputPath string // file or folder the build produced; empty for compile checks
	SizeBytes  int64
	Warnings   int
	Errors     []string
	Duration   time.Duration
	// AppVersion is the game's own version, when the engine reports one (Unity: Player Settings → Version).
	AppVersion string
}

// Info is what Detect finds out about a project.
type Info struct {
	Version string // engine version the project uses
}

// Engine is one game engine adapter.
type Engine interface {
	ID() string
	Name() string
	Capabilities() Capabilities
	// Detect reports whether dir is a project for this engine.
	Detect(dir string) (Info, bool)
	Test(ctx context.Context, job Job, req TestRequest) (TestOutcome, error)
	Build(ctx context.Context, job Job, req BuildRequest) (BuildOutcome, error)
}

var (
	mu       sync.RWMutex
	registry = map[string]Engine{}
)

// Register adds an engine. Call it once at startup per adapter.
func Register(e Engine) {
	mu.Lock()
	defer mu.Unlock()
	registry[e.ID()] = e
}

// Get returns the engine with this id.
func Get(id string) (Engine, bool) {
	mu.RLock()
	defer mu.RUnlock()
	e, ok := registry[id]
	return e, ok
}

// All returns every registered engine, sorted by name.
func All() []Engine {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Engine, 0, len(registry))
	for _, e := range registry {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// DetectAny returns the first registered engine that recognises dir.
func DetectAny(dir string) (Engine, Info, bool) {
	for _, e := range All() {
		if info, ok := e.Detect(dir); ok {
			return e, info, true
		}
	}
	return nil, Info{}, false
}

// WorkspacePreparer is optional. Engines that implement it fix up each fresh checkout before tests and builds, for
// things that only work in the project's own folder. sourceDir is that folder when the repository is a local one,
// and "" when it is remote.
type WorkspacePreparer interface {
	PrepareWorkspace(job Job, sourceDir string) error
}

// Inspector is optional. Engines that implement it let BlondieBuilder find and check a project inside a repository
// before cloning it, so adding a project needs no guessing.
type Inspector interface {
	// Marker is a file path that identifies a project folder, relative to it (Unity: ProjectSettings/ProjectVersion.txt).
	Marker() string
	// Inspect reads files relative to the project folder and reports what it finds.
	Inspect(read func(rel string) (string, bool), settings map[string]string) Inspection
}

// ProjectFinder is optional for Inspectors whose projects one marker file can't identify (Entro: a .csproj that
// imports Entro.Game.targets). Inspection then asks it instead of matching Marker.
type ProjectFinder interface {
	// FindProjects returns the project folders ("" = the root) among a repository's files (slash-separated paths),
	// reading files by repository path when it needs their contents.
	FindProjects(files []string, read func(path string) (string, bool)) []string
}

// Inspection is what an engine learned about a project before it was cloned.
type Inspection struct {
	Version   string   `json:"version,omitempty"`
	Installed bool     `json:"editorInstalled"`
	Warnings  []string `json:"warnings,omitempty"`
}

// CustomTargeter is optional. Engines that implement it find the builds a project declares itself (Unity: methods
// marked [BlondieCustomBuild]) by reading the project's source, so they can be offered as targets next to the
// built-in ones. Each target's id starts with CustomTargetPrefix. Projects with none return nothing.
type CustomTargeter interface {
	// CustomTargets reads the project folder dir. It never fails: a folder it cannot read has no custom targets.
	CustomTargets(dir string) []TargetInfo
}

// IsCustomTarget reports whether t is a project's own build rather than one of the engine's built-in targets.
func IsCustomTarget(t Target) bool {
	return len(t) > len(CustomTargetPrefix) && string(t[:len(CustomTargetPrefix)]) == CustomTargetPrefix
}

// TargetsFor lists the targets a project can build: the engine's built-in ones, then the project's own when the
// engine finds any in dir. An empty dir (no source folder known) gives the built-in ones only.
func TargetsFor(e Engine, dir string) []TargetInfo {
	out := append([]TargetInfo(nil), e.Capabilities().Targets...)
	if ct, ok := e.(CustomTargeter); ok && dir != "" {
		out = append(out, ct.CustomTargets(dir)...)
	}
	return out
}
