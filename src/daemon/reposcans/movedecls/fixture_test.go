package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fixture is a module with one package that declares, one that uses it, and
// the tests of both.
var fixture = map[string]string{
	"go.mod": "module zettel/fixture\n\ngo 1.24.0\n",
	"store/rows.go": `// Package store keeps rows.
package store

import (
	"errors"
	"strings"
)

// Row is one row.
type Row struct {
	Name string
	// note is the row's remark.
	note string
}

// Title is the row's name in capitals.
func (r Row) Title() string { return strings.ToUpper(r.Name) }

// check refuses a row without a name.
func (r *Row) check() error {
	if r.Name == "" {
		return ErrNoName
	}
	return nil
}

// ErrNoName refuses a nameless row.
var ErrNoName = errors.New("no name")

// The colors a row takes.
const (
	// Red is the first.
	Red = "red"
	Blue = "blue" // the second
)

// The ranks, in order.
const (
	Low = iota
	High
)

// Pair is a key and its row.
type Pair[K comparable] struct {
	Key K
	Row Row
}

// limit bounds the rows.
const limit = 3

// unused is for nobody.
const unused = 0
`,
	"store/store.go": `package store

import "fmt"

// Store keeps every Row.
type Store struct{ rows []Row }

// Add keeps r.
func (s *Store) Add(r Row) error {
	if err := r.check(); err != nil {
		return err
	}
	if len(s.rows) == limit {
		return fmt.Errorf("%s is one too many", r.Name)
	}
	s.rows = append(s.rows, r)
	return nil
}
`,
	"store/remark.go": `package store

import "zettel/fixture/held"

// The ids, as rows name them.
type (
	// HeldID names what is held.
	HeldID = held.HeldID
)

// Remark is what a row is remarked with.
type Remark struct{ About HeldID }
`,
	"store/store_test.go": `package store

import "testing"

func TestAdd(t *testing.T) {
	if err := new(Store).Add(Row{}); err != ErrNoName {
		t.Fatal(err)
	}
}
`,
	"store/outside_test.go": `package store_test

import (
	"testing"

	"zettel/fixture/store"
)

type want struct{ title string }

func TestTitle(t *testing.T) {
	w := want{title: "A"}
	if got := (store.Row{Name: "a"}).Title(); got != w.title {
		t.Fatal(got)
	}
}
`,
	"user/user.go": `package user

import "zettel/fixture/store"

// First is a store.Row, and store.Store keeps it.
func First(rows int) store.Pair[int] {
	return store.Pair[int]{Row: store.Row{Name: store.Red}}
}

// Keep adds to s.
func Keep(s *store.Store) error { return s.Add(store.Row{Name: store.Blue}) }
`,
	"old/moved.go": `package old

import "zettel/fixture/held"

type Size = held.HeldID

const Amount = held.Size

var Print = held.Print
`,
	"old/old.go": `package old

import "zettel/fixture/held"

// Own is no alias, whatever it is worth.
var Own = held.Size
`,
	"shadow/shadow.go": `package shadow

import "zettel/fixture/old"

func Shadow(held int) int { return held + old.Amount }
`,
	"reader/reader.go": `package reader

import "zettel/fixture/old"

// Read takes an old.Size.
func Read(id old.Size) int {
	old.Print()
	return old.Amount + len(id)
}
`,
	"reader/reader_test.go": `package reader

import (
	"testing"

	"zettel/fixture/old"
)

func TestRead(t *testing.T) {
	if got := Read(old.Size("")); got != old.Own {
		t.Fatal(got)
	}
}
`,
	"held/held.go": `// Package held holds what is there already.
package held

import "fmt"

// Print says what is held.
func Print() { fmt.Println("held") }
`,
	"held/rows.go": `package held

// HeldID names what is held.
type HeldID string

// Size is how much is held.
const Size = 1
`,
}

// writeFixture writes the fixture module to a directory of the test's own.
func writeFixture(t *testing.T, dir string) {
	t.Helper()
	for name, body := range fixture {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

var (
	loadOnce   sync.Once
	loadedOnce *module
	loadErr    error
	loadDir    string
)

func TestMain(m *testing.M) {
	code := m.Run()
	for _, dir := range []string{loadDir, caseDir} {
		if dir == "" {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			panic(err)
		}
	}
	os.Exit(code)
}

// everyPackage has load read the whole module.
func everyPackage(string) bool { return true }

// loadedFixture is the fixture, listed and type-checked once for every case:
// a plan reads it and changes nothing of it.
func loadedFixture(t *testing.T) *module {
	t.Helper()
	loadOnce.Do(func() {
		if loadDir, loadErr = os.MkdirTemp("", "movedecls"); loadErr != nil {
			return
		}
		writeFixture(t, loadDir)
		loadedOnce, loadErr = load(loadDir, everyPackage, nil, "")
	})
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	return loadedOnce
}

// asked parses a spec whose fields the case separates by spaces.
func asked(t *testing.T, lines ...string) spec {
	t.Helper()
	for i, line := range lines {
		lines[i] = strings.Join(strings.Fields(line), "\t")
	}
	wanted, err := parseSpec(strings.Join(lines, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return wanted
}

// planned makes the plan and answers each file it writes by its path in the
// module.
func planned(t *testing.T, lines ...string) (map[string]string, []string) {
	t.Helper()
	m := loadedFixture(t)
	result, err := newPlanner(m, asked(t, lines...)).plan()
	if err != nil {
		t.Fatal(err)
	}
	return inModule(t, m, result)
}

// inModule answers the files RESULT writes and removes by their paths in M.
func inModule(t *testing.T, m *module, result changes) (map[string]string, []string) {
	t.Helper()
	short := func(name string) string {
		short, err := filepath.Rel(m.root, name)
		if err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(short)
	}
	files := map[string]string{}
	for name, body := range result.files {
		files[short(name)] = string(body)
	}
	var removed []string
	for _, name := range result.removed {
		removed = append(removed, short(name))
	}
	return files, removed
}

// repointed plans to have PACKAGES name the originals of OLD's aliases.
func repointed(m *module, old string, packages ...string) (changes, error) {
	p, err := newRepointer(m, old)
	if err != nil {
		return changes{}, err
	}
	return p.repoint(packages)
}
