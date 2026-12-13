package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A missing root used to panic: the walk callback dereferenced a nil info.
func TestFilePathWalkDir_MissingRootReturnsError(t *testing.T) {
	files, err := FilePathWalkDir(filepath.Join(t.TempDir(), "missing"))
	if err == nil {
		t.Fatal("expected an error for a missing root")
	}
	if len(files) != 0 {
		t.Fatalf("unexpected files: %v", files)
	}
}

func TestFilePathWalkDir_ListsFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := FilePathWalkDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || filepath.Base(files[0]) != "a.txt" {
		t.Fatalf("files = %v", files)
	}
}
