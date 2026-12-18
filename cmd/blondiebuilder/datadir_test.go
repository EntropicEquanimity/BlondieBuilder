package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOldDataFolderIsMovedOnce(t *testing.T) {
	root := t.TempDir()
	legacy, dir := filepath.Join(root, "AppData", "BlondieBuilder"), filepath.Join(root, ".blondiebuilder")
	os.MkdirAll(legacy, 0o755)
	os.WriteFile(filepath.Join(legacy, "blondiebuilder.db"), []byte("data"), 0o644)

	got, note := migrateDataDir(dir, legacy)
	if got != dir || !strings.HasPrefix(note, "moved") {
		t.Fatalf("migrate = %s, %q", got, note)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "blondiebuilder.db")); string(b) != "data" || exists(legacy) {
		t.Fatal("the data was not moved")
	}
	// Next start: nothing to do.
	if got, note := migrateDataDir(dir, legacy); got != dir || note != "" {
		t.Fatalf("second start = %s, %q", got, note)
	}
}

func TestDataIsNeverOverwrittenByTheMove(t *testing.T) {
	root := t.TempDir()
	legacy, dir := filepath.Join(root, "old"), filepath.Join(root, "new")
	os.MkdirAll(legacy, 0o755)
	os.WriteFile(filepath.Join(legacy, "blondiebuilder.db"), []byte("old"), 0o644)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "something.txt"), []byte("x"), 0o644)
	if got, note := migrateDataDir(dir, legacy); got != legacy || note == "" {
		t.Fatalf("a non-empty new folder must not be replaced: %s, %q", got, note)
	}
	if !strings.HasSuffix(defaultDataDir(), ".blondiebuilder") {
		t.Fatalf("default = %s", defaultDataDir())
	}
}
