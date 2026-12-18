//go:build !windows

package proc

import (
	"os/exec"
	"syscall"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

type tree struct{ pgid int }

func prepare(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func adopt(c *exec.Cmd) (*tree, error) {
	syscall.Setpriority(syscall.PRIO_PROCESS, c.Process.Pid, 10)
	return &tree{pgid: c.Process.Pid}, nil
}

func kill(c *exec.Cmd, t *tree) {
	if t != nil {
		syscall.Kill(-t.pgid, syscall.SIGKILL)
		return
	}
	c.Process.Kill()
}

// sample is Windows-only for now: elsewhere nothing is measured.
func (t *tree) sample() (usage.Sample, bool) { return usage.Sample{}, false }

func release(t *tree) {
	if t != nil && t.pgid > 0 {
		syscall.Kill(-t.pgid, syscall.SIGKILL)
		t.pgid = 0
	}
}

// Muting job audio is Windows-only for now (Core Audio sessions); ENTRO_MUTE still applies everywhere.
func watchAudio(*tree)   {}
func unwatchAudio(*tree) {}
