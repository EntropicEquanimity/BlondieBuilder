// Package automation runs build setups and script tasks without anyone pressing a button: on a schedule, every
// few hours, or when new commits land on a project's branch. Automations never pile up: one whose last job is still
// queued or running is skipped until it ends.
package automation

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/workspace"
)

// Scheduler checks automations and starts their jobs.
type Scheduler struct {
	Store *store.Store
	Vault *secrets.Vault
	// Wake tells the queue there is new work.
	Wake func()
	// Now is the clock (tests replace it).
	Now func() time.Time
	// Tick is how often automations are checked.
	Tick time.Duration

	mu       sync.Mutex
	lastPoll map[int64]time.Time // commit triggers: when the branch was last looked at
}

// Start runs the scheduler until ctx ends.
func (s *Scheduler) Start(ctx context.Context) {
	if s.Tick == 0 {
		s.Tick = 20 * time.Second
	}
	go func() {
		t := time.NewTicker(s.Tick)
		defer t.Stop()
		for {
			s.Check(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Check looks at every enabled automation once and starts what is due.
func (s *Scheduler) Check(ctx context.Context) {
	list, err := s.Store.ListAutomations(0)
	if err != nil {
		log.Printf("automations: %v", err)
		return
	}
	now := s.now()
	for _, a := range list {
		if !a.Enabled {
			continue
		}
		switch a.Trigger.Kind {
		case model.TriggerSchedule, model.TriggerInterval:
			if a.NextRunAt == nil {
				if next, ok := NextRun(a.Trigger, now, a.LastRunAt); ok {
					s.Store.SetAutomationNext(a.ID, &next)
				}
				continue
			}
			if now.Before(*a.NextRunAt) {
				continue
			}
			if _, err := s.fire(a, "", now); err != nil && !errors.Is(err, ErrStillRunning) {
				log.Printf("automation %q: %v", a.Name, err)
			}
		case model.TriggerCommits:
			s.checkCommits(ctx, a, now)
		}
	}
}

// ErrStillRunning is returned when an automation's previous job has not ended.
var ErrStillRunning = errors.New("its last job is still queued or running")

// RunNow starts an automation by hand (from the dashboard or an agent).
func (s *Scheduler) RunNow(id int64, actor string) (model.Job, error) {
	a, err := s.Store.GetAutomation(id)
	if err != nil {
		return model.Job{}, err
	}
	s.Store.Audit(actor, "run automation", a.ProjectID, a.Name)
	return s.fire(a, "", s.now())
}

// fire starts the automation's job, unless its last one is still going, and works out its next run.
func (s *Scheduler) fire(a model.Automation, ref string, now time.Time) (model.Job, error) {
	next := (*time.Time)(nil)
	if n, ok := NextRun(a.Trigger, now, &now); ok {
		next = &n
	}
	if a.LastJob > 0 {
		if j, err := s.Store.GetJobByNumber(a.ProjectID, a.LastJob); err == nil && !j.State.Done() {
			s.Store.SetAutomationNext(a.ID, next) // try again at the next slot
			return j, ErrStillRunning
		}
	}
	p, err := s.Store.GetProject(a.ProjectID)
	if err != nil {
		return model.Job{}, err
	}
	typ, params, err := JobFor(a, p)
	if err != nil {
		s.Store.SetAutomationNext(a.ID, next)
		return model.Job{}, err
	}
	if ref != "" {
		params.Ref = ref
	}
	params.Note = "automation: " + a.Name
	j, err := s.Store.CreateJob(p.ID, typ, params, "automation:"+a.Name)
	if err != nil {
		return j, err
	}
	s.Store.RecordAutomationRun(a.ID, j.Number, next)
	s.Store.Audit("automation:"+a.Name, "start "+string(typ), p.ID, fmt.Sprintf("#%d", j.Number))
	if s.Wake != nil {
		s.Wake()
	}
	return j, nil
}

// JobFor turns an automation's action into a job.
func JobFor(a model.Automation, p model.Project) (model.JobType, model.JobParams, error) {
	switch a.Action.Kind {
	case model.ActionScript:
		if a.Action.Task == nil || strings.TrimSpace(a.Action.Task.Script) == "" {
			return "", model.JobParams{}, errors.New("the script is empty")
		}
		t := *a.Action.Task
		if t.Name == "" {
			t.Name = a.Name
		}
		return model.JobTask, model.JobParams{Task: &t}, nil
	default:
		switch a.Action.Setup {
		case "":
			return model.JobPipeline, model.JobParams{}, nil
		case "default":
			if p.Config.DefaultRun == nil {
				return model.JobPipeline, model.JobParams{}, nil // falls back to the project's settings
			}
			return model.JobPipeline, p.Config.DefaultRun.Params, nil
		}
		t, ok := p.Config.Template(a.Action.Setup)
		if !ok {
			return "", model.JobParams{}, fmt.Errorf("its template no longer exists in %s", p.Name)
		}
		return model.JobPipeline, t.Params, nil
	}
}

// checkCommits looks at the branch every few minutes and runs when a new commit appears. The first look only
// remembers the current commit.
func (s *Scheduler) checkCommits(ctx context.Context, a model.Automation, now time.Time) {
	every := time.Duration(a.Trigger.PollMinutes) * time.Minute
	if every < time.Minute {
		every = 5 * time.Minute
	}
	s.mu.Lock()
	if s.lastPoll == nil {
		s.lastPoll = map[int64]time.Time{}
	}
	if last, ok := s.lastPoll[a.ID]; ok && now.Sub(last) < every {
		s.mu.Unlock()
		return
	}
	s.lastPoll[a.ID] = now
	s.mu.Unlock()

	p, err := s.Store.GetProject(a.ProjectID)
	if err != nil {
		return
	}
	commit, err := s.headCommit(ctx, p)
	if err != nil {
		log.Printf("automation %q: watching %s: %v", a.Name, p.Branch, err)
		return
	}
	if commit == a.LastCommit {
		return
	}
	if a.LastCommit == "" {
		s.Store.SetAutomationCommit(a.ID, commit) // first look: remember, don't run
		return
	}
	if _, err := s.fire(a, commit, now); err != nil {
		if errors.Is(err, ErrStillRunning) {
			return // not marked as seen: the next look, after that job ends, builds the newest commit
		}
		log.Printf("automation %q: %v", a.Name, err)
	}
	s.Store.SetAutomationCommit(a.ID, commit)
}

// headCommit asks the remote for the branch's newest commit without touching any clone.
func (s *Scheduler) headCommit(ctx context.Context, p model.Project) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "ls-remote", p.Repo, "refs/heads/"+p.Branch)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if p.Config.GitCredential != "" && s.Vault != nil {
		if token, err := s.Vault.Value(p.Config.GitCredential); err == nil {
			env, _ := workspace.AuthEnv(p.Repo, token)
			cmd.Env = append(cmd.Env, env...)
		}
	}
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return "", fmt.Errorf("branch %s not found", p.Branch)
	}
	return fields[0], nil
}

// NextRun returns when a schedule or interval trigger runs next after now. last is the previous run (or nil).
func NextRun(t model.AutomationTrigger, now time.Time, last *time.Time) (time.Time, bool) {
	switch t.Kind {
	case model.TriggerInterval:
		if t.Hours <= 0 {
			return time.Time{}, false
		}
		base := now
		if last != nil {
			base = *last
		}
		next := base.Add(time.Duration(t.Hours) * time.Hour)
		if next.Before(now) {
			next = now
		}
		return next, true
	case model.TriggerSchedule:
		hh, mm, ok := parseClock(t.Time)
		if !ok {
			return time.Time{}, false
		}
		day := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, now.Location())
		for i := 0; i < 8; i++ {
			c := day.AddDate(0, 0, i)
			if c.After(now) && dayAllowed(t.Days, c.Weekday()) {
				return c, true
			}
		}
	}
	return time.Time{}, false
}

func parseClock(s string) (int, int, bool) {
	var hh, mm int
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d:%d", &hh, &mm); err != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, 0, false
	}
	return hh, mm, true
}

func dayAllowed(days []int, d time.Weekday) bool {
	if len(days) == 0 {
		return true
	}
	for _, x := range days {
		if time.Weekday(x) == d {
			return true
		}
	}
	return false
}

// Describe says in English when an automation runs ("Daily at 03:00", "Every 6 hours", ...).
func Describe(t model.AutomationTrigger) string {
	switch t.Kind {
	case model.TriggerSchedule:
		if len(t.Days) == 0 || len(t.Days) == 7 {
			return "Daily at " + t.Time
		}
		names := []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
		var ds []string
		for _, d := range t.Days {
			if d >= 0 && d < 7 {
				ds = append(ds, names[d])
			}
		}
		return strings.Join(ds, ", ") + " at " + t.Time
	case model.TriggerInterval:
		return fmt.Sprintf("Every %d hours", t.Hours)
	case model.TriggerCommits:
		return "On new commits"
	}
	return "Manual"
}
