package queue

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
)

// holdRunner keeps every job running until the test releases it.
type holdRunner struct {
	mu      sync.Mutex
	running map[int64]chan struct{}
}

func (h *holdRunner) Run(ctx context.Context, j model.Job) {
	done := make(chan struct{})
	h.mu.Lock()
	h.running[j.ID] = done
	h.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
	h.mu.Lock()
	delete(h.running, j.ID)
	h.mu.Unlock()
}

func (h *holdRunner) ids() map[int64]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[int64]bool{}
	for id := range h.running {
		out[id] = true
	}
	return out
}

func (h *holdRunner) release(id int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c, ok := h.running[id]; ok {
		close(c)
	}
}

type fixture struct {
	st     *store.Store
	q      *Queue
	run    *holdRunner
	free   int64
	cancel context.CancelFunc
}

func setup(t *testing.T, slots string) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "bb.db"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{st: st, run: &holdRunner{running: map[int64]chan struct{}{}}, free: 32 << 30}
	f.q = New(st, f.run)
	f.q.FreeMemory = func() int64 { return f.free }
	st.SetSetting(SettingEngineSlots, slots)
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	t.Cleanup(func() { cancel(); time.Sleep(50 * time.Millisecond); st.Close() })
	f.q.Start(ctx)
	return f
}

func (f *fixture) project(t *testing.T, name string) int64 {
	p := model.Project{Name: name, Engine: "unity", Repo: "x", Branch: "main"}
	if err := f.st.CreateProject(&p); err != nil {
		t.Fatal(err)
	}
	return p.ID
}

func (f *fixture) job(t *testing.T, pid int64, typ model.JobType) int64 {
	j, err := f.st.CreateJob(pid, typ, model.JobParams{}, "test")
	if err != nil {
		t.Fatal(err)
	}
	f.q.Wake()
	return j.ID
}

// settle waits until the running set stops changing, then returns it.
func (f *fixture) settle() map[int64]bool {
	last := f.run.ids()
	for i := 0; i < 20; i++ {
		time.Sleep(60 * time.Millisecond)
		now := f.run.ids()
		if len(now) == len(last) {
			same := true
			for id := range now {
				same = same && last[id]
			}
			if same && i > 3 {
				return now
			}
		}
		last = now
	}
	return last
}

func TestOneEngineJobAtATimeByDefault(t *testing.T) {
	f := setup(t, "1")
	a, b := f.project(t, "A"), f.project(t, "B")
	j1, j2 := f.job(t, a, model.JobPipeline), f.job(t, b, model.JobPipeline)
	if got := f.settle(); len(got) != 1 || !got[j1] {
		t.Fatalf("running = %v, want only %d", got, j1)
	}
	f.run.release(j1)
	if got := f.settle(); len(got) != 1 || !got[j2] {
		t.Fatalf("after the first: running = %v, want %d", got, j2)
	}
}

func TestTwoSlotsRunTwoProjectsButNeverOneWorkspaceTwice(t *testing.T) {
	f := setup(t, "2")
	a, b := f.project(t, "A"), f.project(t, "B")
	a1, a2, b1 := f.job(t, a, model.JobPipeline), f.job(t, a, model.JobPipeline), f.job(t, b, model.JobPipeline)
	if got := f.settle(); len(got) != 2 || !got[a1] || !got[b1] || got[a2] {
		t.Fatalf("running = %v, want %d and %d (not %d: same workspace as %d)", got, a1, b1, a2, a1)
	}
	// A script task on project A waits for A's build too: it may check out the same workspace.
	task := f.job(t, a, model.JobTask)
	if got := f.settle(); got[task] {
		t.Fatal("a task ran in a workspace a build was using")
	}
	f.run.release(a1)
	if got := f.settle(); !(got[a2] != got[task]) { // exactly one of them takes A's workspace next
		t.Fatalf("after A's build: running = %v", got)
	}
}

func TestASecondBuildWaitsForFreeMemory(t *testing.T) {
	f := setup(t, "2")
	f.free = 2 << 30 // below the 4 GB default
	a, b := f.project(t, "A"), f.project(t, "B")
	j1, j2 := f.job(t, a, model.JobPipeline), f.job(t, b, model.JobPipeline)
	if got := f.settle(); len(got) != 1 || !got[j1] {
		t.Fatalf("running = %v, want only the first build", got)
	}
	f.free = 8 << 30 // memory freed up
	f.q.Wake()
	if got := f.settle(); len(got) != 2 || !got[j2] {
		t.Fatalf("running = %v, want both once memory is free", got)
	}
}

func TestUploadsDoNotWaitForBuilds(t *testing.T) {
	f := setup(t, "1")
	a := f.project(t, "A")
	build, upload := f.job(t, a, model.JobPipeline), f.job(t, a, model.JobPublish)
	if got := f.settle(); !got[build] || !got[upload] {
		t.Fatalf("running = %v, want the build and the upload together", got)
	}
}
