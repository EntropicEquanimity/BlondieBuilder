// Package digest turns job logs and test failures into the few lines an agent (or a person) needs: compile errors
// with file and line, the first real error of a failed step, and where a failing test failed. Reading a 10 MB
// engine log costs an agent a fortune in tokens; a digest costs a few hundred.
package digest

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Issue is one distinct problem found in a log.
type Issue struct {
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Code    string `json:"code,omitempty"` // compiler code such as CS0103
	Message string `json:"message"`
	Count   int    `json:"count,omitempty"` // how many times it appeared (when more than once)
}

// Log is the digest of a job log.
type Log struct {
	Errors   []Issue `json:"errors,omitempty"`
	Warnings int     `json:"warnings,omitempty"` // distinct compiler warnings
	// FirstError is the first error-looking line, for failures that are not compiler errors.
	FirstError string `json:"firstError,omitempty"`
	Lines      int    `json:"lines"`
	Truncated  bool   `json:"truncated,omitempty"` // more distinct errors than were kept
}

// MaxErrors is how many distinct errors a digest keeps.
const MaxErrors = 25

var (
	// Assets/Foo.cs(12,5): error CS0103: The name 'x' does not exist
	compilerRe = regexp.MustCompile(`^\s*(.+?\.(?:cs|shader|hlsl|cginc|gd|cpp|h))\((\d+)(?:,\d+)?\):\s*(error|warning)\s+([A-Z]+\d+):\s*(.+)$`)
	// Shader error in 'Name': message at line 12 (on d3d11)
	shaderRe = regexp.MustCompile(`^Shader error in '([^']+)': (.+?) at (?:line (\d+)|.+)`)
	// Lines BlondieBuilder itself writes, and common engine failure lines.
	errorLineRe = regexp.MustCompile(`(?i)^(ERROR: |BUILD ERROR: |FAILED |Build Finished, Result: Failure|error: |Error: |Exception: |.*Exception: |Aborting batchmode|Scripts have compiler errors)`)
	noiseRe     = regexp.MustCompile(`(?i)(0 errors|no errors|DisplayProgressbar|memorysetup-|##utp:|\[Licensing::|Curl error 42)`)
)

// Analyze reads a log file and digests it. Lines are matched one at a time, so huge logs use little memory.
func Analyze(path string) (Log, error) {
	f, err := os.Open(path)
	if err != nil {
		return Log{}, err
	}
	defer f.Close()
	var d Log
	seen := map[string]int{} // key -> index in d.Errors
	warnings := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 256*1024), 4*1024*1024)
	for sc.Scan() {
		d.Lines++
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" || noiseRe.MatchString(line) {
			continue
		}
		if m := compilerRe.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[2])
			issue := Issue{File: cleanPath(m[1]), Line: n, Code: m[4], Message: strings.TrimSpace(m[5])}
			key := issue.File + ":" + m[2] + ":" + issue.Code + ":" + issue.Message
			if m[3] == "warning" {
				warnings[key] = true
				continue
			}
			add(&d, seen, key, issue)
			continue
		}
		if m := shaderRe.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[3])
			add(&d, seen, "shader:"+m[1]+":"+m[2], Issue{File: m[1], Line: n, Message: m[2]})
			continue
		}
		if d.FirstError == "" && errorLineRe.MatchString(line) {
			d.FirstError = clip(strings.TrimSpace(line), 400)
		}
	}
	d.Warnings = len(warnings)
	for i := range d.Errors {
		if d.Errors[i].Count == 1 {
			d.Errors[i].Count = 0 // only show counts that say something
		}
	}
	return d, sc.Err()
}

func add(d *Log, seen map[string]int, key string, issue Issue) {
	if i, ok := seen[key]; ok {
		d.Errors[i].Count++
		return
	}
	if len(d.Errors) >= MaxErrors {
		d.Truncated = true
		return
	}
	issue.Count = 1
	issue.Message = clip(issue.Message, 300)
	seen[key] = len(d.Errors)
	d.Errors = append(d.Errors, issue)
}

// Location is where a failing test failed, from its stack trace.
type Location struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

var (
	// Unity/Mono: "at Game.Tests.X.Y () [0x00001] in D:\proj\Assets\Tests\X.cs:12"
	monoFrameRe = regexp.MustCompile(`\bin (.+?):(\d+)\s*$`)
	// .NET: "at Game.Tests.X.Y() in D:\proj\Tests\X.cs:line 12"
	dotnetFrameRe = regexp.MustCompile(`\bin (.+?):line (\d+)\s*$`)
)

// TestLocation finds the first stack frame in the project's own code (not NUnit, Unity or the runtime).
func TestLocation(stack, projectRoot string) *Location {
	for _, raw := range strings.Split(stack, "\n") {
		line := strings.TrimSpace(raw)
		m := dotnetFrameRe.FindStringSubmatch(line)
		if m == nil {
			m = monoFrameRe.FindStringSubmatch(line)
		}
		if m == nil {
			continue
		}
		file := m[1]
		low := strings.ToLower(filepath.ToSlash(file))
		if strings.Contains(low, "/nunit") || strings.Contains(low, "unityengine") || strings.Contains(low, "/buildagent/") ||
			strings.Contains(low, "/library/packagecache/") || strings.HasPrefix(low, "<") {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		return &Location{File: relTo(file, projectRoot), Line: n}
	}
	return nil
}

// Message shortens a failure message to its first lines.
func Message(msg string, maxLines int) string {
	lines := strings.Split(strings.TrimSpace(msg), "\n")
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], "…")
	}
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \r")
	}
	return clip(strings.Join(lines, "\n"), 500)
}

func cleanPath(p string) string { return filepath.ToSlash(strings.TrimSpace(p)) }

func relTo(file, root string) string {
	if root != "" {
		if rel, err := filepath.Rel(root, file); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(file)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
