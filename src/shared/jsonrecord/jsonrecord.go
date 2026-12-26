// Package jsonrecord keeps one value as one JSON file under Zettel's home: the
// shape of every small record a service must find again after it restarts.
package jsonrecord

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"zettel/daemon/internal/atomicfile"
	"zettel/daemon/internal/stateroot"
)

// File is THE ONE SHAPE of such a record: one JSON file, replaced atomically
// and synced, so a crash leaves the old record or the new, never half of
// either. What names the record in every error.
type File[T any] struct {
	Path string
	What string
}

// Load answers the kept record, and false when none is kept. A file that
// cannot be read or is not a record is an error.
func (r File[T]) Load() (T, bool, error) {
	var v T
	body, err := os.ReadFile(r.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return v, false, nil
	}
	if err != nil {
		return v, false, fmt.Errorf("read %s %s: %w", r.What, r.Path, err)
	}
	if err := json.Unmarshal(body, &v); err != nil {
		var zero T
		return zero, false, fmt.Errorf("%s %s is not a record: %w", r.What, r.Path, err)
	}
	return v, true, nil
}

// Save keeps v, replacing any kept record.
func (r File[T]) Save(v T) error {
	body, err := json.Marshal(v)
	if err != nil {
		// Every record is plain data; one that does not
		// marshal is a bug.
		panic(fmt.Sprintf("jsonrecord: %s did not marshal: %v", r.What, err))
	}
	if err := stateroot.MkdirBelow(filepath.Dir(filepath.Dir(r.Path)), filepath.Dir(r.Path), 0o700); err != nil {
		return fmt.Errorf("make %s's directory: %w", r.What, err)
	}
	if err := atomicfile.Replace(r.Path, body, atomicfile.Options{Sync: true}); err != nil {
		return fmt.Errorf("keep %s %s: %w", r.What, r.Path, err)
	}
	return nil
}

// Clear forgets the kept record; clearing none is no error.
func (r File[T]) Clear() error {
	if err := os.Remove(r.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clear %s %s: %w", r.What, r.Path, err)
	}
	return nil
}
