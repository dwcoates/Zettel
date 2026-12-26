package jsonrecord

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type sample struct {
	Name string `json:"name"`
}

func TestAFileLoadsWhatItSaved(t *testing.T) {
	// Arrange.
	r := File[sample]{Path: filepath.Join(t.TempDir(), "nested", "r.json"), What: "the sample"}

	// Act.
	err := r.Save(sample{Name: "x"})
	got, ok, loadErr := r.Load()

	// Assert.
	if err != nil || loadErr != nil || !ok || got.Name != "x" {
		t.Fatalf("Save, load = (%v; %v, %v, %v), want x", err, got, ok, loadErr)
	}
}

func TestAFileMissingIsNone(t *testing.T) {
	// Arrange.
	r := File[sample]{Path: filepath.Join(t.TempDir(), "r.json"), What: "the sample"}

	// Act.
	_, ok, err := r.Load()

	// Assert.
	if ok || err != nil {
		t.Fatalf("Load() = (%v, %v), want none", ok, err)
	}
}

func TestAFileNotARecordNamesWhat(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), "r.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := File[sample]{Path: path, What: "the sample"}

	// Act.
	_, ok, err := r.Load()

	// Assert.
	if ok || err == nil || !strings.HasPrefix(err.Error(), "the sample "+path+" is not a record") {
		t.Fatalf("Load() = (%v, %v), want a refusal naming the sample", ok, err)
	}
}

func TestAFileUnreadableNamesWhat(t *testing.T) {
	// Arrange: a directory where the file should be.
	path := t.TempDir()
	r := File[sample]{Path: path, What: "the sample"}

	// Act.
	_, _, err := r.Load()

	// Assert.
	if err == nil || !strings.HasPrefix(err.Error(), "read the sample ") {
		t.Fatalf("Load() error = %v, want a read failure naming the sample", err)
	}
}

func TestAFileSaveIntoAFileNamesWhat(t *testing.T) {
	// Arrange: the record's directory is a file.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := File[sample]{Path: filepath.Join(blocker, "r.json"), What: "the sample"}

	// Act.
	err := r.Save(sample{})

	// Assert.
	if err == nil || !strings.HasPrefix(err.Error(), "make the sample's directory") {
		t.Fatalf("Save() error = %v, want a directory failure naming the sample", err)
	}
}

func TestAFileClearForgetsAndClearsNone(t *testing.T) {
	// Arrange.
	r := File[sample]{Path: filepath.Join(t.TempDir(), "r.json"), What: "the sample"}
	if err := r.Save(sample{Name: "x"}); err != nil {
		t.Fatal(err)
	}

	// Act.
	first, second := r.Clear(), r.Clear()

	// Assert.
	if first != nil || second != nil {
		t.Fatalf("Clear() = (%v, %v), want none", first, second)
	}
	if _, ok, _ := r.Load(); ok {
		t.Fatal("the record outlived its clear")
	}
}

func TestASaveNeverPutsAVanishedRootBack(t *testing.T) {
	// Arrange: a state root that is gone.
	root := filepath.Join(t.TempDir(), "root")
	r := File[sample]{Path: filepath.Join(root, "sweeps", "r.json"), What: "the sample"}

	// Act.
	err := r.Save(sample{})

	// Assert.
	if _, statErr := os.Stat(root); !errors.Is(err, fs.ErrNotExist) || !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("err = %v and the root %v, want a not-exist error and no root", err, statErr)
	}
}
