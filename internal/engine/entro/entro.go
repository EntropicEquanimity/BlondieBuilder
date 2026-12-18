// Package entro is the adapter for Entro, the C# engine (github.com/EntropicEquanimity/Entro). Entro games are
// .NET projects that import Entro.Game.targets; the adapter drives them through Entro's own command line: `entro test`
// writes TRX results and `entro build --result` writes a build result JSON (see docs/engine-contract.md).
//
// Games build against an Entro checkout. A project inside the Entro repository uses that checkout; any other project
// gets its own clone of Entro, kept between jobs in the job's cache folder, so jobs never build in (or test the
// uncommitted state of) the Entro folder someone works in.
package entro

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/testresults"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/workspace"
)

// Setting keys this adapter reads from engine.Job.Settings.
const (
	SettingRepo       = "entroRepo"    // per project: the Entro repository to build against (URL or local folder)
	SettingRef        = "entroRef"     // per project: its branch, tag or commit (default main)
	SettingGlobalRepo = "entro.repo"   // global: the Entro repository when a project names none
	SettingDotnet     = "entro.dotnet" // global: the .NET SDK folder (holding dotnet.exe) when it can't be found

	SettingBlondieRepo       = "blondieRepo"  // per project: the BlondieUtils repository a game builds on
	SettingBlondieRef        = "blondieRef"   // per project: its branch, tag or commit (default main)
	SettingGlobalBlondieRepo = "blondie.repo" // global: the BlondieUtils repository when a project names none
)

// dependency is a repository games build against, found through an environment variable (as their
// Directory.Build.props read it) or a folder of that name beside them.
type dependency struct {
	name       string                // for messages
	folder     string                // its clone's folder in the job's cache folder
	sibling    string                // the folder name a game's repository has it beside
	env        string                // the variable games read
	repo, ref  string                // per-project settings
	globalRepo string                // the global setting
	is         func(dir string) bool // recognises a checkout
}

var (
	entroDep = dependency{name: "Entro", folder: "entro", sibling: "Entro", env: "ENTRO_ROOT",
		repo: SettingRepo, ref: SettingRef, globalRepo: SettingGlobalRepo, is: IsEntroCheckout}
	blondieDep = dependency{name: "BlondieUtils", folder: "blondie", sibling: "BlondieUtils", env: "BLONDIE_ROOT",
		repo: SettingBlondieRepo, ref: SettingBlondieRef, globalRepo: SettingGlobalBlondieRepo, is: IsBlondieCheckout}
)

// SDKMajor is the .NET SDK major version Entro needs.
const SDKMajor = "10"

// Entro implements engine.Engine.
type Entro struct {
	mu     sync.Mutex
	setups map[string]*setup // by job id: what ensure prepared, once per job
}

// New returns the adapter.
func New() *Entro { return &Entro{setups: map[string]*setup{}} }

func (*Entro) ID() string   { return "entro" }
func (*Entro) Name() string { return "Entro" }

// entroTargets maps engine-neutral targets to `entro build --target` names.
var entroTargets = map[engine.Target]string{
	"windows": "windows",
	"webgl":   "web",
}

func (*Entro) Capabilities() engine.Capabilities {
	return engine.Capabilities{
		Targets: []engine.TargetInfo{
			{ID: "windows", Label: "Windows"},
			{ID: "webgl", Label: "Web (WebGPU)", Playable: true},
		},
		Suites: []engine.SuiteInfo{
			{ID: "tests", Label: "Tests", Description: "The solution's test projects, run headless with entro test (GPU tests skip without a GPU)"},
		},
		Kinds:          []engine.BuildKind{engine.KindCompile, engine.KindDevelopment, engine.KindRelease},
		TestFilterHelp: "Solutions or test projects to run, relative to the repository root, separated by ';'. Empty runs the solution nearest the project folder (walking up to the repository root). Example: Entro/BlondieEntro.slnx",
	}
}

// gameTargets matches the import line every Entro game project has.
var gameTargets = regexp.MustCompile(`Entro\.Game\.targets`)

// GameProject returns the .csproj in dir that imports Entro.Game.targets, and false when there is none.
func GameProject(dir string) (string, bool) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.csproj"))
	sort.Strings(files)
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil && gameTargets.Match(b) {
			return f, true
		}
	}
	return "", false
}

func (*Entro) Detect(dir string) (engine.Info, bool) {
	project, ok := GameProject(dir)
	if !ok {
		return engine.Info{}, false
	}
	return engine.Info{Version: gameVersion(project)}, true
}

var versionElement = regexp.MustCompile(`<Version>([^<]*)</Version>`)

// gameVersion is the game's own <Version>, or "source" (Entro has no releases: games build against a checkout).
func gameVersion(project string) string {
	if b, err := os.ReadFile(project); err == nil {
		if m := versionElement.FindSubmatch(b); m != nil && strings.TrimSpace(string(m[1])) != "" {
			return "game " + strings.TrimSpace(string(m[1]))
		}
	}
	return "source"
}

// PrepareWorkspace remembers where a local repository's project lives, so ensure can find an Entro checkout next to
// it the way the project's own build does. The rest needs a context (cloning can be cancelled) and waits for ensure.
func (*Entro) PrepareWorkspace(job engine.Job, sourceDir string) error {
	if err := os.MkdirAll(job.WorkDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(job.WorkDir, "entro-source.txt"), []byte(sourceDir), 0o644)
}

// setup is what a job's commands need: the SDK, the Entro checkout and the environment that points at both.
type setup struct {
	dotnet string // dotnet.exe
	root   string // Entro checkout
	cli    string // entro.dll
	env    []string
	repo   string // the repository root holding the project
}

// ensure prepares a job once: finds the SDK, checks out Entro if the project isn't inside it, builds the command line
// and fetches Entro's native libraries.
func (e *Entro) ensure(ctx context.Context, job engine.Job) (*setup, error) {
	e.mu.Lock()
	if s, ok := e.setups[job.ID]; ok {
		e.mu.Unlock()
		return s, nil
	}
	e.mu.Unlock()

	sdk, err := FindSDK(job.Settings[SettingDotnet])
	if err != nil {
		return nil, err
	}
	s := &setup{dotnet: filepath.Join(sdk, "dotnet.exe"), repo: repoRoot(job.ProjectDir)}
	source, _ := os.ReadFile(filepath.Join(job.WorkDir, "entro-source.txt"))
	if s.root, err = provide(ctx, job, entroDep, strings.TrimSpace(string(source))); err != nil {
		return nil, err
	}
	s.env = append(append([]string{}, job.Env...),
		"DOTNET_ROOT="+sdk,
		"PATH="+sdk+string(os.PathListSeparator)+os.Getenv("PATH"),
		"DOTNET_CLI_TELEMETRY_OPTOUT=1",
		"DOTNET_NOLOGO=1",
		"DOTNET_SKIP_FIRST_TIME_EXPERIENCE=1",
		"ENTRO_ROOT="+s.root+string(filepath.Separator),
	)
	// Games that build on BlondieUtils (its Entro layers) find it through BLONDIE_ROOT, as they find Entro.
	if NeedsBlondie(job.ProjectDir, s.repo, job.Settings) {
		root, err := provide(ctx, job, blondieDep, strings.TrimSpace(string(source)))
		if err != nil {
			return nil, err
		}
		s.env = append(s.env, "BLONDIE_ROOT="+root+string(filepath.Separator))
	}
	// The game's own build imports assets through this exact path (Entro.Game.targets), so build it as Debug.
	s.cli = filepath.Join(s.root, "src", "Entro.Cli", "bin", "Debug", "net10.0", "entro.dll")
	if err := s.run(ctx, job, s.root, s.dotnet, "build", filepath.Join(s.root, "src", "Entro.Cli", "Entro.Cli.csproj"), "-c", "Debug", "-nologo", "-v:q"); err != nil {
		return nil, fmt.Errorf("building Entro's command line: %w", err)
	}
	if err := s.run(ctx, job, s.root, s.dotnet, s.cli, "natives", "--root", s.root); err != nil {
		return nil, fmt.Errorf("fetching Entro's native libraries: %w", err)
	}

	e.mu.Lock()
	e.setups[job.ID] = s
	e.mu.Unlock()
	return s, nil
}

// provide returns a checkout of dep for the job: the one the project sits in, else the project's own clone of it in
// the job's cache folder, updated to the chosen ref.
func provide(ctx context.Context, job engine.Job, dep dependency, sourceDir string) (string, error) {
	if root, ok := enclosing(job.ProjectDir, dep.is); ok {
		job.Logf("%s: the project's own checkout (%s)", dep.name, root)
		return root, nil
	}
	repo := dep.repoFor(job.Settings, os.Getenv(dep.env), sourceDir)
	if repo == "" {
		return "", fmt.Errorf("this project builds against %s, but no %s repository is set: set %s in the project's engine settings (or %s repository in Settings) to its URL or folder", dep.name, dep.name, dep.repo, dep.name)
	}
	ref := strings.TrimSpace(job.Settings[dep.ref])
	if ref == "" {
		ref = "main"
	}
	cache := job.CacheDir
	if cache == "" {
		cache = job.WorkDir
	}
	root := filepath.Join(cache, dep.folder)
	commit, err := workspace.Prepare(ctx, job.Run, workspace.Checkout{Dir: root, Repo: repo, Ref: ref})
	if err != nil {
		return "", fmt.Errorf("checking out %s (%s at %s): %w", dep.name, repo, ref, err)
	}
	job.Logf("%s: %s at %s (%s)", dep.name, repo, ref, short(commit))
	return root, nil
}

func (s *setup) run(ctx context.Context, job engine.Job, dir, path string, args ...string) error {
	code, err := job.Run.Run(ctx, engine.Command{Path: path, Args: args, Dir: dir, Env: s.env})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("exit code %d (see the log)", code)
	}
	return nil
}

func (e *Entro) Test(ctx context.Context, job engine.Job, req engine.TestRequest) (engine.TestOutcome, error) {
	if req.Suite != "tests" {
		return engine.TestOutcome{}, fmt.Errorf("unknown Entro test suite %q", req.Suite)
	}
	s, err := e.ensure(ctx, job)
	if err != nil {
		return engine.TestOutcome{}, err
	}
	targets, err := TestTargets(job.ProjectDir, s.repo, req.Filter)
	if err != nil {
		return engine.TestOutcome{}, err
	}
	results := filepath.Join(job.WorkDir, "entro-test-results")
	os.RemoveAll(results)
	var codes []int
	for _, target := range targets {
		job.Logf("Testing %s", target)
		args := []string{s.cli, "test", target, "--results", results}
		if len(req.Tests) > 0 {
			args = append(args, "--tests", strings.Join(req.Tests, ";"))
		}
		code, err := job.Run.Run(ctx, engine.Command{Path: s.dotnet, Args: args, Dir: filepath.Dir(target), Env: s.env})
		if err != nil {
			return engine.TestOutcome{}, err
		}
		codes = append(codes, code)
	}
	files, _ := filepath.Glob(filepath.Join(results, "*.trx"))
	if len(files) == 0 {
		for _, c := range codes {
			if c != 0 {
				return engine.TestOutcome{}, fmt.Errorf("entro test exited with code %d without results (does it build?)", c)
			}
		}
		return engine.TestOutcome{Skipped: true, SkippedReason: "no test projects in " + strings.Join(targets, ", ")}, nil
	}
	var all testresults.Run
	for _, f := range files {
		run, err := testresults.ParseTRXFile(f)
		if err != nil {
			return engine.TestOutcome{}, err
		}
		all.Cases = append(all.Cases, run.Cases...)
		all.Duration += run.Duration
	}
	return engine.TestOutcome{Results: all, ResultsPath: results}, nil
}

// buildResult is what `entro build --result` writes (schema 1, the fields of the Unity package's result).
type buildResult struct {
	Schema      int      `json:"schema"`
	Target      string   `json:"target"`
	Success     bool     `json:"success"`
	DurationSec float64  `json:"durationSec"`
	SizeBytes   int64    `json:"sizeBytes"`
	Warnings    int      `json:"warnings"`
	Errors      []string `json:"errors"`
	OutputPath  string   `json:"outputPath"`
	Version     string   `json:"version"`
}

func (e *Entro) Build(ctx context.Context, job engine.Job, req engine.BuildRequest) (engine.BuildOutcome, error) {
	target, ok := entroTargets[req.Target]
	if !ok {
		return engine.BuildOutcome{}, fmt.Errorf("Entro cannot build target %q (yet): it builds windows and webgl", req.Target)
	}
	configuration := map[engine.BuildKind]string{engine.KindCompile: "Debug", engine.KindDevelopment: "Debug", engine.KindRelease: "Release"}[req.Kind]
	if configuration == "" {
		return engine.BuildOutcome{}, fmt.Errorf("Entro has no %q builds: use compile, development or release", req.Kind)
	}
	project, ok := GameProject(job.ProjectDir)
	if !ok {
		return engine.BuildOutcome{}, fmt.Errorf("no Entro game project (a .csproj importing Entro.Game.targets) in %s", job.ProjectDir)
	}
	s, err := e.ensure(ctx, job)
	if err != nil {
		return engine.BuildOutcome{}, err
	}
	start := time.Now()
	if req.Kind == engine.KindCompile {
		return s.compile(ctx, job, project, start)
	}

	// The web build is a folder to serve (wwwroot) inside dotnet's publish output: build next door, then move it to
	// OutDir, where the dashboard and itch.io expect index.html.
	out := req.OutDir
	if target == "web" {
		out = filepath.Join(job.WorkDir, "entro-web-publish")
		os.RemoveAll(out)
	}
	resultPath := filepath.Join(job.WorkDir, "build-"+string(req.Target)+".json")
	os.Remove(resultPath)
	args := append([]string{s.cli, "build", project, "--target", target, "--configuration", configuration, "--output", out, "--result", resultPath}, req.ExtraArgs...)
	code, err := job.Run.Run(ctx, engine.Command{Path: s.dotnet, Args: args, Dir: job.ProjectDir, Env: s.env})
	if err != nil {
		return engine.BuildOutcome{}, err
	}
	b, readErr := os.ReadFile(resultPath)
	if readErr != nil {
		return engine.BuildOutcome{Duration: time.Since(start)}, fmt.Errorf("entro build exited with code %d without writing a build result (see the log)", code)
	}
	var res buildResult
	if err := json.Unmarshal(b, &res); err != nil {
		return engine.BuildOutcome{}, fmt.Errorf("bad build result JSON: %w", err)
	}
	outcome := engine.BuildOutcome{
		Success:    res.Success && code == 0,
		OutputPath: res.OutputPath,
		SizeBytes:  res.SizeBytes,
		Warnings:   res.Warnings,
		Errors:     res.Errors,
		Duration:   time.Since(start),
		AppVersion: strings.TrimSpace(res.Version),
	}
	if outcome.Success && target == "web" {
		if err := moveTree(res.OutputPath, req.OutDir); err != nil {
			return engine.BuildOutcome{}, fmt.Errorf("moving the web build into place: %w", err)
		}
		outcome.OutputPath = req.OutDir
		outcome.SizeBytes = dirSize(req.OutDir)
	}
	if !outcome.Success && len(outcome.Errors) == 0 {
		outcome.Errors = []string{fmt.Sprintf("entro build exited with code %d", code)}
	}
	return outcome, nil
}

// compile builds the game project (assets included, as every build of it does) without publishing a player. MSBuild's
// file loggers collect the errors and warnings.
func (s *setup) compile(ctx context.Context, job engine.Job, project string, start time.Time) (engine.BuildOutcome, error) {
	errorsLog := filepath.Join(job.WorkDir, "compile-errors.log")
	warningsLog := filepath.Join(job.WorkDir, "compile-warnings.log")
	code, err := job.Run.Run(ctx, engine.Command{Path: s.dotnet, Dir: filepath.Dir(project), Env: s.env, Args: []string{
		"build", project, "-c", "Debug", "-nologo",
		"-flp1:logfile=" + errorsLog + ";errorsonly", "-flp2:logfile=" + warningsLog + ";warningsonly",
	}})
	if err != nil {
		return engine.BuildOutcome{}, err
	}
	out := engine.BuildOutcome{Success: code == 0, Errors: distinctLines(errorsLog), Warnings: len(distinctLines(warningsLog)),
		Duration: time.Since(start), AppVersion: strings.TrimPrefix(gameVersion(project), "game ")}
	if out.AppVersion == "source" {
		out.AppVersion = ""
	}
	if !out.Success && len(out.Errors) == 0 {
		out.Errors = []string{fmt.Sprintf("dotnet build exited with code %d", code)}
	}
	return out, nil
}

var projectSuffix = regexp.MustCompile(`\s*\[[^\]]+\.csproj\]$`)

func distinctLines(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		line = projectSuffix.ReplaceAllString(strings.TrimSpace(line), "")
		if line != "" && !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	return out
}

// FindSDK returns a folder holding dotnet.exe with a .NET SDK Entro can use: the pinned folder, else DOTNET_ROOT,
// the per-user install (%USERPROFILE%\.dotnet), the machine-wide one and every dotnet on PATH, in that order.
func FindSDK(pinned string) (string, error) {
	if p := strings.TrimSpace(pinned); p != "" {
		if strings.EqualFold(filepath.Ext(p), ".exe") {
			p = filepath.Dir(p)
		}
		if !hasSDK(p) {
			return "", fmt.Errorf("the .NET SDK folder set in Settings (%s) has no .NET %s SDK", p, SDKMajor)
		}
		return p, nil
	}
	var candidates []string
	if v := os.Getenv("DOTNET_ROOT"); v != "" {
		candidates = append(candidates, v)
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".dotnet"))
	}
	if pf := os.Getenv("ProgramFiles"); pf != "" {
		candidates = append(candidates, filepath.Join(pf, "dotnet"))
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(dir, "dotnet.exe")); err == nil {
			candidates = append(candidates, dir)
		}
	}
	for _, c := range candidates {
		if hasSDK(c) {
			return c, nil
		}
	}
	return "", fmt.Errorf("no .NET %s SDK found (looked in DOTNET_ROOT, %%USERPROFILE%%\\.dotnet, Program Files and PATH): install it from dot.net, or set the .NET SDK folder in Settings", SDKMajor)
}

func hasSDK(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "dotnet.exe")); err != nil {
		return false
	}
	sdks, _ := filepath.Glob(filepath.Join(dir, "sdk", SDKMajor+".*"))
	return len(sdks) > 0
}

// IsEntroCheckout reports whether dir is the root of the Entro repository.
func IsEntroCheckout(dir string) bool {
	for _, rel := range []string{"natives.json", filepath.Join("src", "Entro.Cli", "Entro.Cli.csproj")} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			return false
		}
	}
	return true
}

// IsBlondieCheckout reports whether dir is the root of the BlondieUtils repository (it holds the Entro layers).
func IsBlondieCheckout(dir string) bool {
	for _, rel := range []string{filepath.Join("Entro", "Directory.Build.props"), "dotnet"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			return false
		}
	}
	return true
}

// EnclosingEntro returns the Entro checkout dir sits in (its samples, say), and false when it isn't in one.
func EnclosingEntro(dir string) (string, bool) { return enclosing(dir, IsEntroCheckout) }

func enclosing(dir string, is func(string) bool) (string, bool) {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if is(d) {
			return d, true
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

// Repo picks the Entro repository a project builds against: its own setting, the global one, the service's
// ENTRO_ROOT, else (for a local repository) an Entro checkout beside a folder above the project, as BlondieUtils looks
// for one next to itself.
func Repo(settings map[string]string, envRoot, sourceDir string) string {
	return entroDep.repoFor(settings, envRoot, sourceDir)
}

// BlondieRepo picks the BlondieUtils repository the same way: blondieRepo, blondie.repo, BLONDIE_ROOT, else a
// BlondieUtils checkout beside a folder above a local project.
func BlondieRepo(settings map[string]string, envRoot, sourceDir string) string {
	return blondieDep.repoFor(settings, envRoot, sourceDir)
}

func (d dependency) repoFor(settings map[string]string, envRoot, sourceDir string) string {
	for _, v := range []string{settings[d.repo], settings[d.globalRepo], envRoot} {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	if sourceDir == "" {
		return ""
	}
	for dir := filepath.Clean(sourceDir); filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		if sibling := filepath.Join(filepath.Dir(dir), d.sibling); sibling != dir && d.is(sibling) {
			return sibling
		}
	}
	return ""
}

// readsBlondieRoot matches a Directory.Build.props that looks for BlondieUtils through BLONDIE_ROOT.
var readsBlondieRoot = regexp.MustCompile(`\$\(BLONDIE_ROOT\)`)

// NeedsBlondie reports whether a game outside BlondieUtils builds on it: the project names a BlondieUtils
// repository, or a Directory.Build.props between the game and its repository root reads BLONDIE_ROOT.
func NeedsBlondie(projectDir, repo string, settings map[string]string) bool {
	if _, inside := enclosing(projectDir, IsBlondieCheckout); inside {
		return false
	}
	if strings.TrimSpace(settings[SettingBlondieRepo]) != "" {
		return true
	}
	repo = filepath.Clean(repo)
	for d := filepath.Clean(projectDir); ; d = filepath.Dir(d) {
		if b, err := os.ReadFile(filepath.Join(d, "Directory.Build.props")); err == nil && readsBlondieRoot.Match(b) {
			return true
		}
		if d == repo || filepath.Dir(d) == d || !strings.HasPrefix(d, repo) {
			return false
		}
	}
}

// repoRoot is the git checkout holding dir (the folder with .git), or dir itself.
func repoRoot(dir string) string {
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

// TestTargets is what `entro test` runs: the filter's paths (relative to the repository root), else the solution
// nearest the project folder, else the project folder itself.
func TestTargets(projectDir, repo, filter string) ([]string, error) {
	var targets []string
	for _, part := range strings.Split(filter, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		p := filepath.Join(repo, filepath.FromSlash(part))
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("test filter: %s not found in the repository", part)
		}
		targets = append(targets, p)
	}
	if len(targets) > 0 {
		return targets, nil
	}
	repo = filepath.Clean(repo)
	for d := filepath.Clean(projectDir); ; d = filepath.Dir(d) {
		var found []string
		for _, pattern := range []string{"*.slnx", "*.sln"} {
			m, _ := filepath.Glob(filepath.Join(d, pattern))
			found = append(found, m...)
		}
		if len(found) > 0 {
			sort.Strings(found)
			return SolutionTargets(found[0])
		}
		if d == repo || filepath.Dir(d) == d || !strings.HasPrefix(d, repo) {
			break
		}
	}
	return []string{projectDir}, nil
}

// solutionProject matches a project path in a .slnx (Path="...") or a .sln (Project(...) = "name", "path", ...).
var solutionProject = regexp.MustCompile(`(?:Path="([^"]+\.\w+proj)"|Project\("[^"]*"\)\s*=\s*"[^"]*",\s*"([^"]+\.\w+proj)")`)

// testProject matches what makes a .csproj a test project.
var testProject = regexp.MustCompile(`(?i)<IsTestProject>\s*true|"(xunit|xunit\.v3|MSTest|NUnit|Microsoft\.NET\.Test\.Sdk)"`)

// SolutionTargets is a solution, or, when it lists projects the checkout doesn't have (BlondieUtils' solution names
// Entro's projects beside the repository, where only a developer's PC has them), its test projects that are there:
// their own references find Entro through ENTRO_ROOT.
func SolutionTargets(solution string) ([]string, error) {
	text, err := os.ReadFile(solution)
	if err != nil {
		return nil, err
	}
	var missing, tests []string
	for _, m := range solutionProject.FindAllStringSubmatch(string(text), -1) {
		rel := m[1] + m[2]
		p := filepath.Join(filepath.Dir(solution), filepath.FromSlash(strings.ReplaceAll(rel, `\`, "/")))
		b, err := os.ReadFile(p)
		if err != nil {
			missing = append(missing, rel)
			continue
		}
		if testProject.Match(b) {
			tests = append(tests, p)
		}
	}
	if len(missing) == 0 {
		return []string{solution}, nil
	}
	if len(tests) == 0 {
		return nil, fmt.Errorf("%s lists projects this checkout doesn't have (%s) and no test projects it does: name the test projects in the test filter", filepath.Base(solution), strings.Join(missing, ", "))
	}
	return tests, nil
}

// moveTree moves a folder's contents into dst (replacing dst), copying when a rename can't.
func moveTree(src, dst string) error {
	os.RemoveAll(dst)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}

func dirSize(dir string) int64 {
	var total int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func short(commit string) string {
	if len(commit) > 10 {
		return commit[:10]
	}
	return commit
}

var _ engine.Engine = (*Entro)(nil)
var _ engine.WorkspacePreparer = (*Entro)(nil)

// Marker describes what makes a folder an Entro project; FindProjects does the finding.
func (*Entro) Marker() string { return "a .csproj importing Entro.Game.targets" }

// FindProjects returns the folders of the repository's Entro game projects.
func (*Entro) FindProjects(files []string, read func(path string) (string, bool)) []string {
	var folders []string
	for _, f := range files {
		if !strings.HasSuffix(strings.ToLower(f), ".csproj") {
			continue
		}
		if text, ok := read(f); ok && gameTargets.MatchString(text) {
			dir := path.Dir(f)
			if dir == "." {
				dir = ""
			}
			folders = append(folders, dir)
		}
	}
	return folders
}

// Inspect checks what tests and builds will need: a .NET SDK, and an Entro checkout to build against.
func (*Entro) Inspect(read func(rel string) (string, bool), settings map[string]string) engine.Inspection {
	in := engine.Inspection{Version: "source"}
	if _, err := FindSDK(settings[SettingDotnet]); err == nil {
		in.Installed = true
	} else {
		in.Warnings = append(in.Warnings, err.Error())
	}
	insideEntro := false
	for up := 0; up <= 8 && !insideEntro; up++ {
		_, insideEntro = read(strings.Repeat("../", up) + "src/Entro.Cli/Entro.Cli.csproj")
	}
	if !insideEntro && strings.TrimSpace(settings[SettingGlobalRepo]) == "" && os.Getenv("ENTRO_ROOT") == "" {
		in.Warnings = append(in.Warnings, "this game builds against Entro, which isn't in its repository: set entroRepo in the project's engine settings (or Entro repository in Settings), unless the repository is a local folder with an Entro checkout beside it")
	}
	readsBlondie := false
	for up := 0; up <= 8 && !readsBlondie; up++ {
		text, ok := read(strings.Repeat("../", up) + "Directory.Build.props")
		readsBlondie = ok && readsBlondieRoot.MatchString(text)
	}
	if readsBlondie && strings.TrimSpace(settings[SettingGlobalBlondieRepo]) == "" && os.Getenv("BLONDIE_ROOT") == "" {
		in.Warnings = append(in.Warnings, "this game also builds on BlondieUtils (it reads BLONDIE_ROOT): set blondieRepo in the project's engine settings (or BlondieUtils repository in Settings), unless the repository is a local folder with a BlondieUtils checkout beside it")
	}
	return in
}

var _ engine.Inspector = (*Entro)(nil)
var _ engine.ProjectFinder = (*Entro)(nil)
