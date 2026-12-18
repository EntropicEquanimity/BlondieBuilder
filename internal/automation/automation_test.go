package automation

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
)

func TestNextRun(t *testing.T) {
	loc := time.Local
	wed := time.Date(2026, 12, 2, 10, 0, 0, 0, loc) // a Wednesday
	daily := model.AutomationTrigger{Kind: model.TriggerSchedule, Time: "03:00"}
	if n, _ := NextRun(daily, wed, nil); !n.Equal(time.Date(2026, 12, 3, 3, 0, 0, 0, loc)) {
		t.Fatalf("daily = %v", n)
	}
	later := model.AutomationTrigger{Kind: model.TriggerSchedule, Time: "22:30"}
	if n, _ := NextRun(later, wed, nil); !n.Equal(time.Date(2026, 12, 2, 22, 30, 0, 0, loc)) {
		t.Fatalf("today = %v", n)
	}
	weekdays := model.AutomationTrigger{Kind: model.TriggerSchedule, Time: "09:00", Days: []int{1}} // Mondays
	if n, _ := NextRun(weekdays, wed, nil); n.Weekday() != time.Monday || n.Day() != 7 {
		t.Fatalf("monday = %v", n)
	}
	every := model.AutomationTrigger{Kind: model.TriggerInterval, Hours: 6}
	last := wed.Add(-2 * time.Hour)
	if n, _ := NextRun(every, wed, &last); !n.Equal(wed.Add(4 * time.Hour)) {
		t.Fatalf("interval = %v", n)
	}
	if _, ok := NextRun(model.AutomationTrigger{Kind: model.TriggerSchedule, Time: "25:00"}, wed, nil); ok {
		t.Fatal("bad clock accepted")
	}
	if Describe(weekdays) != "Mon at 09:00" || Describe(every) != "Every 6 hours" {
		t.Fatal("describe")
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

func TestSchedulesCommitsAndNoPileUp(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	os.MkdirAll(repo, 0o755)
	os.WriteFile(filepath.Join(repo, "a.txt"), []byte("1"), 0o644)
	git(t, repo, "init", "-b", "main")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-m", "one")

	st, err := store.Open(filepath.Join(root, "bb.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := model.Project{Name: "G", Engine: "unity", Repo: repo, Branch: "main", Config: model.Config{
		Templates: []model.RunTemplate{{ID: "t1", Name: "Nightly", Params: model.JobParams{Kind: "release"}}}}}
	st.CreateProject(&p)

	clock := time.Date(2026, 12, 2, 2, 0, 0, 0, time.Local)
	s := &Scheduler{Store: st, Now: func() time.Time { return clock }}
	nightly := model.Automation{ProjectID: p.ID, Name: "Nightly release", Enabled: true,
		Trigger: model.AutomationTrigger{Kind: model.TriggerSchedule, Time: "03:00"},
		Action:  model.AutomationAction{Kind: model.ActionBuild, Setup: "t1"}}
	onPush := model.Automation{ProjectID: p.ID, Name: "On push", Enabled: true,
		Trigger: model.AutomationTrigger{Kind: model.TriggerCommits, PollMinutes: 1},
		Action:  model.AutomationAction{Kind: model.ActionScript, Task: &model.TaskSpec{Script: "echo hi"}}}
	st.SaveAutomation(&nightly)
	st.SaveAutomation(&onPush)
	ctx := context.Background()

	s.Check(ctx) // schedules the nightly run, remembers the current commit
	if jobs, _ := st.ListJobs(p.ID, 10); len(jobs) != 0 {
		t.Fatalf("nothing should run yet: %d jobs", len(jobs))
	}
	a, _ := st.GetAutomation(nightly.ID)
	if a.NextRunAt == nil || a.NextRunAt.Hour() != 3 {
		t.Fatalf("next run = %v", a.NextRunAt)
	}

	clock = clock.Add(90 * time.Minute) // 03:30: the nightly is due
	s.Check(ctx)
	jobs, _ := st.ListJobs(p.ID, 10)
	if len(jobs) != 1 || jobs[0].Params.Kind != "release" || jobs[0].CreatedBy != "automation:Nightly release" {
		t.Fatalf("nightly = %+v", jobs)
	}

	// A new commit starts the push automation, on that commit.
	os.WriteFile(filepath.Join(repo, "a.txt"), []byte("2"), 0o644)
	git(t, repo, "commit", "-am", "two")
	clock = clock.Add(2 * time.Minute)
	s.Check(ctx)
	jobs, _ = st.ListJobs(p.ID, 10)
	if len(jobs) != 2 || jobs[0].Type != model.JobTask || len(jobs[0].Params.Ref) != 40 {
		t.Fatalf("on push = %+v", jobs[0])
	}

	// No pile-up: running it again while its job is still queued is refused.
	if _, err := s.RunNow(onPush.ID, "you"); err != ErrStillRunning {
		t.Fatalf("run while queued = %v", err)
	}
	st.FinishJob(jobs[0].ID, model.Succeeded, "")
	if j, err := s.RunNow(onPush.ID, "you"); err != nil || j.Type != model.JobTask {
		t.Fatalf("run now = %+v, %v", j, err)
	}

	// A commit pushed while its job is still running is built once that job ends, not skipped.
	latest, _ := st.ListJobs(p.ID, 1)
	os.WriteFile(filepath.Join(repo, "a.txt"), []byte("3"), 0o644)
	git(t, repo, "commit", "-am", "three")
	clock = clock.Add(2 * time.Minute)
	s.Check(ctx)
	if now, _ := st.ListJobs(p.ID, 1); now[0].ID != latest[0].ID {
		t.Fatal("started a second job while the first was still queued")
	}
	st.FinishJob(latest[0].ID, model.Succeeded, "")
	clock = clock.Add(2 * time.Minute)
	s.Check(ctx)
	head := strings.TrimSpace(gitOut(t, repo, "rev-parse", "HEAD"))
	if now, _ := st.ListJobs(p.ID, 1); now[0].ID == latest[0].ID || now[0].Params.Ref != head {
		t.Fatalf("commit three was skipped: %+v", now[0])
	}

	// A disabled automation does nothing.
	st.SetAutomationEnabled(nightly.ID, false)
	clock = clock.Add(48 * time.Hour)
	before, _ := st.ListJobs(p.ID, 50)
	s.Check(ctx)
	after, _ := st.ListJobs(p.ID, 50)
	if len(after) != len(before) {
		t.Fatal("a disabled automation ran")
	}
}
