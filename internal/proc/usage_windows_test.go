//go:build windows

package proc

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

func TestRunnerMeasuresTheProcessTree(t *testing.T) {
	old := SampleEvery
	SampleEvery = 200 * time.Millisecond
	defer func() { SampleEvery = old }()
	m := usage.NewMeter()
	r := &Runner{Log: io.Discard, Meter: m}
	// A child process that keeps a core busy for about 1.5 seconds and holds some memory.
	script := `$a = New-Object byte[] 50MB; $end = (Get-Date).AddMilliseconds(1500); while ((Get-Date) -lt $end) { $a[0]++ }`
	if code, err := r.Run(context.Background(), engine.Command{Path: "powershell", Args: []string{"-NoProfile", "-Command", script}}); err != nil || code != 0 {
		t.Fatalf("run = %d, %v", code, err)
	}
	s := m.Summary()
	t.Logf("job CPU %v, peak %d MB, top %s %d MB CPU %v", s.CPU, s.PeakMemory>>20, s.Top[0].Name, s.Top[0].Memory>>20, s.Top[0].CPU)
	// Below-normal priority on a busy PC gets less than a full core, so only ask for clearly measured CPU,
	// and that the job's total covers what its main process used.
	if s.CPU < 100*time.Millisecond || s.CPU < s.Top[0].CPU {
		t.Fatalf("CPU = %v (process %v)", s.CPU, s.Top[0].CPU)
	}
	if s.PeakMemory < 50<<20 || len(s.Top) == 0 || !strings.EqualFold(s.Top[0].Name, "powershell.exe") {
		t.Fatalf("peak %d MB, top %+v", s.PeakMemory>>20, s.Top)
	}
	if now, total := m.Now(); len(now) != 0 || total != 0 {
		t.Fatalf("a finished tree still counts as running: %+v", now)
	}
}
