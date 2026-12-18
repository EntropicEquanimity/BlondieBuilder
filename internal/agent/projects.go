package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/inspect"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
)

// AddProjectRequest registers a game. Only name and repo are needed: the branch, project folder and engine are
// found by looking inside the repository.
type AddProjectRequest struct {
	Name           string   `json:"name"`
	Repo           string   `json:"repo"`
	Branch         string   `json:"branch,omitempty"`
	Folder         string   `json:"folder,omitempty"`
	Engine         string   `json:"engine,omitempty"`
	Kind           string   `json:"kind,omitempty"`
	Targets        []string `json:"targets,omitempty"`
	Tests          *bool    `json:"tests,omitempty"`
	Suites         []string `json:"suites,omitempty"`
	DotnetSolution string   `json:"dotnetSolution,omitempty"`
	GitCredential  string   `json:"gitCredential,omitempty"`
}

// AddProjectResult is the new project and what was found in the repository.
type AddProjectResult struct {
	Project  ProjectInfo    `json:"project"`
	Found    inspect.Result `json:"found"`
	Warnings []string       `json:"warnings,omitempty"`
	Next     string         `json:"next"`
}

// AddProject inspects the repository and registers the project. It starts nothing.
func (s *Service) AddProject(ctx context.Context, req AddProjectRequest, actor string) (AddProjectResult, error) {
	req.Name, req.Repo = strings.TrimSpace(req.Name), strings.TrimSpace(req.Repo)
	if req.Name == "" || req.Repo == "" {
		return AddProjectResult{}, errors.New("add_project needs a name and a repo (Git URL or local folder)")
	}
	existing, _ := s.Store.ListProjects()
	for _, p := range existing {
		if strings.EqualFold(p.Name, req.Name) {
			return AddProjectResult{}, fmt.Errorf("a project called %s already exists", p.Name)
		}
	}
	token := ""
	if req.GitCredential != "" {
		if s.Vault == nil || !s.Vault.Has(req.GitCredential) {
			return AddProjectResult{}, fmt.Errorf("no credential %s (a person adds credentials on the dashboard)", req.GitCredential)
		}
		token, _ = s.Vault.Value(req.GitCredential)
	}
	found, err := inspect.Repo(ctx, req.Repo, req.Branch, req.Folder, token, pipeline.EngineSettings(s.Store))
	if err != nil && (req.Engine == "" || found.Branch == "") {
		return AddProjectResult{}, err
	}

	engineID := req.Engine
	if engineID == "" {
		engineID = found.Engine
	}
	e, ok := engine.Get(engineID)
	if !ok {
		return AddProjectResult{}, fmt.Errorf("unknown engine %q", engineID)
	}
	folder := strings.Trim(strings.ReplaceAll(req.Folder, "\\", "/"), "/")
	if req.Folder == "" {
		folder = found.Folder
	}
	cfg := pipeline.DefaultConfig(e)
	cfg.GitCredential = req.GitCredential
	if req.Kind != "" {
		if _, ok := engine.LookupKind(engine.BuildKind(req.Kind)); !ok {
			return AddProjectResult{}, fmt.Errorf("unknown kind %q", req.Kind)
		}
		cfg.Build.Kind = engine.BuildKind(req.Kind)
	}
	if len(req.Targets) > 0 {
		valid := map[engine.Target]bool{}
		for _, t := range s.Exec.Targets(model.Project{Repo: req.Repo, Subdir: folder}, e) {
			valid[t.ID] = true
		}
		cfg.Build.Targets = nil
		for _, t := range req.Targets {
			if !valid[engine.Target(t)] {
				return AddProjectResult{}, fmt.Errorf("unknown target %q for %s", t, e.Name())
			}
			cfg.Build.Targets = append(cfg.Build.Targets, engine.Target(t))
		}
	}
	if req.Tests != nil {
		cfg.Test.Enabled = *req.Tests
	}
	if len(req.Suites) > 0 {
		cfg.Test.Suites = req.Suites
	}
	cfg.Test.DotnetSolution = strings.ReplaceAll(req.DotnetSolution, "\\", "/")

	p := model.Project{Name: req.Name, Engine: e.ID(), Repo: req.Repo, Branch: found.Branch, Subdir: folder, Config: cfg}
	if err := s.Store.CreateProject(&p); err != nil {
		return AddProjectResult{}, err
	}
	s.Store.Audit(actor, "create project", p.ID, p.Name)

	res := AddProjectResult{Found: found, Warnings: found.Found.Warnings,
		Next: fmt.Sprintf(`start_build {"project":%q,"wait":true}; the first run imports the project, so it takes longer`, p.Name)}
	if len(found.Others) > 0 && req.Folder == "" {
		res.Warnings = append(res.Warnings, fmt.Sprintf("the repository has more projects (%s); pass folder to pick another", strings.Join(found.Others, ", ")))
	}
	if infos, err := s.Projects(); err == nil {
		for _, info := range infos {
			if info.ID == p.ID {
				res.Project = info
			}
		}
	}
	return res, nil
}
