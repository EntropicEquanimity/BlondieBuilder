package unity

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// TestAssembly is a test assembly definition found in a project.
type TestAssembly struct {
	Name     string
	Path     string // asmdef path relative to the project
	EditMode bool   // true when the assembly only runs in the Editor (EditMode); false = PlayMode
}

type asmdef struct {
	Name                    string   `json:"name"`
	References              []string `json:"references"`
	IncludePlatforms        []string `json:"includePlatforms"`
	PrecompiledReferences   []string `json:"precompiledReferences"`
	OptionalUnityReferences []string `json:"optionalUnityReferences"`
	DefineConstraints       []string `json:"defineConstraints"`
}

var testRunnerRefs = map[string]bool{
	"UnityEngine.TestRunner":                true,
	"UnityEditor.TestRunner":                true,
	"GUID:27619889b8ba8c24980f49ee34dbb44a": true, // UnityEngine.TestRunner
	"GUID:0acc523941302664db1f4e527237feb3": true, // UnityEditor.TestRunner
}

func (a asmdef) isTest() bool {
	for _, r := range a.References {
		if testRunnerRefs[r] {
			return true
		}
	}
	for _, r := range a.PrecompiledReferences {
		if strings.EqualFold(r, "nunit.framework.dll") {
			return true
		}
	}
	for _, r := range a.OptionalUnityReferences {
		if r == "TestAssemblies" {
			return true
		}
	}
	return false
}

func (a asmdef) editorOnly() bool {
	return len(a.IncludePlatforms) == 1 && a.IncludePlatforms[0] == "Editor"
}

// DiscoverTestAssemblies finds the project's own test assemblies: asmdefs under Assets/ and embedded or local
// packages under Packages/ that reference Unity's Test Runner or NUnit. Tests inside registry packages are left
// out, so only the game's tests run. Folders Unity ignores (ending in ~ or starting with .) are skipped.
func DiscoverTestAssemblies(projectDir string) ([]TestAssembly, error) {
	var out []TestAssembly
	for _, root := range []string{"Assets", "Packages"} {
		base := filepath.Join(projectDir, root)
		if _, err := os.Stat(base); err != nil {
			continue
		}
		err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // unreadable folder: skip it
			}
			name := d.Name()
			if d.IsDir() {
				if p != base && (strings.HasSuffix(name, "~") || strings.HasPrefix(name, ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".asmdef") {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return nil
			}
			var a asmdef
			if json.Unmarshal(trimBOM(b), &a) != nil || a.Name == "" || !a.isTest() {
				return nil
			}
			rel, _ := filepath.Rel(projectDir, p)
			out = append(out, TestAssembly{Name: a.Name, Path: filepath.ToSlash(rel), EditMode: a.editorOnly()})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// SelectAssemblies keeps the assemblies for one suite that match the filter. The filter is a list of name globs
// separated by ';', ',' or spaces; a glob starting with '!' excludes. Empty = every assembly.
func SelectAssemblies(all []TestAssembly, editMode bool, filter string) []string {
	var include, exclude []string
	for _, f := range strings.FieldsFunc(filter, func(r rune) bool { return r == ';' || r == ',' || r == ' ' || r == '\n' }) {
		if strings.HasPrefix(f, "!") {
			exclude = append(exclude, f[1:])
		} else {
			include = append(include, f)
		}
	}
	var out []string
	for _, a := range all {
		if a.EditMode != editMode {
			continue
		}
		if len(include) > 0 && !matchAny(include, a.Name) {
			continue
		}
		if matchAny(exclude, a.Name) {
			continue
		}
		out = append(out, a.Name)
	}
	return out
}

func matchAny(globs []string, name string) bool {
	for _, g := range globs {
		if ok, _ := path.Match(g, name); ok {
			return true
		}
	}
	return false
}

func trimBOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}
