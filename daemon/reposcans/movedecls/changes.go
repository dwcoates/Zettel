package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// changes is every file the moves write and every file they leave empty.
type changes struct {
	files   map[string][]byte
	removed []string
	// was is what each file held when it was read, one that was not there having
	// no entry.
	was map[string][]byte
	// notes are what the moves change on purpose and a reader has to judge.
	notes []string
}

// report says what was changed.
func (c changes) report() {
	fmt.Printf("%d files written, %d removed\n", len(c.files), len(c.removed))
	for _, note := range c.notes {
		fmt.Println("  judge for yourself:", note)
	}
}

// record adds WANTED, sorted, to what the file at PATH holds.
func (c changes) record(path string, wanted moveSet) error {
	body, err := os.ReadFile(path)
	if err == nil {
		c.was[path] = body
	} else if !os.IsNotExist(err) {
		return err
	}
	body = slices.Clone(body)
	for _, from := range wanted.sorted() {
		body = fmt.Appendf(body, "%s\t%s\t%s\n", from.pkg, from.name, wanted[from])
	}
	c.files[path] = body
	return nil
}

// stagedSuffix ends the name of a new text beside its place, and keptSuffix that
// of the file whose place it takes, until every one is in place.
const (
	stagedSuffix = ".movedecls"
	keptSuffix   = ".movedecls-was"
)

// write puts the changes on disk, all or none. Every new text is staged beside
// its place first, and every file it replaces or removes is kept until the last
// is done, so taking a step back never needs room for a file. A file that is no
// longer what it was when it was read is not written over.
func (c changes) write() (err error) {
	names := slices.Sorted(maps.Keys(c.files))
	var undo []func() error
	defer func() {
		if err == nil {
			return
		}
		for _, step := range slices.Backward(undo) {
			err = errors.Join(err, step())
		}
	}()
	for _, name := range names {
		mode, err := c.unchanged(name)
		if err != nil {
			return err
		}
		made, err := makeDirs(filepath.Dir(name))
		for _, dir := range made {
			undo = append(undo, func() error { return os.Remove(dir) })
		}
		if err != nil {
			return err
		}
		staged, err := os.OpenFile(name+stagedSuffix, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		undo = append(undo, func() error { return ifThere(os.Remove(staged.Name())) })
		_, err = staged.Write(c.files[name])
		if err := errors.Join(err, staged.Chmod(mode), staged.Close()); err != nil {
			return err
		}
	}
	var kept []string
	for _, name := range slices.Concat(names, c.removed) {
		if _, err := c.unchanged(name); err != nil {
			return err
		}
		if _, existed := c.was[name]; existed {
			// The file is never missing from its place, even for a moment.
			keep := name + keptSuffix
			if err := os.Link(name, keep); err != nil {
				return err
			}
			kept = append(kept, keep)
			undo = append(undo, func() error {
				// Renaming a file onto another name of its own leaves both.
				return errors.Join(os.Rename(keep, name), ifThere(os.Remove(keep)))
			})
		} else {
			undo = append(undo, func() error { return ifThere(os.Remove(name)) })
		}
		if _, stays := c.files[name]; stays {
			err = os.Rename(name+stagedSuffix, name)
		} else {
			err = os.Remove(name)
		}
		if err != nil {
			return err
		}
	}
	undo = nil // everything is in place, and only what was kept is left to clear
	for _, keep := range kept {
		err = errors.Join(err, os.Remove(keep))
	}
	return err
}

// unchanged refuses a file that is no longer what it was when it was read, and
// answers the permissions it has or is to have.
func (c changes) unchanged(name string) (os.FileMode, error) {
	was, existed := c.was[name]
	info, err := os.Lstat(name)
	switch {
	case os.IsNotExist(err) && !existed:
		return 0o644, nil
	case err != nil:
		return 0, err
	case !info.Mode().IsRegular():
		return 0, fmt.Errorf("%s is no regular file", name)
	}
	is, err := os.ReadFile(name)
	if err != nil {
		return 0, err
	}
	if !existed || !bytes.Equal(is, was) {
		return 0, fmt.Errorf("%s changed after it was read", name)
	}
	return info.Mode().Perm(), nil
}

// ifThere is ERR, but nil for a file that is not there.
func ifThere(err error) error {
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// makeDirs makes DIR and answers each directory it had to make, outermost first.
func makeDirs(dir string) ([]string, error) {
	if _, err := os.Stat(dir); err == nil || !os.IsNotExist(err) {
		return nil, err
	}
	made, err := makeDirs(filepath.Dir(dir))
	if err != nil {
		return made, err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return made, err
	}
	return append(made, dir), nil
}

// stagedAt is where overlay puts the file that comes I-th by name.
func stagedAt(dir string, i int) string { return filepath.Join(dir, fmt.Sprintf("%d.go", i)) }

// overlay writes the changes under DIR and answers the file that has the go
// command read them in the place of what is on disk.
func (c changes) overlay(dir string) (string, error) {
	replace := map[string]string{}
	for i, name := range slices.Sorted(maps.Keys(c.files)) {
		staged := stagedAt(dir, i)
		if err := os.WriteFile(staged, c.files[name], 0o644); err != nil {
			return "", err
		}
		replace[name] = staged
	}
	for _, name := range c.removed {
		replace[name] = ""
	}
	body, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "overlay.json")
	return path, os.WriteFile(path, body, 0o644)
}
