package proc

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
)

// Shells a script can run in.
const (
	ShellCmd        = "cmd"        // a batch script (Windows default)
	ShellPowerShell = "powershell" // a PowerShell script
)

// Script writes a script to a temp file in tmpDir and returns the command that runs it in workDir. A batch file
// exits with its last command's code; a PowerShell script also exits with the last native command's code.
func Script(shell, script, workDir, tmpDir string) (engine.Command, error) {
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return engine.Command{}, err
	}
	var rnd [6]byte
	rand.Read(rnd[:])
	base := filepath.Join(tmpDir, "step-"+hex.EncodeToString(rnd[:]))
	if runtime.GOOS != "windows" {
		path := base + ".sh"
		if err := os.WriteFile(path, []byte(script+"\n"), 0o700); err != nil {
			return engine.Command{}, err
		}
		return engine.Command{Path: "sh", Args: []string{path}, Dir: workDir}, nil
	}
	if shell == ShellPowerShell {
		path := base + ".ps1"
		body := "$ErrorActionPreference = 'Stop'\r\n" + script + "\r\nif ($LASTEXITCODE) { exit $LASTEXITCODE }\r\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			return engine.Command{}, err
		}
		return engine.Command{Path: "powershell", Args: []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", path}, Dir: workDir}, nil
	}
	path := base + ".cmd"
	// cmd misreads some LF-only batch files (labels, goto, long lines), and the dashboard saves LF.
	crlf := strings.ReplaceAll(strings.ReplaceAll(script, "\r\n", "\n"), "\n", "\r\n")
	if err := os.WriteFile(path, []byte("@echo off\r\n"+crlf+"\r\n"), 0o600); err != nil {
		return engine.Command{}, err
	}
	return engine.Command{Path: "cmd", Args: []string{"/d", "/c", path}, Dir: workDir}, nil
}
