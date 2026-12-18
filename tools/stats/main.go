// Command stats reads a BlondieBuilder data folder, without changing it, and prints aggregate numbers as Markdown:
// how much smaller job digests are than raw logs, who started jobs and what happened to approval requests. It never
// prints project names, paths, errors or actor names.
//
//	go run ./tools/stats [-data DIR]
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/agent"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine/entro"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine/unity"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
)

// digestLimit is the digest size the docs promise to stay under.
const digestLimit = 1536

// Report is what the tool prints.
type Report struct {
	Jobs    int
	First   time.Time // oldest and newest job
	Last    time.Time
	Missing int      // finished jobs without a log
	Samples []Sample // finished jobs with a log

	// Who started the jobs.
	Agents      int
	Automations int
	AutoPublish int // uploads a finished build queued by itself
	People      int

	Approvals     ApprovalCount
	ByKind        map[string]ApprovalCount
	FirstApproval time.Time
	LastApproval  time.Time

	finished int
}

// Sample is one finished job's log and digest sizes in bytes.
type Sample struct {
	State  model.JobState
	Raw    int64
	Digest int64
}

// ApprovalCount counts approval requests by outcome.
type ApprovalCount struct {
	Requested, Approved, Rejected, Pending int
}

func (c *ApprovalCount) add(state string) {
	c.Requested++
	switch state {
	case model.ApprovalApproved:
		c.Approved++
	case model.ApprovalRejected:
		c.Rejected++
	case model.ApprovalPending:
		c.Pending++
	}
}

// Finished is how many jobs have ended.
func (r Report) Finished() int { return r.finished }

var registerEngines = sync.OnceFunc(func() {
	engine.Register(unity.New())
	engine.Register(entro.New())
})

func main() {
	log.SetFlags(0)
	def := ".blondiebuilder"
	if home, err := os.UserHomeDir(); err == nil {
		def = filepath.Join(home, def)
	}
	dataDir := flag.String("data", def, "BlondieBuilder data folder")
	flag.Parse()
	r, err := collect(*dataDir)
	if err != nil {
		log.Fatalf("stats: %v", err)
	}
	if err := r.write(os.Stdout); err != nil {
		log.Fatalf("stats: %v", err)
	}
}

func collect(dataDir string) (Report, error) {
	r := Report{ByKind: map[string]ApprovalCount{}}
	st, err := store.OpenReadOnly(filepath.Join(dataDir, "blondiebuilder.db"))
	if err != nil {
		return r, err
	}
	defer st.Close()
	registerEngines()
	x := &pipeline.Executor{Store: st, Paths: pipeline.Paths{
		Workspaces: filepath.Join(dataDir, "workspaces"),
		Builds:     filepath.Join(dataDir, "builds"),
		Jobs:       filepath.Join(dataDir, "jobs"),
	}}
	svc := &agent.Service{Store: st, Exec: x, BaseURL: func() string {
		if u := st.Setting("dashboard.url", ""); u != "" {
			return u
		}
		return "http://127.0.0.1:7420"
	}}

	projects, err := st.ListProjects()
	if err != nil {
		return r, err
	}
	for _, p := range projects {
		jobs, err := st.ListJobs(p.ID, 1<<30)
		if err != nil {
			return r, err
		}
		for _, j := range jobs {
			r.count(j)
			if !j.State.Done() {
				continue
			}
			r.finished++
			info, err := os.Stat(x.LogPath(p.ID, j.Number))
			if errors.Is(err, fs.ErrNotExist) {
				r.Missing++
				continue
			}
			if err != nil {
				return r, err
			}
			// The same text the get_job tool returns.
			sum, err := svc.Job(strconv.FormatInt(p.ID, 10), j.Number)
			if err != nil {
				return r, err
			}
			b, err := json.Marshal(sum)
			if err != nil {
				return r, err
			}
			r.Samples = append(r.Samples, Sample{State: j.State, Raw: info.Size(), Digest: int64(len(b))})
		}
	}

	approvals, err := st.ListApprovals("", 1<<30)
	if err != nil {
		return r, err
	}
	for _, a := range approvals {
		r.Approvals.add(a.State)
		k := r.ByKind[a.Kind]
		k.add(a.State)
		r.ByKind[a.Kind] = k
		r.FirstApproval, r.LastApproval = widen(r.FirstApproval, r.LastApproval, a.CreatedAt)
	}
	// Store reads that only feed a digest don't return errors; don't report numbers built on a failed one.
	if err := st.Health(); err != nil {
		return r, fmt.Errorf("read database: %w", err)
	}
	return r, nil
}

func (r *Report) count(j model.Job) {
	r.Jobs++
	r.First, r.Last = widen(r.First, r.Last, j.CreatedAt)
	switch {
	case strings.HasPrefix(j.CreatedBy, "agent:"):
		r.Agents++
	case strings.HasPrefix(j.CreatedBy, "automation:"):
		r.Automations++
	case strings.HasPrefix(j.CreatedBy, "auto (job #"):
		r.AutoPublish++
	default:
		r.People++
	}
}

func widen(first, last, t time.Time) (time.Time, time.Time) {
	if first.IsZero() || t.Before(first) {
		first = t
	}
	if t.After(last) {
		last = t
	}
	return first, last
}

func (r Report) write(w io.Writer) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Jobs from %s: %d total, %d finished, %d with a log, %d with the log missing.\n",
		dates(r.First, r.Last), r.Jobs, r.Finished(), len(r.Samples), r.Missing)

	b.WriteString("\n### Digest size vs raw log size\n\n")
	b.WriteString("| Outcome | n | Raw log: min / median / p90 / max | Digest: min / median / p90 / max | Median raw/digest |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")
	groups := []struct {
		name string
		in   func(model.JobState) bool
	}{
		{"all", func(model.JobState) bool { return true }},
		{"succeeded", func(s model.JobState) bool { return s == model.Succeeded }},
		{"failed or unstable", func(s model.JobState) bool { return s == model.Failed || s == model.Unstable }},
		{"cancelled", func(s model.JobState) bool { return s == model.Cancelled }},
	}
	for _, g := range groups {
		var raw, dig []int64
		var ratios []float64
		for _, s := range r.Samples {
			if !g.in(s.State) {
				continue
			}
			raw = append(raw, s.Raw)
			dig = append(dig, s.Digest)
			ratios = append(ratios, float64(s.Raw)/float64(max(s.Digest, 1)))
		}
		ratio := "-"
		if len(ratios) > 0 {
			slices.Sort(ratios)
			ratio = formatRatio(percentile(ratios, 50))
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %s | %s |\n", g.name, len(raw), spread(raw), spread(dig), ratio)
	}
	over := 0
	for _, s := range r.Samples {
		if s.Digest > digestLimit {
			over++
		}
	}
	fmt.Fprintf(&b, "\nDigests over 1.5 KB (%d bytes): %d of %d.\n", digestLimit, over, len(r.Samples))

	b.WriteString("\n### Who started jobs\n\n| Started by | Jobs | Share |\n| --- | --- | --- |\n")
	for _, row := range []struct {
		name string
		n    int
	}{{"agents", r.Agents}, {"automations", r.Automations}, {"auto publishes", r.AutoPublish}, {"people", r.People}} {
		share := "-"
		if r.Jobs > 0 {
			share = fmt.Sprintf("%.1f%%", 100*float64(row.n)/float64(r.Jobs))
		}
		fmt.Fprintf(&b, "| %s | %d | %s |\n", row.name, row.n, share)
	}

	b.WriteString("\n### Approvals\n\n")
	if r.Approvals.Requested == 0 {
		b.WriteString("none recorded\n")
	} else {
		fmt.Fprintf(&b, "Requests from %s.\n\n", dates(r.FirstApproval, r.LastApproval))
		b.WriteString("| Kind | Requested | Approved | Rejected | Pending |\n| --- | --- | --- | --- | --- |\n")
		row := func(name string, c ApprovalCount) {
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d |\n", name, c.Requested, c.Approved, c.Rejected, c.Pending)
		}
		row("total", r.Approvals)
		kinds := make([]string, 0, len(r.ByKind))
		for k := range r.ByKind {
			kinds = append(kinds, k)
		}
		slices.Sort(kinds)
		for _, k := range kinds {
			row(k, r.ByKind[k])
		}
	}

	b.WriteString(`
Notes:
- A deleted project's jobs and approvals are deleted with it, so they are not counted.
- Digests are recomputed with today's code; builds pruned since are no longer listed in them.
- The command line on this PC counts as an agent.
- Automations can be triggered by a person, a schedule or an agent.
- Auto publishes are uploads a finished build queued by itself.
`)
	_, err := io.WriteString(w, b.String())
	return err
}

func dates(first, last time.Time) string {
	if first.IsZero() {
		return "- to -"
	}
	return first.UTC().Format(time.DateOnly) + " to " + last.UTC().Format(time.DateOnly) + " (UTC)"
}

// spread is "min / median / p90 / max" of byte sizes, or "-" for none.
func spread(sizes []int64) string {
	if len(sizes) == 0 {
		return "-"
	}
	slices.Sort(sizes)
	return fmt.Sprintf("%s / %s / %s / %s", formatBytes(sizes[0]), formatBytes(percentile(sizes, 50)),
		formatBytes(percentile(sizes, 90)), formatBytes(sizes[len(sizes)-1]))
}

// percentile is the nearest-rank percentile of a sorted, non-empty list.
func percentile[T any](sorted []T, p float64) T {
	rank := int(math.Ceil(p * float64(len(sorted)) / 100))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

func formatRatio(x float64) string {
	if x < 10 {
		return fmt.Sprintf("%.1fx", x)
	}
	return fmt.Sprintf("%.0fx", x)
}

func formatBytes(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}
