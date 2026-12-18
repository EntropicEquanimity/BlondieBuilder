package unity

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ReadVersion returns the Editor version in ProjectSettings/ProjectVersion.txt.
func ReadVersion(projectDir string) (string, error) {
	f, err := os.Open(filepath.Join(projectDir, "ProjectSettings", "ProjectVersion.txt"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "m_EditorVersion:"); ok {
			return strings.TrimSpace(v), nil
		}
	}
	return "", fmt.Errorf("no m_EditorVersion in ProjectVersion.txt")
}

// EditorRoots returns the folders that hold one sub-folder per installed Editor version: the configured roots
// first (semicolon-separated), then Unity Hub's default and secondary install folders.
func EditorRoots(configured string) []string {
	var roots []string
	for _, r := range strings.Split(configured, ";") {
		if r = strings.TrimSpace(r); r != "" {
			roots = append(roots, r)
		}
	}
	switch runtime.GOOS {
	case "windows":
		roots = append(roots, filepath.Join(os.Getenv("ProgramFiles"), "Unity", "Hub", "Editor"))
	case "darwin":
		roots = append(roots, "/Applications/Unity/Hub/Editor")
	default:
		if home, err := os.UserHomeDir(); err == nil {
			roots = append(roots, filepath.Join(home, "Unity", "Hub", "Editor"))
		}
	}
	// Unity Hub stores a custom install location as a JSON string in secondaryInstallPath.json.
	if cfg, err := os.UserConfigDir(); err == nil {
		if b, err := os.ReadFile(filepath.Join(cfg, "UnityHub", "secondaryInstallPath.json")); err == nil {
			var p string
			if json.Unmarshal(b, &p) == nil && p != "" {
				roots = append(roots, p)
			}
		}
	}
	return roots
}

// editorExe is the Editor executable inside a version folder.
func editorExe(versionDir string) string {
	switch runtime.GOOS {
	case "windows":
		return filepath.Join(versionDir, "Editor", "Unity.exe")
	case "darwin":
		return filepath.Join(versionDir, "Unity.app", "Contents", "MacOS", "Unity")
	default:
		return filepath.Join(versionDir, "Editor", "Unity")
	}
}

// FindEditor returns the Editor executable for a version.
func FindEditor(version, configuredRoots string) (string, error) {
	roots := EditorRoots(configuredRoots)
	for _, root := range roots {
		exe := editorExe(filepath.Join(root, version))
		if _, err := os.Stat(exe); err == nil {
			return exe, nil
		}
	}
	return "", fmt.Errorf("Unity %s is not installed (looked in %s). Install it with Unity Hub, or add its folder under Settings > Unity Editor folders",
		version, strings.Join(roots, "; "))
}

// InstalledVersions lists Editor versions found in the roots.
func InstalledVersions(configuredRoots string) []string {
	var out []string
	seen := map[string]bool{}
	for _, root := range EditorRoots(configuredRoots) {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() && !seen[e.Name()] {
				if _, err := os.Stat(editorExe(filepath.Join(root, e.Name()))); err == nil {
					seen[e.Name()] = true
					out = append(out, e.Name())
				}
			}
		}
	}
	return out
}

// moduleFolder is the PlaybackEngines folder a target needs, relative to the Editor's Data folder.
var moduleFolder = map[string]string{
	"webgl":   "WebGLSupport",
	"android": "AndroidPlayer",
	"ios":     "iOSSupport",
	"linux":   "LinuxStandaloneSupport",
	"macos":   "MacStandaloneSupport",
	"windows": "WindowsStandaloneSupport",
}

// CheckModule reports a clear error when the Editor lacks the build support module for a target.
func CheckModule(editor, target string) error {
	folder, ok := moduleFolder[target]
	if !ok || runtime.GOOS != "windows" {
		return nil
	}
	dir := filepath.Join(filepath.Dir(editor), "Data", "PlaybackEngines", folder)
	if _, err := os.Stat(dir); err != nil {
		// The Windows Editor ships its own Windows player inside the Editor folder.
		if target == "windows" {
			return nil
		}
		return fmt.Errorf("this Editor has no %s build support (%s missing). Add the module in Unity Hub > Installs > Add modules", target, folder)
	}
	return nil
}
