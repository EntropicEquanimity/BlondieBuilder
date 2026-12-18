//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
)

func install(addr, dataDir string) error {
	return errors.New("install is Windows-only for now; start blondiebuilder from your login items instead")
}

func uninstall() error { return errors.New("install is Windows-only for now") }

func startDetached(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return exec.Command(exe, args...).Start()
}

func hideConsole() {}

func createShortcut(addr, dataDir string) (string, error) {
	return "", errors.New("desktop shortcuts are Windows-only for now")
}

func removeShortcut() {}
