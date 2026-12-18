package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/automation"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
)

// Automations: build setups and script tasks that run on a schedule, every few hours, on new commits, or by hand.

type automationRow struct {
	model.Automation
	Project model.Project
	Does    string // template name for build actions
}

func (s *Server) automationsPage(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Store.ListAutomations(0)
	projects := map[int64]model.Project{}
	ps, _ := s.Store.ListProjects()
	for _, p := range ps {
		projects[p.ID] = p
	}
	rows := make([]automationRow, 0, len(list))
	for _, a := range list {
		row := automationRow{Automation: a, Project: projects[a.ProjectID]}
		if a.Action.Kind == model.ActionBuild {
			if t, ok := row.Project.Config.Template(a.Action.Setup); ok {
				row.Does = t.Name
			}
		}
		rows = append(rows, row)
	}
	s.render(w, r, "automations", "Automations", "automations", map[string]any{"Rows": rows, "HasProjects": len(ps) > 0})
}

func (s *Server) automationForm(w http.ResponseWriter, r *http.Request) {
	a := model.Automation{Enabled: true, Trigger: model.AutomationTrigger{Kind: model.TriggerSchedule, Time: "03:00", Hours: 6, PollMinutes: 5},
		Action: model.AutomationAction{Kind: model.ActionBuild, Setup: "default", Task: &model.TaskSpec{Checkout: true, Shell: "cmd"}}}
	if id := r.PathValue("aid"); id != "" {
		n, _ := strconv.ParseInt(id, 10, 64)
		got, err := s.Store.GetAutomation(n)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		a = got
		if a.Action.Task == nil {
			a.Action.Task = &model.TaskSpec{Checkout: true, Shell: "cmd"}
		}
	} else if pid, err := strconv.ParseInt(r.URL.Query().Get("project"), 10, 64); err == nil {
		a.ProjectID = pid
	}
	projects, _ := s.Store.ListProjects()
	creds, _ := s.Vault.List()
	s.render(w, r, "automation", "Automation", "automations", map[string]any{
		"A": a, "Projects": projects, "Credentials": creds, "IsNew": a.ID == 0,
		"Days": []struct {
			N    int
			Name string
		}{{1, "Mon"}, {2, "Tue"}, {3, "Wed"}, {4, "Thu"}, {5, "Fri"}, {6, "Sat"}, {0, "Sun"}},
	})
}

func (s *Server) automationSave(w http.ResponseWriter, r *http.Request) {
	if !humanOnly(w, r) {
		return
	}
	r.ParseForm()
	a := model.Automation{Name: strings.TrimSpace(r.FormValue("name")), Enabled: r.FormValue("enabled") == "on"}
	a.ID, _ = strconv.ParseInt(r.FormValue("id"), 10, 64)
	a.ProjectID, _ = strconv.ParseInt(r.FormValue("project"), 10, 64)
	back := "/automations/new"
	if a.ID != 0 {
		back = fmt.Sprintf("/automations/%d", a.ID)
	}
	p, err := s.Store.GetProject(a.ProjectID)
	if err != nil {
		redirectErr(w, r, back, errors.New("pick a project"))
		return
	}
	a.Trigger = model.AutomationTrigger{Kind: r.FormValue("trigger"), Time: strings.TrimSpace(r.FormValue("time")),
		Hours: atoi(r.FormValue("hours"), 6), PollMinutes: atoi(r.FormValue("pollMinutes"), 5)}
	for _, d := range r.Form["days"] {
		if n, err := strconv.Atoi(d); err == nil {
			a.Trigger.Days = append(a.Trigger.Days, n)
		}
	}
	switch a.Trigger.Kind {
	case model.TriggerSchedule:
		if _, ok := automation.NextRun(a.Trigger, s.now(), nil); !ok {
			redirectErr(w, r, back, errors.New("give the time as HH:MM, for example 03:00"))
			return
		}
	case model.TriggerInterval:
		if a.Trigger.Hours < 1 {
			redirectErr(w, r, back, errors.New("run at most once an hour"))
			return
		}
	case model.TriggerCommits, model.TriggerManual:
	default:
		redirectErr(w, r, back, errors.New("pick when it runs"))
		return
	}
	a.Action = model.AutomationAction{Kind: r.FormValue("action")}
	if a.Action.Kind == model.ActionScript {
		a.Action.Task = &model.TaskSpec{Name: strings.TrimSpace(r.FormValue("taskName")), Script: strings.ReplaceAll(r.FormValue("script"), "\r\n", "\n"),
			Shell: r.FormValue("shell"), Credentials: r.Form["credentials"], Checkout: r.FormValue("checkout") == "on"}
		if strings.TrimSpace(a.Action.Task.Script) == "" {
			redirectErr(w, r, back, errors.New("the script is empty"))
			return
		}
	} else {
		a.Action.Kind = model.ActionBuild
		a.Action.Setup = r.FormValue("setup")
		if a.Action.Setup != "" && a.Action.Setup != "default" {
			if _, ok := p.Config.Template(a.Action.Setup); !ok {
				redirectErr(w, r, back, fmt.Errorf("that template is not one of %s's", p.Name))
				return
			}
		}
	}
	if a.Name == "" && a.Action.Task != nil && a.Action.Task.Name != "" {
		a.Name = a.Action.Task.Name
	}
	if a.Name == "" {
		a.Name = automation.Describe(a.Trigger) + " · " + p.Name
	}
	if err := s.Store.SaveAutomation(&a); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.Store.Audit(actor(r), "save automation", p.ID, a.Name)
	redirect(w, r, "/automations", "Automation saved")
}

func (s *Server) automationID(w http.ResponseWriter, r *http.Request) (model.Automation, bool) {
	if !humanOnly(w, r) {
		return model.Automation{}, false
	}
	id, _ := strconv.ParseInt(r.PathValue("aid"), 10, 64)
	a, err := s.Store.GetAutomation(id)
	if err != nil {
		http.NotFound(w, r)
		return a, false
	}
	return a, true
}

func (s *Server) automationDelete(w http.ResponseWriter, r *http.Request) {
	a, ok := s.automationID(w, r)
	if !ok {
		return
	}
	s.Store.DeleteAutomation(a.ID)
	s.Store.Audit(actor(r), "delete automation", a.ProjectID, a.Name)
	redirect(w, r, "/automations", "Automation deleted")
}

func (s *Server) automationToggle(w http.ResponseWriter, r *http.Request) {
	a, ok := s.automationID(w, r)
	if !ok {
		return
	}
	s.Store.SetAutomationEnabled(a.ID, !a.Enabled)
	s.Store.Audit(actor(r), map[bool]string{true: "pause automation", false: "resume automation"}[a.Enabled], a.ProjectID, a.Name)
	redirect(w, r, "/automations", "")
}

func (s *Server) automationRun(w http.ResponseWriter, r *http.Request) {
	a, ok := s.automationID(w, r)
	if !ok {
		return
	}
	j, err := s.Scheduler.RunNow(a.ID, actor(r))
	if errors.Is(err, automation.ErrStillRunning) {
		redirect(w, r, fmt.Sprintf("/projects/%d/jobs/%d", a.ProjectID, j.Number), "Still running from last time")
		return
	}
	if err != nil {
		redirectErr(w, r, "/automations", err)
		return
	}
	redirect(w, r, fmt.Sprintf("/projects/%d/jobs/%d", a.ProjectID, j.Number), "")
}
