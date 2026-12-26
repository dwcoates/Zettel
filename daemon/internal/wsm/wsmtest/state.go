// Package wsmtest opens a real state database for a test. What a test takes from
// it links the store, so a fixture that is plain data is no part of it
// (workspacestatetest).
package wsmtest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"zettel/daemon/internal/wsm"
)

// EVERY TEST'S STATE DATABASE IS ITS OWN AND ENDS WITH IT. Opening one costs
// about 2 ms, because the schema is built once per test binary
// (wsm.OpenInMemory) or created from its final statements (wsm.Open), so no
// test shares one. One left open holds its whole database, about a megabyte in
// memory, until the test binary ends; every opener here closes what it opened.

// OpenMemory opens a state database of the test's own in memory, and closes it
// when the test ends.
func OpenMemory(t testing.TB, opts ...wsm.Option) wsm.DB {
	t.Helper()
	db, err := wsm.OpenInMemory(context.Background(), opts...)
	if err != nil {
		t.Fatalf("wsmtest: open the test's state database in memory: %v", err)
	}
	closeWith(t, db)
	return db
}

// OpenFile opens the state database at path, creating it when there is none,
// and closes the handle when the test ends. It is for a test whose subject is
// the file: a second handle on it, or what outlives the first. Its writes are
// not forced to the disk.
func OpenFile(t testing.TB, path string, opts ...wsm.Option) wsm.DB {
	t.Helper()
	db, err := wsm.Open(context.Background(), path, append([]wsm.Option{wsm.WithUnsyncedWrites()}, opts...)...)
	if err != nil {
		t.Fatalf("wsmtest: open the test's state database at %s: %v", path, err)
	}
	closeWith(t, db)
	return db
}

// MemoryOnDemand answers OpenMemory's database opened at the first call, for a
// fixture many of whose tests never reach the store. Any goroutine may make
// that call, so a database that cannot open panics.
func MemoryOnDemand(t testing.TB, opts ...wsm.Option) func() wsm.DB {
	t.Helper()
	var mu sync.Mutex
	var db wsm.DB
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if db != nil {
			closeState(t, db)
		}
	})
	return func() wsm.DB {
		mu.Lock()
		defer mu.Unlock()
		if db == nil {
			opened, err := wsm.OpenInMemory(context.Background(), opts...)
			if err != nil {
				panic(fmt.Sprintf("wsmtest: open the test's state database in memory: %v", err))
			}
			db = opened
		}
		return db
	}
}

// freshFile is a state database file as this build creates one, built once per
// test binary.
var freshFile = sync.OnceValues(func() (data []byte, err error) {
	dir, err := os.MkdirTemp("", "wsmtest-fresh-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	path := filepath.Join(dir, "wsm.db")
	db, err := wsm.Open(context.Background(), path, wsm.WithUnsyncedWrites())
	if err != nil {
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// FreshFile writes a state database this build just created at path, closed,
// for a fixture that opens one per test: a copy opened costs 2 ms, a file
// created 9 (2026-12-23). A file already at path is refused.
func FreshFile(t testing.TB, path string) {
	t.Helper()
	data, err := freshFile()
	if err != nil {
		t.Fatalf("wsmtest: create a fresh state database: %v", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("wsmtest: write a fresh state database at %s: %v", path, err)
	}
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatalf("wsmtest: write a fresh state database at %s: %v", path, err)
	}
}

func closeWith(t testing.TB, db wsm.DB) {
	t.Cleanup(func() { closeState(t, db) })
}

func closeState(t testing.TB, db wsm.DB) {
	if err := db.Close(); err != nil {
		t.Errorf("wsmtest: close the test's state database: %v", err)
	}
}
