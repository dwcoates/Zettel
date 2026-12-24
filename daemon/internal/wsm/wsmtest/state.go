package wsmtest

import (
	"context"
	"fmt"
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

func closeWith(t testing.TB, db wsm.DB) {
	t.Cleanup(func() { closeState(t, db) })
}

func closeState(t testing.TB, db wsm.DB) {
	if err := db.Close(); err != nil {
		t.Errorf("wsmtest: close the test's state database: %v", err)
	}
}
