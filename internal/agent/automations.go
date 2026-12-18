package agent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/automation"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
)

// AutomationInfo is an automation as agents see it.
type AutomationInfo struct {
	ID      int64  `json:"id"`
	Project string `json:"project"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	When    string `json:"when"`
	Does    string `json:"does"`
	LastJob int    `json:"lastJob,omitempty"`
	LastRun string `json:"lastRun,omitempty"`
	NextRun string `json:"nextRun,omitempty"`
}

// ListAutomations lists automations, for one project or all.
func (s *Service) ListAutomations(project string) ([]AutomationInfo, error) {
	var pid int64
	if project != "" {
		p, err := s.project(project)
		if err != nil {
			return nil, err
		}
		pid = p.ID
	}
	list, err := s.Store.ListAutomations(pid)
	if err != nil {
		return nil, err
	}
	names := map[int64]model.Project{}
	ps, _ := s.Store.ListProjects()
	for _, p := range ps {
		names[p.ID] = p
	}
	out := make([]AutomationInfo, 0, len(list))
	for _, a := range list {
		info := AutomationInfo{ID: a.ID, Project: names[a.ProjectID].Name, Name: a.Name, Enabled: a.Enabled,
			When: automation.Describe(a.Trigger), Does: describeAction(a, names[a.ProjectID]), LastJob: a.LastJob}
		if a.LastRunAt != nil {
			info.LastRun = a.LastRunAt.Format("2006-01-02 15:04")
		}
		if a.NextRunAt != nil && a.Enabled {
			info.NextRun = a.NextRunAt.Format("2006-01-02 15:04")
		}
		out = append(out, info)
	}
	return out, nil
}

func describeAction(a model.Automation, p model.Project) string {
	if a.Action.Kind == model.ActionScript {
		return "script task"
	}
	switch a.Action.Setup {
	case "":
		return "build with project settings"
	case "default":
		return "build with the build default"
	}
	if t, ok := p.Config.Template(a.Action.Setup); ok {
		return "build with template " + t.Name
	}
	return "build (missing template)"
}

// RunAutomation starts an automation now. It respects takeover: an automation on a project a person controls is
// refused for agents.
func (s *Service) RunAutomation(ref string, actor string) (JobSummary, error) {
	if s.Scheduler == nil {
		return JobSummary{}, errors.New("automations are not available")
	}
	list, err := s.Store.ListAutomations(0)
	if err != nil {
		return JobSummary{}, err
	}
	var names []string
	for _, a := range list {
		if fmt.Sprint(a.ID) == ref || strings.EqualFold(a.Name, ref) {
			p, err := s.Store.GetProject(a.ProjectID)
			if err != nil {
				return JobSummary{}, err
			}
			if err := s.checkControl(p); err != nil {
				return JobSummary{}, err
			}
			j, err := s.Scheduler.RunNow(a.ID, actor)
			if err != nil && !errors.Is(err, automation.ErrStillRunning) {
				return JobSummary{}, err
			}
			sum, err2 := s.Job(p.Name, j.Number)
			if errors.Is(err, automation.ErrStillRunning) {
				sum.Next = "not started: its last job is still running; wait_for_job on it"
			} else {
				sum.Next = "started: call wait_for_job for the result"
			}
			return sum, err2
		}
		names = append(names, a.Name)
	}
	return JobSummary{}, fmt.Errorf("no automation %q; automations: %s", ref, strings.Join(names, ", "))
}
