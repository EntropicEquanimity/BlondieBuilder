// Package usage measures what jobs cost the PC: CPU time and memory, per process. The process runner samples
// each process tree it starts (on Windows, the job object that holds it), a Meter adds the samples up for one
// stage, and System reports the whole PC, so the dashboard and agents can see what is using memory and CPU.
package usage

import (
	"sort"
	"strconv"
	"sync"
	"time"
)

// Proc is one process at a moment.
type Proc struct {
	PID    int           `json:"pid"`
	Name   string        `json:"name"`
	Memory int64         `json:"memory"` // working set, bytes
	CPU    time.Duration `json:"cpu"`    // CPU time used since the process started
}

// Sample is one look at a process tree.
type Sample struct {
	At        time.Time
	CPU       time.Duration // CPU time used by every process the tree has held, exited ones included
	Memory    int64         // working sets of the processes alive now, added up
	Processes []Proc
}

// Summary is what a stage (or anything else a Meter watched) cost.
type Summary struct {
	CPU        time.Duration `json:"cpu"`
	PeakMemory int64         `json:"peakMemory"` // the highest total working set seen
	Top        []Proc        `json:"top"`        // the processes with the highest memory, each at its peak
}

// TopProcesses is how many processes a Summary keeps.
const TopProcesses = 8

// Meter adds up samples from one or more process trees. It is safe for concurrent use.
type Meter struct {
	mu      sync.Mutex
	cpu     time.Duration
	lastCPU map[uint64]time.Duration // per tree: the CPU total already counted
	live    map[uint64]Sample        // per tree: its latest sample, while it runs
	peak    int64
	procs   map[string]Proc // by name+pid: the process at its peak memory, with its highest CPU
}

// NewMeter returns an empty meter.
func NewMeter() *Meter {
	m := &Meter{}
	m.Reset()
	return m
}

// Reset starts a new measurement (a new stage). Trees still running keep reporting into it.
func (m *Meter) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cpu, m.peak = 0, 0
	m.procs = map[string]Proc{}
	if m.lastCPU == nil {
		m.lastCPU = map[uint64]time.Duration{}
	}
	if m.live == nil {
		m.live = map[uint64]Sample{}
	}
}

// Add records a sample of tree. CPU totals are cumulative per tree, so only the growth since its last sample
// is counted.
func (m *Meter) Add(tree uint64, s Sample) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d := s.CPU - m.lastCPU[tree]; d > 0 {
		m.cpu += d
	}
	m.lastCPU[tree] = s.CPU
	m.live[tree] = s
	var total int64
	for _, l := range m.live {
		total += l.Memory
	}
	m.peak = max(m.peak, total)
	for _, p := range s.Processes {
		key := p.Name + "#" + strconv.Itoa(p.PID)
		old, ok := m.procs[key]
		if !ok || p.Memory > old.Memory {
			old.PID, old.Name, old.Memory = p.PID, p.Name, p.Memory
		}
		old.CPU = max(old.CPU, p.CPU)
		m.procs[key] = old
	}
}

// Done says a tree has ended: it no longer counts toward the memory in use now.
func (m *Meter) Done(tree uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.live, tree)
	delete(m.lastCPU, tree)
}

// Summary is what was measured since the last Reset.
func (m *Meter) Summary() Summary {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Summary{CPU: m.cpu, PeakMemory: m.peak}
	for _, p := range m.procs {
		s.Top = append(s.Top, p)
	}
	sort.Slice(s.Top, func(i, j int) bool { return s.Top[i].Memory > s.Top[j].Memory })
	if len(s.Top) > TopProcesses {
		s.Top = s.Top[:TopProcesses]
	}
	return s
}

// Now is every process the meter's trees hold at the moment, largest first, and their total memory.
func (m *Meter) Now() ([]Proc, int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Proc
	var total int64
	for _, s := range m.live {
		out = append(out, s.Processes...)
		total += s.Memory
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Memory > out[j].Memory })
	return out, total
}

// SystemInfo is the whole PC at a moment.
type SystemInfo struct {
	TotalMemory int64   `json:"totalMemory"`
	FreeMemory  int64   `json:"freeMemory"`
	CPUPercent  float64 `json:"cpuPercent"` // all cores together, since the previous call (0 on the first)
	Cores       int     `json:"cores"`
	SelfMemory  int64   `json:"selfMemory"` // BlondieBuilder's own working set
}

// The PC is sampled every two seconds by one goroutine, started on first use, so CPU load is measured over a
// steady interval however many pages and agents ask.
var (
	monitorOnce sync.Once
	monitorMu   sync.Mutex
	monitorLast SystemInfo
)

// Latest is the PC's memory and CPU load, at most two seconds old.
func Latest() SystemInfo {
	monitorOnce.Do(func() {
		first := System() // sets the CPU baseline; its memory figures are already good
		monitorMu.Lock()
		monitorLast = first
		monitorMu.Unlock()
		go func() {
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			for range t.C {
				s := System()
				monitorMu.Lock()
				monitorLast = s
				monitorMu.Unlock()
			}
		}()
	})
	monitorMu.Lock()
	defer monitorMu.Unlock()
	return monitorLast
}
