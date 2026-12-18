//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestShortcutOpensTheDashboard(t *testing.T) {
	dir := t.TempDir()
	exe := `C:\Tools\BlondieBuilder\bin\blondiebuilder.exe`
	lnk, err := createShortcutIn(dir, exe, "127.0.0.1:7420", `C:\Data\BlondieBuilder`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lnk); err != nil || filepath.Base(lnk) != "BlondieBuilder.lnk" {
		t.Fatalf("shortcut %s: %v", lnk, err)
	}
	// Read it back the way Windows does.
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		`$s = (New-Object -ComObject WScript.Shell).CreateShortcut($env:LNK); "$($s.TargetPath)|$($s.Arguments)|$($s.IconLocation)|$($s.WindowStyle)"`)
	cmd.Env = append(os.Environ(), "LNK="+lnk)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(string(out))
	want := exe + `|-addr 127.0.0.1:7420 -data "C:\Data\BlondieBuilder" open|` + exe + ",0|7"
	if got != want {
		t.Fatalf("shortcut =\n%s\nwant\n%s", got, want)
	}
}
