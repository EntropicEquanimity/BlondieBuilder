// Package proc runs the processes a job needs. Every process runs at below-normal priority, its whole process
// tree is killed on cancel, timeout or exit (no Unity instance is ever left running), its output goes to the job's
// masked log, and it makes no sound: engines are asked to skip audio (ENTRO_MUTE=1), and on Windows the audio
// sessions of the tree's processes are muted.
package proc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

// Runner implements engine.Runner.
type Runner struct {
	Log io.Writer
	// Env is added to every process's environment (credentials, BB_* variables).
	Env []string
	// Meter, when set, receives a sample of each process tree's CPU and memory every SampleEvery.
	Meter *usage.Meter
}

// SampleEvery is how often a running process tree is measured.
var SampleEvery = 2 * time.Second

var treeIDs atomic.Uint64

var _ engine.Runner = (*Runner)(nil)

// ErrCancelled is returned when the context ends before the process does.
var ErrCancelled = errors.New("cancelled")

// Run starts cmd, streams its output and waits for it.
func (r *Runner) Run(ctx context.Context, cmd engine.Command) (int, error) {
	fmt.Fprintf(r.Log, "> %s\n", commandLine(cmd))
	if cmd.TailFile != "" {
		_ = os.Remove(cmd.TailFile)
	}
	c := exec.Command(cmd.Path, cmd.Args...)
	c.Dir = cmd.Dir
	// Jobs are silent: Entro skips its audio device with this (and games that respect it do too).
	c.Env = append(append(append(os.Environ(), "ENTRO_MUTE=1"), r.Env...), cmd.Env...)
	c.Stdout = r.Log
	c.Stderr = r.Log
	c.Stdin = nil
	prepare(c)
	if err := c.Start(); err != nil {
		return -1, fmt.Errorf("start %s: %w", cmd.Path, err)
	}
	tree, treeErr := adopt(c)
	watchAudio(tree)
	stopSampling := r.sample(tree)
	if treeErr != nil {
		fmt.Fprintf(r.Log, "warning: could not track child processes: %v\n", treeErr)
	}

	done := make(chan error, 1)
	go func() { done <- c.Wait() }()

	stopTail := make(chan struct{})
	tailDone := make(chan struct{})
	if cmd.TailFile != "" {
		go func() { tail(cmd.TailFile, r.Log, stopTail); close(tailDone) }()
	} else {
		close(tailDone)
	}

	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		kill(c, tree)
		<-done
		err = ErrCancelled
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("timed out")
		}
	}
	stopSampling() // a last sample, so CPU time used right up to the end is counted
	// Exiting normally still ends any children the process left behind.
	unwatchAudio(tree)
	release(tree)
	close(stopTail)
	<-tailDone

	code := -1
	if c.ProcessState != nil {
		code = c.ProcessState.ExitCode()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return code, nil // a non-zero exit is a result, not a runner error
		}
		return code, err
	}
	return code, nil
}

// sample measures tree into r.Meter until the returned function is called, which takes one last sample.
func (r *Runner) sample(t *tree) func() {
	if r.Meter == nil || t == nil {
		return func() {}
	}
	id := treeIDs.Add(1)
	stop, done := make(chan struct{}), make(chan struct{})
	look := func() {
		if s, ok := t.sample(); ok {
			r.Meter.Add(id, s)
		}
	}
	go func() {
		defer close(done)
		tick := time.NewTicker(SampleEvery)
		defer tick.Stop()
		look()
		for {
			select {
			case <-stop:
				look()
				r.Meter.Done(id)
				return
			case <-tick.C:
				look()
			}
		}
	}()
	return func() { close(stop); <-done }
}

// tail copies what a process appends to path until stop closes, then copies the rest.
func tail(path string, out io.Writer, stop <-chan struct{}) {
	var f *os.File
	buf := make([]byte, 32*1024)
	drain := func() {
		if f == nil {
			var err error
			if f, err = os.Open(path); err != nil {
				return
			}
		}
		for {
			n, err := f.Read(buf)
			if n > 0 {
				out.Write(buf[:n])
			}
			if err != nil || n == 0 {
				return
			}
		}
	}
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			drain()
			return
		case <-t.C:
			drain()
		}
	}
}

func commandLine(cmd engine.Command) string {
	parts := []string{quote(cmd.Path)}
	for _, a := range cmd.Args {
		parts = append(parts, quote(a))
	}
	return strings.Join(parts, " ")
}

func quote(s string) string {
	if s == "" || strings.ContainsAny(s, " \t\"") {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return s
}
