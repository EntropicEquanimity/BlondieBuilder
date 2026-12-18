package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "bb.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestProjectsJobsAndResults(t *testing.T) {
	s := open(t)
	p := &model.Project{Name: "Game", Engine: "unity", Repo: "https://example.com/g.git", Branch: "main",
		Config: model.Config{KeepBuilds: 5, Test: model.TestConfig{Enabled: true, Suites: []string{"editmode"}}}}
	if err := s.CreateProject(p); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetProject(p.ID)
	if err != nil || got.Config.KeepBuilds != 5 || got.Config.Test.Suites[0] != "editmode" {
		t.Fatalf("project = %+v, %v", got, err)
	}

	j1, _ := s.CreateJob(p.ID, model.JobPipeline, model.JobParams{Kind: "release"}, "human:you")
	j2, _ := s.CreateJob(p.ID, model.JobPublish, model.JobParams{BuildID: 1}, "human:you")
	if j1.Number != 1 || j2.Number != 2 {
		t.Fatalf("numbers = %d, %d", j1.Number, j2.Number)
	}
	next, err := s.NextQueued(model.JobPublish)
	if err != nil || next.ID != j2.ID {
		t.Fatalf("next publish = %+v, %v", next, err)
	}
	if err := s.StartJob(j1.ID); err != nil {
		t.Fatal(err)
	}
	st, _ := s.AddStage(j1.ID, 0, "Checkout")
	s.FinishStage(st, model.Succeeded, "abc123")

	run := &model.TestRun{JobID: j1.ID, ProjectID: p.ID, Suite: "editmode", Passed: 1, Failed: 1}
	if err := s.AddTestRun(run, []model.TestCase{
		{FullName: "A.Pass", Outcome: "passed"}, {FullName: "A.Fail", Outcome: "failed", Message: "boom"},
	}); err != nil {
		t.Fatal(err)
	}
	fails, _ := s.FailedCasesForJob(j1.ID)
	if len(fails) != 1 || fails[0].Message != "boom" || fails[0].JobNumber != 1 {
		t.Fatalf("fails = %+v", fails)
	}

	b := &model.Build{JobID: j1.ID, ProjectID: p.ID, Target: "windows", Kind: "release", Path: "x", AppVersion: "2.2.0"}
	s.AddBuild(b)
	live, _ := s.LiveBuilds(p.ID)
	if len(live) != 1 || live[0].JobNumber != 1 || live[0].AppVersion != "2.2.0" {
		t.Fatalf("builds = %+v", live)
	}
	s.FinishJob(j1.ID, model.Succeeded, "")
	stages, _ := s.StagesForJobs(j1.ID)
	if len(stages[j1.ID]) != 1 || stages[j1.ID][0].Detail != "abc123" {
		t.Fatalf("stages = %+v", stages)
	}

	// Interrupted jobs are failed at startup.
	j3, _ := s.CreateJob(p.ID, model.JobPipeline, model.JobParams{}, "human:you")
	s.StartJob(j3.ID)
	s.FailInterrupted()
	if j, _ := s.GetJob(j3.ID); j.State != model.Failed {
		t.Fatalf("interrupted job state = %s", j.State)
	}
}

func TestStoreBacksVault(t *testing.T) {
	s := open(t)
	v, err := secrets.Open(s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Set("DISCORD_WEBHOOK", secrets.KindWebhook, "alerts", "https://discord.example/hook"); err != nil {
		t.Fatal(err)
	}
	if val, err := v.Value("DISCORD_WEBHOOK"); err != nil || val != "https://discord.example/hook" {
		t.Fatalf("value = %q, %v", val, err)
	}
	list, _ := v.List()
	if len(list) != 1 || list[0].Description != "alerts" || list[0].Kind != secrets.KindWebhook {
		t.Fatalf("list = %+v", list)
	}
}

func TestACancelledJobDoesNotStart(t *testing.T) {
	s := open(t)
	p := model.Project{Name: "G", Engine: "unity", Repo: "x", Branch: "main"}
	if err := s.CreateProject(&p); err != nil {
		t.Fatal(err)
	}
	j, _ := s.CreateJob(p.ID, model.JobPipeline, model.JobParams{}, "you")
	picked, _ := s.NextQueued(model.JobPipeline) // the queue picks it up...
	s.RequestCancel(j.ID)                        // ...and it is cancelled before it starts
	if err := s.StartJob(picked.ID); !errors.Is(err, ErrNotQueued) {
		t.Fatalf("start a cancelled job = %v", err)
	}
	if got, _ := s.GetJob(j.ID); got.State != model.Cancelled {
		t.Fatalf("state = %s", got.State)
	}
}

func TestDatabaseErrorsAreReportedNotHidden(t *testing.T) {
	s := open(t)
	if _, err := s.GetJob(12345); !errors.Is(err, ErrNotFound) || s.Health() != nil {
		t.Fatalf("a missing row is not a database error: %v, health %v", err, s.Health())
	}
	clock := time.Now()
	s.db.health.now = func() time.Time { return clock }
	s.db.DB.Close() // the database can no longer be read
	if list, _ := s.ListProjects(); len(list) != 0 || s.Health() == nil {
		t.Fatalf("a failed read must be reported: health %v", s.Health())
	}
	clock = clock.Add(healthWindow + time.Second)
	if s.Health() != nil {
		t.Fatal("an old error should stop being reported")
	}
}

// newBuild adds a project and job and returns a build for them under dataDir.
func newBuild(t *testing.T, s *Store, path string) *model.Build {
	t.Helper()
	p := &model.Project{Name: "Game", Engine: "unity", Repo: "r", Branch: "main"}
	if err := s.CreateProject(p); err != nil {
		t.Fatal(err)
	}
	j, err := s.CreateJob(p.ID, model.JobPipeline, model.JobParams{}, "human:you")
	if err != nil {
		t.Fatal(err)
	}
	b := &model.Build{JobID: j.ID, ProjectID: p.ID, Target: "webgl", Kind: "release", Path: path}
	if err := s.AddBuild(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBuildPathSurvivesMovingTheDataFolder(t *testing.T) {
	oldDir, newDir := t.TempDir(), t.TempDir()
	s, err := Open(filepath.Join(oldDir, "blondiebuilder.db"))
	if err != nil {
		t.Fatal(err)
	}
	b := newBuild(t, s, filepath.Join(oldDir, "builds", "1", "1", "webgl"))
	if got, _ := s.GetBuild(b.ID); got.Path != b.Path {
		t.Fatalf("path = %q, want %q", got.Path, b.Path)
	}
	if _, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	data, err := os.ReadFile(filepath.Join(oldDir, "blondiebuilder.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "blondiebuilder.db"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	moved, err := Open(filepath.Join(newDir, "blondiebuilder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer moved.Close()
	got, err := moved.GetBuild(b.ID)
	if want := filepath.Join(newDir, "builds", "1", "1", "webgl"); err != nil || got.Path != want {
		t.Fatalf("path = %q (%v), want %q", got.Path, err, want)
	}
}

func TestOldAbsolutePathsAreFixedOnOpen(t *testing.T) {
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "blondiebuilder.db")
	s, err := Open(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	b := newBuild(t, s, "x")
	if _, err := s.db.Exec(`UPDATE builds SET path=? WHERE id=?`, `C:\Old\BlondieBuilder\builds\2\3\webgl`, b.ID); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetBuild(b.ID)
	if want := filepath.Join(dir, "builds", "2", "3", "webgl"); err != nil || got.Path != want {
		t.Fatalf("path = %q (%v), want %q", got.Path, err, want)
	}
}
