package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
)

// Human takeover: take control of a project (agents become read-only) and decide agents' approval requests.

// humanOnly accepts only form posts a browser made from this dashboard. Agents talk to /mcp; an agent on this PC
// that sent the dashboard's own requests would have to forge browser headers. It is a guard rail for agents that
// follow the rules, not a security boundary against code running as you.
func humanOnly(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
		http.Error(w, "only a person in the dashboard can do this (agents: use request_approval)", http.StatusForbidden)
		return false
	}
	return true
}

func (s *Server) takeControl(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok || !humanOnly(w, r) {
		return
	}
	n, err := s.Agents.TakeControl(p.ID, actor(r), r.FormValue("cancelAgentJobs") == "on")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	msg := "You have control: agents are read-only on this project"
	if n > 0 {
		msg = fmt.Sprintf("%s (cancelled %d agent jobs)", msg, n)
	}
	redirect(w, r, fmt.Sprintf("/projects/%d", p.ID), msg)
}

func (s *Server) releaseControl(w http.ResponseWriter, r *http.Request) {
	p, _, ok := s.loadProject(w, r)
	if !ok || !humanOnly(w, r) {
		return
	}
	if err := s.Agents.ReleaseControl(p.ID, actor(r)); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	redirect(w, r, fmt.Sprintf("/projects/%d", p.ID), "Released: agents can work on this project again")
}

type approvalRow struct {
	model.Approval
	Project string
	Build   *model.Build
}

func (s *Server) approvalsPage(w http.ResponseWriter, r *http.Request) {
	names := s.projectNames()
	rows := func(state string, limit int) []approvalRow {
		list, _ := s.Store.ListApprovals(state, limit)
		out := make([]approvalRow, 0, len(list))
		for _, a := range list {
			row := approvalRow{Approval: a, Project: names[a.ProjectID]}
			if a.Payload.BuildID != 0 {
				if b, err := s.Store.GetBuild(a.Payload.BuildID); err == nil {
					row.Build = &b
				}
			}
			out = append(out, row)
		}
		return out
	}
	var history []approvalRow
	for _, a := range rows("", 60) {
		if a.State != model.ApprovalPending {
			history = append(history, a)
		}
	}
	s.render(w, r, "approvals", "Approvals", "approvals", map[string]any{"Pending": rows(model.ApprovalPending, 200), "History": history})
}

func (s *Server) decide(w http.ResponseWriter, r *http.Request, approve bool) {
	if !humanOnly(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("aid"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	note := strings.TrimSpace(r.FormValue("note"))
	var a model.Approval
	if approve {
		a, err = s.Agents.Approve(id, actor(r), note)
	} else {
		a, err = s.Agents.Reject(id, actor(r), note)
	}
	if err != nil {
		redirectErr(w, r, "/approvals", err)
		return
	}
	if approve && a.JobNumber > 0 {
		redirect(w, r, fmt.Sprintf("/projects/%d/jobs/%d", a.ProjectID, a.JobNumber), "Approved")
		return
	}
	redirect(w, r, "/approvals", map[bool]string{true: "Approved", false: "Rejected"}[approve])
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request) { s.decide(w, r, true) }
func (s *Server) reject(w http.ResponseWriter, r *http.Request)  { s.decide(w, r, false) }
