//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// install starts BlondieBuilder at sign-in under the current user, through the per-user Run key. It runs as you
// (not as a Windows service) so Unity uses your licence and Git uses your credentials.
func install(addr, dataDir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue("BlondieBuilder", fmt.Sprintf(`"%s" -background -addr %s -data "%s"`, exe, addr, dataDir))
}

func uninstall() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue("BlondieBuilder"); err != nil && err != registry.ErrNotExist {
		return err
	}
	return nil
}

// startDetached starts another copy of BlondieBuilder with these arguments, independent of this one.
func startDetached(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW | windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
		HideWindow:    true,
	}
	return cmd.Start()
}

// hideConsole detaches from the console window when started in the background.
func hideConsole() {
	syscall.NewLazyDLL("kernel32.dll").NewProc("FreeConsole").Call()
}

const shortcutName = "BlondieBuilder.lnk"

func desktopDir() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_Desktop, 0) // follows OneDrive and other redirected desktops
}

// createShortcut puts a BlondieBuilder shortcut on the desktop that opens the dashboard (starting it if needed).
// Windows makes .lnk files through the WScript.Shell COM object, reached here through PowerShell.
func createShortcut(addr, dataDir string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	desk, err := desktopDir()
	if err != nil {
		return "", err
	}
	return createShortcutIn(desk, exe, addr, dataDir)
}

// createShortcutIn writes the shortcut into dir, pointing at exe.
func createShortcutIn(dir, exe, addr, dataDir string) (string, error) {
	lnk := filepath.Join(dir, shortcutName)
	script := `$s = (New-Object -ComObject WScript.Shell).CreateShortcut($env:BB_LNK); ` +
		`$s.TargetPath = $env:BB_EXE; $s.Arguments = $env:BB_ARGS; $s.WorkingDirectory = $env:BB_DIR; ` +
		`$s.IconLocation = $env:BB_EXE + ',0'; $s.Description = 'Open the BlondieBuilder dashboard'; $s.WindowStyle = 7; $s.Save()`
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.Env = append(os.Environ(), "BB_LNK="+lnk, "BB_EXE="+exe, "BB_DIR="+filepath.Dir(exe),
		fmt.Sprintf(`BB_ARGS=-addr %s -data "%s" open`, addr, dataDir))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%v: %s", err, out)
	}
	return lnk, nil
}

func removeShortcut() {
	if desk, err := desktopDir(); err == nil {
		os.Remove(filepath.Join(desk, shortcutName))
	}
}
