package unity

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
)

// A project can declare its own build in C#: a static method marked [BlondieCustomBuild("name", Label = "...",
// Platform = "webgl", Defines = "A;B")] in an Editor assembly. The method may sit in an assembly that only exists
// while a scripting define is on, so Unity cannot list it before the define is set. BlondieBuilder therefore finds
// these builds by reading the project's .cs files (Assets, embedded packages and local "file:" packages), not by
// asking Unity. The attribute may sit inside #if blocks: it is found as text.

// CustomBuild is one build a project declares.
type CustomBuild struct {
	Name     string   // the id inside the project; the target is "custom-" + Name
	Label    string   // what the dashboard shows; Name when the attribute gives none
	Platform string   // the built-in target it builds for ("windows" when the attribute gives none)
	Defines  []string // scripting defines set before the build
}

// Target is the engine-neutral target id of the build.
func (c CustomBuild) Target() engine.Target { return engine.Target(engine.CustomTargetPrefix + c.Name) }

// customAttr matches the attribute and captures its arguments. Strings are skipped as a whole, so a ")" inside a
// label does not end the arguments. The attribute can follow "[" or "," (several attributes in one pair of
// brackets), carry a namespace, and drop the "Attribute" ending.
var customAttr = regexp.MustCompile(`[\[,]\s*(?:[A-Za-z_]\w*\s*\.\s*)*BlondieCustomBuild(?:Attribute)?\s*\(((?:@"(?:[^"]|"")*"|"(?:[^"\\\n]|\\.)*"|[^)"])*)\)`)

var customName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// CustomTargets implements engine.CustomTargeter.
func (*Unity) CustomTargets(dir string) []engine.TargetInfo {
	var out []engine.TargetInfo
	for _, c := range ScanCustomBuilds(dir) {
		out = append(out, engine.TargetInfo{ID: c.Target(), Label: c.Label})
	}
	return out
}

var _ engine.CustomTargeter = (*Unity)(nil)

// FindCustomBuild looks one declared build up by name (ignoring case).
func FindCustomBuild(dir, name string) (CustomBuild, bool) {
	for _, c := range ScanCustomBuilds(dir) {
		if strings.EqualFold(c.Name, name) {
			return c, true
		}
	}
	return CustomBuild{}, false
}

// ScanCustomBuilds reads the .cs files of a Unity project folder and returns the declared builds, sorted by name.
// When two files declare the same name, the first found wins.
func ScanCustomBuilds(projectDir string) []CustomBuild {
	var out []CustomBuild
	seen := map[string]bool{}
	for _, root := range sourceRoots(projectDir) {
		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != root && (strings.HasPrefix(d.Name(), ".") || strings.HasSuffix(d.Name(), "~")) {
					return filepath.SkipDir // Unity ignores these folders too
				}
				return nil
			}
			if !strings.EqualFold(filepath.Ext(path), ".cs") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(b), "BlondieCustomBuild") {
				return nil
			}
			for _, c := range ParseCustomBuilds(string(b)) {
				if key := strings.ToLower(c.Name); !seen[key] {
					seen[key] = true
					out = append(out, c)
				}
			}
			return nil
		})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// sourceRoots lists the folders holding a project's own scripts: Assets, the packages inside Packages, and the
// local "file:" packages Packages/manifest.json points at.
func sourceRoots(projectDir string) []string {
	roots := []string{filepath.Join(projectDir, "Assets")}
	packages := filepath.Join(projectDir, "Packages")
	if entries, err := os.ReadDir(packages); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				roots = append(roots, filepath.Join(packages, e.Name()))
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(packages, "manifest.json")); err == nil {
		var m struct {
			Dependencies map[string]string `json:"dependencies"`
		}
		if json.Unmarshal(b, &m) == nil {
			var linked []string
			for _, v := range m.Dependencies {
				rel, ok := strings.CutPrefix(v, "file:")
				if !ok {
					continue
				}
				dir := filepath.FromSlash(rel)
				if !isAbsolute(rel) {
					dir = filepath.Join(packages, dir)
				}
				if info, err := os.Stat(dir); err == nil && info.IsDir() {
					linked = append(linked, filepath.Clean(dir))
				}
			}
			sort.Strings(linked)
			roots = append(roots, linked...)
		}
	}
	// A package that is both embedded and linked would be scanned twice; the name check drops the repeats.
	return roots
}

// ParseCustomBuilds finds the [BlondieCustomBuild] attributes in the text of one C# file. Comments are ignored; an
// attribute whose name is not a plain string, or not made of letters, digits, "-" and "_", is skipped.
func ParseCustomBuilds(src string) []CustomBuild {
	var out []CustomBuild
	for _, m := range customAttr.FindAllStringSubmatch(blankComments(src), -1) {
		if c, ok := parseCustomArgs(m[1]); ok {
			out = append(out, c)
		}
	}
	return out
}

func parseCustomArgs(args string) (CustomBuild, bool) {
	c := CustomBuild{Platform: "windows"}
	named := false
	hasName := false
	for i, part := range splitArgs(args) {
		key, val := "", part
		if k, v, ok := splitNamed(part); ok {
			key, val = k, v
		}
		s, ok := stringLiteral(val)
		if !ok {
			continue // not a plain string (a constant, say): this argument cannot be read
		}
		switch strings.ToLower(key) {
		case "":
			if i == 0 && !named {
				c.Name, hasName = s, true
			}
		case "name":
			c.Name, hasName = s, true
		case "label":
			c.Label = s
		case "platform":
			c.Platform = strings.ToLower(strings.TrimSpace(s))
		case "defines":
			c.Defines = splitDefines(s)
		}
		if key != "" {
			named = true
		}
	}
	c.Name = strings.TrimSpace(c.Name)
	if !hasName || !customName.MatchString(c.Name) {
		return CustomBuild{}, false
	}
	if c.Label == "" {
		c.Label = c.Name
	}
	return c, true
}

// splitArgs splits attribute arguments at the commas outside strings.
func splitArgs(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '@' && i+1 < len(s) && s[i+1] == '"':
			i = skipVerbatim(s, i+1)
		case s[i] == '"':
			i = skipString(s, i)
		case s[i] == ',':
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	return append(out, strings.TrimSpace(s[start:]))
}

// splitNamed splits "Key = value" or "key: value". A "=" or ":" inside a string does not count.
func splitNamed(part string) (key, val string, ok bool) {
	if len(part) == 0 || part[0] == '"' || part[0] == '@' {
		return "", "", false
	}
	i := strings.IndexAny(part, "=:")
	if i <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(part[:i])
	for _, r := range key {
		if r != '_' && !(r >= '0' && r <= '9') && !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') {
			return "", "", false
		}
	}
	return key, strings.TrimSpace(part[i+1:]), true
}

// stringLiteral reads one "text" or @"text" literal (nothing else around it).
func stringLiteral(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, `@"`) && strings.HasSuffix(v, `"`) && len(v) >= 3 {
		return strings.ReplaceAll(v[2:len(v)-1], `""`, `"`), true
	}
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return "", false
	}
	var b strings.Builder
	body := v[1 : len(v)-1]
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' || i+1 == len(body) {
			b.WriteByte(body[i])
			continue
		}
		i++
		switch body[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		default:
			b.WriteByte(body[i]) // \" \\ and the rest stand for themselves
		}
	}
	return b.String(), true
}

func splitDefines(s string) []string {
	var out []string
	for _, d := range strings.Split(s, ";") {
		if d = strings.TrimSpace(d); d != "" {
			out = append(out, d)
		}
	}
	return out
}

// skipString returns the index of the closing quote of the string starting at s[i] (or the end).
func skipString(s string, i int) int {
	for i++; i < len(s); i++ {
		if s[i] == '\\' {
			i++
		} else if s[i] == '"' {
			return i
		}
	}
	return len(s)
}

// skipVerbatim is skipString for @"..." strings, where a doubled quote is part of the text.
func skipVerbatim(s string, i int) int {
	for i++; i < len(s); i++ {
		if s[i] == '"' {
			if i+1 < len(s) && s[i+1] == '"' {
				i++
				continue
			}
			return i
		}
	}
	return len(s)
}

// blankComments replaces the text of // and /* */ comments with spaces (keeping line breaks), so a commented-out
// attribute is not found. Strings and characters are left alone, so "http://x" stays whole.
func blankComments(src string) string {
	b := []byte(src)
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '/' && i+1 < len(b) && b[i+1] == '/':
			for ; i < len(b) && b[i] != '\n'; i++ {
				b[i] = ' '
			}
		case b[i] == '/' && i+1 < len(b) && b[i+1] == '*':
			end := i + 2
			for end+1 < len(b) && !(b[end] == '*' && b[end+1] == '/') {
				end++
			}
			end = min(end+2, len(b))
			for ; i < end; i++ {
				if b[i] != '\n' && b[i] != '\r' {
					b[i] = ' '
				}
			}
			i--
		case b[i] == '@' && i+1 < len(b) && b[i+1] == '"':
			i = skipVerbatim(src, i+1)
		case b[i] == '"':
			i = skipString(src, i)
		case b[i] == '\'':
			for i++; i < len(b) && b[i] != '\'' && b[i] != '\n'; i++ {
				if b[i] == '\\' {
					i++
				}
			}
		}
	}
	return string(b)
}

// SetDefinesMethod is the static method that adds scripting defines (its own Unity launch, because a changed
// define recompiles the project).
const SetDefinesMethod = "BlondieBuilder.Editor.BuildCli.SetDefines"

// DefinesArgs is the Unity command line of launch 1 of a custom build: add the build's scripting defines to the
// platform and quit. It does not switch platform; launch 2 does.
func DefinesArgs(job engine.Job, platform string, defines []string, resultPath, logFile string) []string {
	return []string{
		"-batchmode", "-quit", "-nographics",
		"-projectPath", job.ProjectDir,
		"-executeMethod", SetDefinesMethod,
		"-bbTarget", platform,
		"-bbDefines", strings.Join(defines, ";"),
		"-bbResult", resultPath,
		"-bbJobId", job.ID,
		"-logFile", logFile,
	}
}

// buildCustom runs a build the project declares with [BlondieCustomBuild]. It is up to two Unity launches: the first
// sets the build's scripting defines (only when it has any), the second switches to the platform and runs the
// method. Each launch has its own log. A compile check does not run the method: it compiles the build's platform
// as a built-in target would, without the defines.
func (u *Unity) buildCustom(ctx context.Context, job engine.Job, req engine.BuildRequest) (engine.BuildOutcome, error) {
	name := strings.TrimPrefix(string(req.Target), engine.CustomTargetPrefix)
	cb, ok := FindCustomBuild(job.ProjectDir, name)
	if !ok {
		return engine.BuildOutcome{}, fmt.Errorf("the project declares no custom build %q (a static method with [BlondieCustomBuild(%q)] in Assets or a local package)", name, name)
	}
	if req.Kind == engine.KindCompile {
		req.Target = engine.Target(cb.Platform)
		return u.Build(ctx, job, req)
	}
	if _, ok := engine.LookupKind(req.Kind); !ok {
		return engine.BuildOutcome{}, fmt.Errorf("unknown build kind %q", req.Kind)
	}
	ut, ok := unityTargets[engine.Target(cb.Platform)]
	if !ok {
		return engine.BuildOutcome{}, fmt.Errorf("custom build %q has platform %q, which Unity cannot build", name, cb.Platform)
	}
	editor, err := u.editor(job)
	if err != nil {
		return engine.BuildOutcome{}, err
	}
	if err := CheckModule(editor, cb.Platform); err != nil {
		return engine.BuildOutcome{}, err
	}
	if err := os.MkdirAll(req.OutDir, 0o755); err != nil {
		return engine.BuildOutcome{}, err
	}
	start := time.Now()
	if len(cb.Defines) > 0 {
		resultPath := filepath.Join(job.WorkDir, "defines-"+cb.Name+".json")
		logFile := filepath.Join(job.WorkDir, "unity-defines-"+cb.Name+".log")
		job.Logf("Custom build %s, launch 1 of 2: setting scripting defines %s", cb.Name, strings.Join(cb.Defines, ";"))
		stopStrayCompilerServers(job, editor)
		res, code, err := u.launch(ctx, job, editor, DefinesArgs(job, cb.Platform, cb.Defines, resultPath, logFile), resultPath, logFile)
		if err != nil {
			return engine.BuildOutcome{Duration: time.Since(start)}, err
		}
		if !res.Success || code != 0 {
			out := outcome(res, code, req, time.Since(start))
			out.Success = false
			return out, nil
		}
	}
	resultPath := filepath.Join(job.WorkDir, "build-custom-"+cb.Name+".json")
	logFile := filepath.Join(job.WorkDir, "unity-build-custom-"+cb.Name+".log")
	launchNo := "1 of 1"
	if len(cb.Defines) > 0 {
		launchNo = "2 of 2"
	}
	job.Logf("Custom build %s, launch %s: running the build method for %s", cb.Name, launchNo, cb.Platform)
	launchReq := req
	launchReq.Target = engine.Target(cb.Platform) // BuildCli knows the platform, not the custom id
	stopStrayCompilerServers(job, editor)
	res, code, err := u.launch(ctx, job, editor, BuildArgs(job, launchReq, ut, cb.Name, resultPath, logFile), resultPath, logFile)
	if err != nil {
		return engine.BuildOutcome{Duration: time.Since(start)}, err
	}
	return outcome(res, code, req, time.Since(start)), nil
}
