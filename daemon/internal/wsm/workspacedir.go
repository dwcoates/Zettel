package wsm

import (
	"context"
	"database/sql"
	"sync"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

// This file is THE DIRECTORY A HANDLE KEEPS IN MEMORY for each workspace it
// serves. Every record a component writes for a workspace is routed by its
// directory, and reading the row for each one put a read on the state
// database's one connection per log record (the merge queue's alone were about
// 1.0 of the daemon's 24.5 CPU-seconds in a 102s profile, 2026-12-23).
//
// A KEPT DIRECTORY IS NEVER A STALE ONE, by three rules:
//
//   - ONLY A SERVED WORKSPACE'S IS KEPT. A workspace's rows are written by the
//     daemon that serves it, so while this handle's claim stands no other
//     process moves the directory. One this handle does not serve is read
//     every time.
//   - EVERY WRITE THAT CAN CHANGE THE ANSWER SAYS SO inside its transaction
//     (noteDirsMoved, noteServing), and write applies what was said before it
//     gives the connection back. daemonrules holds every such statement to it.
//   - A DIRECTORY IS KEPT WHILE ITS READ STILL HOLDS THE CONNECTION, so no
//     write falls between reading it and keeping it.
//
// What is kept is bounded by what is served.

// dirBook is the directories one handle keeps, and the workspaces whose
// serving it claimed. Its fields change only while the change holds the
// database's connection.
type dirBook struct {
	mu sync.RWMutex
	// served is each workspace this handle serves, by the number of the claim
	// it serves it under; claims is the last number given.
	served map[WorkspaceID]uint64
	claims uint64
	dirs   map[WorkspaceID]string
}

// claim answers the number of the claim ID is served under, zero for none.
func (b *dirBook) claim(id WorkspaceID) uint64 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.served[id]
}

// kept answers ID's directory when it is kept.
func (b *dirBook) kept(id WorkspaceID) (string, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	dir, ok := b.dirs[id]
	return dir, ok
}

// keep remembers DIR as ID's directory while ID is served.
func (b *dirBook) keep(id WorkspaceID, dir string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.served[id] == 0 {
		return
	}
	if b.dirs == nil {
		b.dirs = map[WorkspaceID]string{}
	}
	b.dirs[id] = dir
}

// apply takes what one write's transaction said once it ended. A write that did
// not commit may still have (a failed commit does not say), so everything that
// drops an entry is applied whatever the outcome, and a claim is taken only
// from a transaction that committed.
func (b *dirBook) apply(notes *dirNotes, committed bool) {
	if !notes.moved && len(notes.serving) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if notes.moved {
		clear(b.dirs)
	}
	for id, note := range notes.serving {
		if committed && note == servingKept && b.served[id] != 0 {
			continue
		}
		delete(b.served, id)
		delete(b.dirs, id)
		if committed && note != servingGivenUp {
			if b.served == nil {
				b.served = map[WorkspaceID]uint64{}
			}
			b.claims++
			b.served[id] = b.claims
		}
	}
}

// servingNote is what a write did to one workspace's serving.
type servingNote int

const (
	// servingGivenUp: this handle does not serve it.
	servingGivenUp servingNote = iota + 1
	// servingTaken: this handle claimed it, and another daemon may have served
	// it since any claim it held before, so the claim is a new one.
	servingTaken
	// servingKept: this handle claimed what the row says it already served,
	// so the claim it holds goes on.
	servingKept
)

// dirNotes is what one write's transaction says of the kept directories.
type dirNotes struct {
	// moved is that a directory was written or a workspace's row deleted.
	moved bool
	// serving is each workspace whose serving the transaction wrote, and what
	// it did to it.
	serving map[WorkspaceID]servingNote
}

// dirNotesKey carries a write's dirNotes to the statements inside it.
type dirNotesKey struct{}

// notesOf answers the notes of the write CTX runs in. A statement that can
// change a kept directory outside write is a programming error, never a stale
// answer.
func notesOf(ctx context.Context) *dirNotes {
	notes, ok := ctx.Value(dirNotesKey{}).(*dirNotes)
	if !ok {
		panic("wsm: a workspace's directory, serving or row is written outside the store's write path")
	}
	return notes
}

// noteDirsMoved says that CTX's write changes a workspace's directory.
func noteDirsMoved(ctx context.Context) { notesOf(ctx).moved = true }

// noteServing says that CTX's write claims ID's serving, or gives it up.
func noteServing(ctx context.Context, id WorkspaceID, claimed bool) {
	if claimed {
		notesOf(ctx).noteServingAs(id, servingTaken)
	} else {
		notesOf(ctx).noteServingAs(id, servingGivenUp)
	}
}

// noteServingClaimedFrom says that CTX's write claims ID's serving for DAEMON,
// and that the row named PREVIOUS (none when invalid or empty) until then: a
// claim over DAEMON's own goes on, and any other is a new one. It is said after
// the column's write, whose own note cannot know the owner before it.
func noteServingClaimedFrom(ctx context.Context, id WorkspaceID, previous sql.NullString, daemon InstanceID) {
	if previous.Valid && InstanceID(previous.String) == daemon {
		notesOf(ctx).noteServingAs(id, servingKept)
	}
}

// noteServingAs records what the write did to ID's serving.
func (n *dirNotes) noteServingAs(id WorkspaceID, note servingNote) {
	if n.serving == nil {
		n.serving = map[WorkspaceID]servingNote{}
	}
	n.serving[id] = note
}

// deleteWorkspaceRows deletes the workspaces WHERE holds of, in CTX's write,
// and answers how many went. It is THE ONE DELETE of a workspace's row, so
// each that goes takes its kept directory and its claim with it.
func deleteWorkspaceRows(ctx context.Context, tx *sql.Tx, where string, args ...any) (int, error) {
	noteDirsMoved(ctx)
	gone, err := sqlrows.ListRows(ctx, tx, `DELETE FROM workspaces WHERE `+where+` RETURNING id`,
		func(row interface{ Scan(...any) error }) (WorkspaceID, error) {
			var id WorkspaceID
			return id, row.Scan(&id)
		}, args...)
	if err != nil {
		return 0, err
	}
	for _, id := range gone {
		noteServing(ctx, id, false)
	}
	return len(gone), nil
}

// WorkspaceDir answers a workspace's directory, from memory once it is known
// for a workspace this handle serves, and from the database otherwise. It is
// what a record's routing asks, once per record. An unknown workspace is
// ErrNotFound; a failed read keeps nothing.
func (s *store) WorkspaceDir(ctx context.Context, id WorkspaceID) (string, error) {
	if dir, ok := s.dirs.kept(id); ok {
		return dir, nil
	}
	// A READ-ONLY HANDLE SERVES NOTHING, and a promotion swaps its connection
	// for another, which would not hold off a read still on the old one. Read
	// first, so a handle found writing here reads on the writing connection.
	writing := !s.current.Load().readOnly
	var dir string
	err := s.read(ctx, "daemon.wsm.workspace_dir", dlog.Context{dlog.KeyWorkspaceID: string(id)}, func(ctx context.Context) error {
		if err := scanWorkspaceRow(ctx, s.q(ctx), id, "dir", &dir); err != nil {
			return err
		}
		if writing {
			s.dirs.keep(id, dir)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return dir, nil
}

// ServingClaim answers the number of this handle's unbroken claim on a
// workspace's serving, zero while it holds none. It is read from memory and is
// a different number each time the claim is taken after it was given up, so a
// caller that remembers what it wrote for a workspace learns that another
// daemon may have written since.
func (s *store) ServingClaim(id WorkspaceID) uint64 { return s.dirs.claim(id) }
