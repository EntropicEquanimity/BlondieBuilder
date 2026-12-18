//go:build windows

package unity

import (
	"os"
	"strings"
	"testing"
)

func TestListProcessesSeesThisOne(t *testing.T) {
	procs, err := osListProcesses()
	if err != nil {
		t.Fatal(err)
	}
	pid := uint32(os.Getpid())
	for _, p := range procs {
		if p.PID != pid {
			continue
		}
		if p.PPID != uint32(os.Getppid()) {
			t.Errorf("parent %d, want %d", p.PPID, os.Getppid())
		}
		if !strings.Contains(p.Exe, `\`) {
			t.Errorf("exe %q is not a full path", p.Exe)
		}
		if !strings.Contains(p.Cmd, "-test.") {
			t.Errorf("command line %q lacks the test flags", p.Cmd)
		}
		if p.Started.IsZero() {
			t.Error("no start time")
		}
		return
	}
	t.Fatalf("this process (%d) is not in the list of %d", pid, len(procs))
}
