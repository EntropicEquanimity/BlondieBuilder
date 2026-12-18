package proc

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
)

func shell(script string) engine.Command {
	if runtime.GOOS == "windows" {
		return engine.Command{Path: "cmd", Args: []string{"/c", script}}
	}
	return engine.Command{Path: "sh", Args: []string{"-c", script}}
}

func TestRunCapturesOutputAndExitCode(t *testing.T) {
	var log bytes.Buffer
	r := &Runner{Log: &log, Env: []string{"BB_TEST_VALUE=hello42"}}
	script := "echo %BB_TEST_VALUE% && exit 3"
	if runtime.GOOS != "windows" {
		script = "echo $BB_TEST_VALUE; exit 3"
	}
	code, err := r.Run(context.Background(), shell(script))
	if err != nil {
		t.Fatal(err)
	}
	if code != 3 {
		t.Errorf("exit code = %d", code)
	}
	if !strings.Contains(log.String(), "hello42") {
		t.Errorf("log = %q", log.String())
	}
}

func TestCancelKillsTree(t *testing.T) {
	var log bytes.Buffer
	r := &Runner{Log: &log}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	script := "ping -n 30 127.0.0.1 > nul"
	if runtime.GOOS != "windows" {
		script = "sleep 30"
	}
	start := time.Now()
	_, err := r.Run(ctx, shell(script))
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("cancel took %v", time.Since(start))
	}
}

func TestTailFile(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "engine.log")
	var log bytes.Buffer
	r := &Runner{Log: &log}
	script := "echo from-file> \"" + logFile + "\""
	if runtime.GOOS != "windows" {
		script = "echo from-file > '" + logFile + "'"
	}
	cmd := shell(script)
	cmd.TailFile = logFile
	if _, err := r.Run(context.Background(), cmd); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "from-file") {
		t.Errorf("tailed log missing: %q", log.String())
	}
	_ = os.Remove(logFile)
}
