package unity

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
)

// Unity reads a relative "file:" package in Packages/manifest.json against the Packages folder. Projects that link
// packages from a sibling checkout ("file:../../../MyLibrary/Packages/com.me.lib") find nothing from a workspace
// clone, so before each run the links that leave the repository are pointed at the same folders seen from the
// project's own folder. Links to folders inside the repository, and absolute links, are left as they are. The
// change stays in the workspace: the next checkout puts the file back.

var fileDependency = regexp.MustCompile(`"file:([^"]+)"`)

// PrepareWorkspace makes the manifest's outside links absolute when the project is a local folder.
func (*Unity) PrepareWorkspace(job engine.Job, sourceDir string) error {
	if sourceDir == "" {
		return nil
	}
	path := filepath.Join(job.ProjectDir, "Packages", "manifest.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return nil // no manifest: nothing to resolve
	}
	text, n := resolvePackageLinks(string(b), filepath.Join(job.ProjectDir, "Packages"), filepath.Join(sourceDir, "Packages"))
	if n == 0 {
		return nil
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return err
	}
	job.Logf("Pointed %d local package link(s) in Packages/manifest.json at the project's own folder (%s).", n, sourceDir)
	return nil
}

// resolvePackageLinks rewrites the relative file: links that exist from sourcePackages but not from workPackages.
func resolvePackageLinks(manifest, workPackages, sourcePackages string) (string, int) {
	n := 0
	out := fileDependency.ReplaceAllStringFunc(manifest, func(m string) string {
		rel := fileDependency.FindStringSubmatch(m)[1]
		if isAbsolute(rel) {
			return m
		}
		local := filepath.FromSlash(rel)
		if _, err := os.Stat(filepath.Join(workPackages, local)); err == nil {
			return m // inside the repository: the clone has it
		}
		target := filepath.Clean(filepath.Join(sourcePackages, local))
		if _, err := os.Stat(target); err != nil {
			return m // missing on this PC too; Unity will say so
		}
		n++
		return `"file:` + filepath.ToSlash(target) + `"`
	})
	return out, n
}

func isAbsolute(p string) bool {
	return strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || filepath.IsAbs(filepath.FromSlash(p)) ||
		len(p) >= 2 && p[1] == ':'
}

var _ engine.WorkspacePreparer = (*Unity)(nil)
