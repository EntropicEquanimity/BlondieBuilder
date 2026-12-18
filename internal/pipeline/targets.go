package pipeline

import (
	"os"
	"path/filepath"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/workspace"
)

// SourceDir is the folder of a project's engine project that can be read without a job: the registered local
// folder, else the last checkout. It is "" when neither exists (a remote repository nothing has built yet).
func (x *Executor) SourceDir(p model.Project) string {
	if dir, local := workspace.LocalPath(p.Repo); local {
		return filepath.Join(dir, filepath.FromSlash(p.Subdir))
	}
	dir := filepath.Join(x.WorkspaceDir(p), filepath.FromSlash(p.Subdir))
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir
	}
	return ""
}

// Targets lists the targets a project can build: the engine's built-in ones and the builds the project declares
// itself (engine.CustomTargeter), read from SourceDir. A project with no known source folder gets the built-in
// ones only.
func (x *Executor) Targets(p model.Project, e engine.Engine) []engine.TargetInfo {
	return engine.TargetsFor(e, x.SourceDir(p))
}
