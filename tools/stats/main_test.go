package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// fixture writes a data folder with one project, five jobs and three approvals.
func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "blondiebuilder.db"))
	must(t, err)
	defer st.Close()
	p := &model.Project{Name: "SecretGame", Engine: "unity", Repo: "https://example.com/g.git", Branch: "main"}
	must(t, st.CreateProject(p))
	x := &pipeline.Executor{Paths: pipeline.Paths{Jobs: filepath.Join(dir, "jobs")}}

	job := func(by string, state model.JobState, logSize int) model.Job {
		j, err := st.CreateJob(p.ID, model.JobPipeline, model.JobParams{}, by)
		must(t, err)
		if state == model.Queued {
			return j
		}
		must(t, st.StartJob(j.ID))
		must(t, st.FinishJob(j.ID, state, ""))
		if logSize > 0 {
			path := x.LogPath(p.ID, j.Number)
			must(t, os.MkdirAll(filepath.Dir(path), 0o755))
			must(t, os.WriteFile(path, bytes.Repeat([]byte("."), logSize), 0o644))
		}
		return j
	}
	job("agent:claude", model.Succeeded, 1000)
	failed := job("automation:nightly", model.Failed, 2_000_000)
	job("you (this PC)", model.Cancelled, 3000)
	job("agent:claude", model.Queued, 0)
	job("auto (job #1)", model.Succeeded, 0) // finished, no log

	run := &model.TestRun{JobID: failed.ID, ProjectID: p.ID, Suite: "editmode", Failed: 10}
	var cases []model.TestCase
	for i := range 10 {
		cases = append(cases, model.TestCase{FullName: fmt.Sprintf("Game.Breaks%d", i), Outcome: "failed", Message: strings.Repeat("boom ", 400)})
	}
	must(t, st.AddTestRun(run, cases))

	ask := func(kind string) int64 {
		a := model.Approval{ProjectID: p.ID, Kind: kind, Summary: "do it", RequestedBy: "agent:claude"}
		must(t, st.CreateApproval(&a))
		return a.ID
	}
	must(t, st.DecideApproval(ask(model.ApprovePublish), model.ApprovalApproved, "you (this PC)", "", 0))
	must(t, st.DecideApproval(ask(model.ApprovePublish), model.ApprovalRejected, "you (this PC)", "", 0))
	ask(model.ApproveRequest)
	return dir
}

func TestCollect(t *testing.T) {
	start := time.Now().Add(-time.Second)
	dir := fixture(t)
	db := filepath.Join(dir, "blondiebuilder.db")
	before, err := os.ReadFile(db)
	must(t, err)

	r, err := collect(dir)
	must(t, err)
	if r.Jobs != 5 || r.Finished() != 4 || len(r.Samples) != 3 || r.Missing != 1 {
		t.Fatalf("jobs %d, finished %d, with log %d, missing %d", r.Jobs, r.Finished(), len(r.Samples), r.Missing)
	}
	if r.Agents != 2 || r.Automations != 1 || r.AutoPublish != 1 || r.People != 1 {
		t.Fatalf("starters = %d, %d, %d, %d", r.Agents, r.Automations, r.AutoPublish, r.People)
	}
	raw := map[model.JobState]int64{}
	for _, s := range r.Samples {
		raw[s.State] = s.Raw
		if s.Digest <= 0 {
			t.Fatalf("empty digest: %+v", s)
		}
		if s.State == model.Failed && s.Digest <= digestLimit {
			t.Fatalf("the failed job's digest should list its failure: %d bytes", s.Digest)
		}
	}
	if raw[model.Succeeded] != 1000 || raw[model.Failed] != 2_000_000 || raw[model.Cancelled] != 3000 {
		t.Fatalf("raw sizes = %v", raw)
	}
	if r.Approvals != (ApprovalCount{Requested: 3, Approved: 1, Rejected: 1, Pending: 1}) ||
		r.ByKind[model.ApprovePublish] != (ApprovalCount{Requested: 2, Approved: 1, Rejected: 1}) ||
		r.ByKind[model.ApproveRequest] != (ApprovalCount{Requested: 1, Pending: 1}) {
		t.Fatalf("approvals = %+v, %+v", r.Approvals, r.ByKind)
	}
	end := time.Now().Add(time.Second)
	for _, at := range []time.Time{r.First, r.Last, r.FirstApproval, r.LastApproval} {
		if at.Before(start) || at.After(end) {
			t.Fatalf("date %v outside %v to %v", at, start, end)
		}
	}

	var out bytes.Buffer
	must(t, r.write(&out))
	for _, want := range []string{dates(r.First, r.Last), "5 total, 4 finished, 3 with a log, 1 with the log missing",
		"| agents | 2 | 40.0% |", "| total | 3 | 1 | 1 | 1 |", "(1536 bytes): 1 of 3."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	for _, private := range []string{"SecretGame", "claude", "nightly", "Game.Breaks", "boom", dir} {
		if strings.Contains(out.String(), private) {
			t.Errorf("output names %q:\n%s", private, out.String())
		}
	}

	after, err := os.ReadFile(db)
	must(t, err)
	if !slices.Equal(before, after) {
		t.Fatal("collect changed the database")
	}
}

func TestEmpty(t *testing.T) {
	dir := t.TempDir()
	if _, err := collect(dir); err == nil {
		t.Fatal("expected an error without a database")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("collect created %v, %v", entries, err)
	}

	st, err := store.Open(filepath.Join(dir, "blondiebuilder.db"))
	must(t, err)
	must(t, st.Close())
	r, err := collect(dir)
	must(t, err)
	var out bytes.Buffer
	must(t, r.write(&out))
	if !strings.Contains(out.String(), "none recorded") || !strings.Contains(out.String(), "| all | 0 | - | - | - |") {
		t.Fatalf("empty store output:\n%s", out.String())
	}
}

func TestFormat(t *testing.T) {
	ten := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	for _, c := range []struct {
		list []int64
		p    float64
		want int64
	}{{ten, 50, 5}, {ten, 90, 9}, {ten, 100, 10}, {ten[:1], 90, 1}, {ten[:3], 50, 2}} {
		if got := percentile(c.list, c.p); got != c.want {
			t.Errorf("percentile(%v, %v) = %d, want %d", c.list, c.p, got, c.want)
		}
	}
	for n, want := range map[int64]string{0: "0 B", 512: "512 B", 1434: "1.4 KB", 10276045: "9.8 MB", 3 << 30: "3.0 GB"} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
