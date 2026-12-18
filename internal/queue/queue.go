// Package queue runs queued jobs in lanes. Engine jobs (tests and builds) run one at a time by default, because
// one Unity instance already uses several GB of memory; Settings can allow up to MaxEngineSlots at once.
// Uploads and script tasks have lanes of their own, so a long upload never holds up a build.
//
// Two jobs never work in the same project's workspace at once (a build and a checkout task would fight over the
// clone), and a second engine job only starts while the PC has enough free memory.
package queue

import (
	"context"
	"errors"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

// Runner runs one job to its end (pipeline.Executor).
type Runner interface {
	Run(ctx context.Context, job model.Job)
}

// Settings keys.
const (
	SettingEngineSlots = "queue.engineSlots" // engine jobs at once, 1 to MaxEngineSlots
	SettingMinFreeGB   = "queue.minFreeGB"   // free memory needed before another engine job starts beside one
)

// MaxEngineSlots is the most engine jobs that may run at once.
const MaxEngineSlots = 4

// DefaultMinFreeGB is the free memory a second engine job needs by default: a Unity instance with its
// compilers and package manager peaks at a few GB.
const DefaultMinFreeGB = 4

type lane struct {
	name       string
	types      []model.JobType
	workers    int  // goroutines; the engine lane also checks its slot setting
	engine     bool // counts toward engine slots and the memory gate
	workspaces bool // its jobs use the project's workspace
}

var lanes = []lane{
	{name: "engine", types: []model.JobType{model.JobPipeline}, workers: MaxEngineSlots, engine: true, workspaces: true},
	{name: "publish", types: []model.JobType{model.JobPublish}, workers: 1},
	{name: "task", types: []model.JobType{model.JobTask}, workers: 1, workspaces: true},
}

// Queue dispatches jobs from the store to the runner.
type Queue struct {
	store  *store.Store
	runner Runner
	wakes  []chan struct{} // one per lane, shared by its workers

	// FreeMemory reports the PC's free memory, or 0 when unknown (which skips the memory gate). Tests replace it.
	FreeMemory func() int64

	mu       sync.Mutex
	running  map[int64]context.CancelFunc
	inLane   []int         // jobs running per lane
	busy     map[int64]int // project id -> jobs using its workspace
	paused   bool
	lastWait string // why the engine lane last held a job back, logged once
}

// New returns a queue.
func New(s *store.Store, r Runner) *Queue {
	q := &Queue{store: s, runner: r, running: map[int64]context.CancelFunc{}, busy: map[int64]int{},
		inLane: make([]int, len(lanes))}
	q.FreeMemory = func() int64 { return usage.Latest().FreeMemory }
	for range lanes {
		q.wakes = append(q.wakes, make(chan struct{}, MaxEngineSlots))
	}
	return q
}

// Start runs the workers until ctx ends.
func (q *Queue) Start(ctx context.Context) {
	for i, l := range lanes {
		for range l.workers {
			go q.worker(ctx, i, q.wakes[i])
		}
	}
	go q.cancelWatcher(ctx)
}

// Wake makes workers look for new jobs now.
func (q *Queue) Wake() {
	for _, w := range q.wakes {
		for range cap(w) {
			select {
			case w <- struct{}{}:
			default:
			}
		}
	}
}

// SetPaused stops (or resumes) starting new jobs. Running jobs carry on.
func (q *Queue) SetPaused(p bool) {
	q.mu.Lock()
	q.paused = p
	q.mu.Unlock()
	q.store.SetSetting("queue.paused", map[bool]string{true: "1", false: "0"}[p])
	q.Wake()
}

// Paused reports whether the queue is paused.
func (q *Queue) Paused() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.paused
}

// EngineSlots is how many engine jobs may run at once (the setting, clamped to 1..MaxEngineSlots).
func (q *Queue) EngineSlots() int {
	n, err := strconv.Atoi(q.store.Setting(SettingEngineSlots, "1"))
	if err != nil || n < 1 {
		return 1
	}
	return min(n, MaxEngineSlots)
}

func (q *Queue) minFree() int64 {
	gb, err := strconv.ParseFloat(q.store.Setting(SettingMinFreeGB, strconv.Itoa(DefaultMinFreeGB)), 64)
	if err != nil || gb < 0 {
		gb = DefaultMinFreeGB
	}
	return int64(gb * (1 << 30))
}

// Cancel cancels a queued or running job.
func (q *Queue) Cancel(jobID int64) error {
	if err := q.store.RequestCancel(jobID); err != nil {
		return err
	}
	q.mu.Lock()
	cancel := q.running[jobID]
	q.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (q *Queue) worker(ctx context.Context, li int, wake <-chan struct{}) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		if job, ok := q.claim(li); ok {
			q.runOne(ctx, li, job)
			continue // look for the next job straight away
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		}
	}
}

// claim picks the lane's next job and marks it running, or reports that nothing may start now. Claims are made
// one at a time, so the slot, workspace and memory checks can't race each other.
func (q *Queue) claim(li int) (model.Job, bool) {
	l := lanes[li]
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.paused {
		return model.Job{}, false
	}
	if l.engine {
		if q.inLane[li] >= q.EngineSlots() {
			return model.Job{}, false
		}
		if q.inLane[li] > 0 { // the first engine job always starts; another needs room beside it
			if free, need := q.FreeMemory(), q.minFree(); free > 0 && free < need {
				q.holdBack("only " + gb(free) + " free, " + gb(need) + " needed to start another build beside the running one")
				return model.Job{}, false
			}
		}
	}
	var skip []int64
	if l.workspaces {
		for pid, n := range q.busy {
			if n > 0 {
				skip = append(skip, pid)
			}
		}
	}
	for {
		job, err := q.store.NextQueuedExcept(skip, l.types...)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				log.Printf("queue: %v", err)
			}
			return model.Job{}, false
		}
		if err := q.store.StartJob(job.ID); err != nil {
			if errors.Is(err, store.ErrNotQueued) { // cancelled just now: it is no longer queued, so look again
				continue
			}
			log.Printf("queue: start job %d: %v", job.ID, err)
			return model.Job{}, false
		}
		q.inLane[li]++
		if l.workspaces {
			q.busy[job.ProjectID]++
		}
		q.lastWait = ""
		return job, true
	}
}

func (q *Queue) holdBack(why string) {
	if why != q.lastWait {
		log.Printf("queue: waiting: %s", why)
		q.lastWait = why
	}
}

func gb(n int64) string { return strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64) + " GB" }

func (q *Queue) runOne(ctx context.Context, li int, job model.Job) {
	project, _ := q.store.GetProject(job.ProjectID)
	jobCtx, cancel := context.WithTimeout(ctx, project.Config.Timeout()) // the default when the project can't be read
	q.mu.Lock()
	q.running[job.ID] = cancel
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		delete(q.running, job.ID)
		q.inLane[li]--
		if lanes[li].workspaces {
			if q.busy[job.ProjectID]--; q.busy[job.ProjectID] <= 0 {
				delete(q.busy, job.ProjectID)
			}
		}
		q.mu.Unlock()
		cancel()
		q.Wake() // a slot or a workspace is free again
	}()
	q.runner.Run(jobCtx, job)
}

// cancelWatcher picks up cancel requests made through the store (for example by another process).
func (q *Queue) cancelWatcher(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		q.mu.Lock()
		ids := make([]int64, 0, len(q.running))
		for id := range q.running {
			ids = append(ids, id)
		}
		q.mu.Unlock()
		for _, id := range ids {
			if j, err := q.store.GetJob(id); err == nil && j.CancelRequested {
				q.mu.Lock()
				if c := q.running[id]; c != nil {
					c()
				}
				q.mu.Unlock()
			}
		}
	}
}

// Restore applies the saved paused state at startup.
func (q *Queue) Restore() {
	q.mu.Lock()
	q.paused = q.store.Setting("queue.paused", "0") == "1"
	q.mu.Unlock()
}
