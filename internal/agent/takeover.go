package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
)

// Human takeover. A person can take control of a project: agents keep reading it (status, results, logs) but
// everything that changes something is refused until the person releases it. Agents never publish or delete on
// their own: they ask, and the request waits in the dashboard's approvals inbox until a person decides.

// checkControl refuses agent changes to a project a person has taken control of.
func (s *Service) checkControl(p model.Project) error {
	if p.LockedBy == "" {
		return nil
	}
	since := ""
	if p.LockedAt != nil {
		since = " " + ago(time.Since(*p.LockedAt))
	}
	return fmt.Errorf("%s is under human control (taken by %s%s). Read-only tools still work; ask them to release it in the dashboard, or use request_approval", p.Name, p.LockedBy, since)
}

// TakeControl locks a project for a person; with cancelAgentJobs, queued and running agent jobs are cancelled.
func (s *Service) TakeControl(projectID int64, by string, cancelAgentJobs bool) (int, error) {
	if err := s.Store.SetProjectLock(projectID, by); err != nil {
		return 0, err
	}
	s.Store.Audit(by, "take control", projectID, "")
	cancelled := 0
	if cancelAgentJobs {
		jobs, _ := s.Store.ActiveJobs()
		for _, j := range jobs {
			if j.ProjectID == projectID && strings.HasPrefix(j.CreatedBy, "agent:") {
				if s.Queue.Cancel(j.ID) == nil {
					cancelled++
				}
			}
		}
	}
	return cancelled, nil
}

// ReleaseControl unlocks a project for agents again.
func (s *Service) ReleaseControl(projectID int64, by string) error {
	if err := s.Store.SetProjectLock(projectID, ""); err != nil {
		return err
	}
	s.Store.Audit(by, "release control", projectID, "")
	return nil
}

// ApprovalInfo is an approval as agents see it.
type ApprovalInfo struct {
	ID        int64  `json:"id"`
	Project   string `json:"project"`
	Kind      string `json:"kind"`
	Summary   string `json:"summary"`
	State     string `json:"state"`
	DecidedBy string `json:"decidedBy,omitempty"`
	Note      string `json:"note,omitempty"` // the person's answer
	Job       int    `json:"job,omitempty"`  // the publish job an approval started
	URL       string `json:"url"`
	Next      string `json:"next,omitempty"`
}

func (s *Service) approvalInfo(a model.Approval) ApprovalInfo {
	name := ""
	if p, err := s.Store.GetProject(a.ProjectID); err == nil {
		name = p.Name
	}
	info := ApprovalInfo{ID: a.ID, Project: name, Kind: a.Kind, Summary: a.Summary, State: a.State, DecidedBy: a.DecidedBy,
		Note: a.Note, Job: a.JobNumber, URL: strings.TrimRight(s.BaseURL(), "/") + "/approvals"}
	switch {
	case a.State == model.ApprovalPending:
		info.Next = "waiting for a person: call wait_for_approval"
	case a.State == model.ApprovalApproved && a.JobNumber > 0:
		info.Next = "approved and started: wait_for_job for the result"
	}
	return info
}

// PublishBuild asks a person to publish a build to a destination.
func (s *Service) PublishBuild(project string, buildID int64, dest, reason, actor string) (ApprovalInfo, error) {
	p, b, err := s.projectBuild(project, buildID)
	if err != nil {
		return ApprovalInfo{}, err
	}
	if err := s.checkControl(p); err != nil {
		return ApprovalInfo{}, err
	}
	var d model.Destination
	var names []string
	found := false
	for _, x := range p.Config.Publish {
		if !x.Accepts(b.Target, b.Kind) || x.Mode == model.ModeNotify {
			continue
		}
		names = append(names, x.Name)
		if x.ID == dest || strings.EqualFold(x.Name, dest) {
			d, found = x, true
		}
	}
	if !found {
		if len(names) == 0 {
			return ApprovalInfo{}, fmt.Errorf("no destination takes build %d (%s, %s); a person sets destinations under Configure", b.ID, b.Target, b.Kind)
		}
		return ApprovalInfo{}, fmt.Errorf("no destination %q for this build; choose one of: %s", dest, strings.Join(names, ", "))
	}
	return s.ask(p, actor, model.ApprovePublish, fmt.Sprintf("Publish build #%d %s (%s) to %s", b.JobNumber, b.Target, b.Kind, d.Name),
		reason, model.ApprovalPayload{BuildID: b.ID, Dest: d.ID})
}

// DeleteBuild asks a person to delete a kept build.
func (s *Service) DeleteBuild(project string, buildID int64, reason, actor string) (ApprovalInfo, error) {
	p, b, err := s.projectBuild(project, buildID)
	if err != nil {
		return ApprovalInfo{}, err
	}
	if err := s.checkControl(p); err != nil {
		return ApprovalInfo{}, err
	}
	return s.ask(p, actor, model.ApproveDeleteBuild, fmt.Sprintf("Delete build #%d %s (%s), %s", b.JobNumber, b.Target, b.Kind, humanBytes(b.SizeBytes)),
		reason, model.ApprovalPayload{BuildID: b.ID})
}

// RequestApproval asks a person for anything the tools don't cover. It works on a project under human control too:
// asking is how an agent reaches the person who took over.
func (s *Service) RequestApproval(project, summary, reason, actor string) (ApprovalInfo, error) {
	p, err := s.project(project)
	if err != nil {
		return ApprovalInfo{}, err
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return ApprovalInfo{}, errors.New("say what you want approved in summary")
	}
	if len(summary) > 300 {
		summary = summary[:300]
	}
	return s.ask(p, actor, model.ApproveRequest, summary, reason, model.ApprovalPayload{})
}

func (s *Service) ask(p model.Project, actor, kind, summary, reason string, payload model.ApprovalPayload) (ApprovalInfo, error) {
	if len(reason) > 1000 {
		reason = reason[:1000]
	}
	a := model.Approval{ProjectID: p.ID, Kind: kind, Summary: summary, Reason: strings.TrimSpace(reason), Payload: payload, RequestedBy: actor}
	if err := s.Store.CreateApproval(&a); err != nil {
		return ApprovalInfo{}, err
	}
	s.Store.Audit(actor, "request approval", p.ID, summary)
	if s.Exec != nil && s.Exec.Discord != nil {
		go s.Exec.Discord.Send(context.Background(), fmt.Sprintf("✋ **%s** asks: %s%s\n%s/approvals", actor, summary,
			map[bool]string{true: "\n> " + a.Reason, false: ""}[a.Reason != ""], strings.TrimRight(s.BaseURL(), "/")))
	}
	return s.approvalInfo(a), nil
}

// WaitApproval blocks until a person decides (or the timeout passes).
func (s *Service) WaitApproval(ctx context.Context, id int64, timeout time.Duration) (ApprovalInfo, error) {
	deadline := time.Now().Add(timeout)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		a, err := s.Store.GetApproval(id)
		if err != nil {
			return ApprovalInfo{}, fmt.Errorf("no approval request %d", id)
		}
		if a.State != model.ApprovalPending || time.Now().After(deadline) {
			info := s.approvalInfo(a)
			if a.State == model.ApprovalPending {
				info.Next = fmt.Sprintf("still waiting for a person after %ds: call wait_for_approval again, or carry on with other work", int(timeout.Seconds()))
			}
			return info, nil
		}
		select {
		case <-ctx.Done():
			return ApprovalInfo{}, ctx.Err()
		case <-t.C:
		}
	}
}

// Approve carries out a request (people only: no agent tool reaches this).
func (s *Service) Approve(id int64, by, note string) (model.Approval, error) {
	a, err := s.Store.GetApproval(id)
	if err != nil {
		return a, err
	}
	if a.State != model.ApprovalPending {
		return a, store.ErrAlreadyDecided
	}
	var b model.Build
	if a.Kind == model.ApprovePublish || a.Kind == model.ApproveDeleteBuild {
		b, err = s.Store.GetBuild(a.Payload.BuildID)
		if err != nil || b.DeletedAt != nil {
			if a.Kind == model.ApprovePublish {
				return a, errors.New("the build no longer exists")
			}
			b = model.Build{} // nothing left to delete; approving just closes the request
		}
	}
	// Claim the request first, so a second Approve (a double-click, two devices) can't carry it out again.
	if err := s.Store.DecideApproval(id, model.ApprovalApproved, by, note, 0); err != nil {
		return a, err
	}
	undo := func(err error) (model.Approval, error) {
		s.Store.ReopenApproval(id)
		return a, err
	}
	switch a.Kind {
	case model.ApprovePublish:
		j, err := s.Store.CreateJob(a.ProjectID, model.JobPublish, model.JobParams{BuildID: b.ID, Dest: a.Payload.Dest},
			fmt.Sprintf("%s (approved by %s)", a.RequestedBy, by))
		if err != nil {
			return undo(err)
		}
		s.Store.SetApprovalJob(id, j.Number)
		s.Queue.Wake()
	case model.ApproveDeleteBuild:
		if b.ID != 0 {
			if err := os.RemoveAll(b.Path); err != nil {
				return undo(err)
			}
			s.Store.MarkBuildDeleted(b.ID)
		}
	}
	s.Store.Audit(by, "approve", a.ProjectID, a.Summary)
	return s.Store.GetApproval(id)
}

// Reject turns a request down; the note tells the agent why.
func (s *Service) Reject(id int64, by, note string) (model.Approval, error) {
	a, err := s.Store.GetApproval(id)
	if err != nil {
		return a, err
	}
	if err := s.Store.DecideApproval(id, model.ApprovalRejected, by, note, 0); err != nil {
		return a, err
	}
	s.Store.Audit(by, "reject", a.ProjectID, a.Summary)
	return s.Store.GetApproval(id)
}

func (s *Service) projectBuild(project string, buildID int64) (model.Project, model.Build, error) {
	p, err := s.project(project)
	if err != nil {
		return p, model.Build{}, err
	}
	b, err := s.Store.GetBuild(buildID)
	if err != nil || b.ProjectID != p.ID {
		return p, b, fmt.Errorf("%s has no build %d: list_builds shows the ids", p.Name, buildID)
	}
	if b.DeletedAt != nil {
		return p, b, fmt.Errorf("build %d was already deleted", buildID)
	}
	return p, b, nil
}
