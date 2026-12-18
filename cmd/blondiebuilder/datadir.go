package main

import (
	"os"
	"path/filepath"
)

// The data folder is %USERPROFILE%\.blondiebuilder, not under AppData. Packaged Windows apps (the Claude desktop
// app among them) quietly redirect AppData for every program they start into a private folder of their own, so a
// copy started by an agent and a copy started from the desktop icon would each see different data: one had the
// projects, the other an empty dashboard. Nothing redirects the user profile folder itself.

const dataFolderName = ".blondiebuilder"

func defaultDataDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, dataFolderName)
	}
	return "blondiebuilder-data"
}

// legacyDataDir is where versions before 0.2 kept their data.
func legacyDataDir() string {
	if d := os.Getenv("LOCALAPPDATA"); d != "" {
		return filepath.Join(d, "BlondieBuilder")
	}
	return ""
}

// migrateDataDir moves an old data folder to dir the first time the server starts with the default folder, and
// returns the folder to use. If the move fails, the old folder keeps being used, so no data is lost.
func migrateDataDir(dir, legacy string) (string, string) {
	if legacy == "" || exists(filepath.Join(dir, "blondiebuilder.db")) || !exists(filepath.Join(legacy, "blondiebuilder.db")) {
		return dir, ""
	}
	if exists(dir) {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
			return legacy, "a data folder already exists at " + dir + "; still using " + legacy
		}
		os.Remove(dir)
	}
	if err := os.Rename(legacy, dir); err != nil {
		return legacy, "could not move the data folder to " + dir + " (" + err.Error() + "); still using " + legacy
	}
	return dir, "moved the data folder from " + legacy + " to " + dir
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
