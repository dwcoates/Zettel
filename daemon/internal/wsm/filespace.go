package wsm

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"zettel/daemon/internal/dlog"
)

// opFileSpace is the operation a look at the file's space is recorded under.
const opFileSpace = "daemon.wsm.file_space"

// autoVacuumIncremental is SQLite's number for incremental vacuuming, the mode
// in which a file gives its free pages back when asked (compaction.go).
const autoVacuumIncremental = 2

// FileSpace is what the state database's file is made of.
type FileSpace struct {
	// PageSize is the size of one page in bytes.
	PageSize int64
	// Pages is how many pages the file has, and FreePages how many of them
	// hold nothing.
	Pages, FreePages int64
	// Incremental reports whether the file gives free pages back a few at a
	// time. The file remembers it.
	Incremental bool
	// LogBytes is the size of the write-ahead log's file, 0 when there is none.
	LogBytes int64
}

// Bytes is the size the pages come to.
func (f FileSpace) Bytes() int64 { return f.Pages * f.PageSize }

// FreeBytes is what the free pages come to.
func (f FileSpace) FreeBytes() int64 { return f.FreePages * f.PageSize }

// LiveBytes is what the pages in use come to.
func (f FileSpace) LiveBytes() int64 { return f.Bytes() - f.FreeBytes() }

// fields is the space as a record names it.
func (f FileSpace) fields() dlog.Context {
	return dlog.Context{
		"file_bytes": f.Bytes(), "free_bytes": f.FreeBytes(), "live_bytes": f.LiveBytes(),
		"log_bytes": f.LogBytes, "incremental": f.Incremental,
	}
}

// FileSpace answers what the state database's file is made of now.
//
// THE LOG'S SIZE IS ASKED OF THE FILE SYSTEM BY NAME. Nothing here opens the
// database's files: closing any descriptor of one drops every lock this process
// holds on it, SQLite's among them.
func (s *store) FileSpace(ctx context.Context) (FileSpace, error) {
	var space FileSpace
	fields := dlog.Context{"path": s.path}
	err := s.read(ctx, opFileSpace, fields, func(ctx context.Context) (err error) {
		if space, err = fileSpace(ctx, s.q(ctx)); err != nil {
			return err
		}
		space.LogBytes, err = s.logBytes()
		return err
	})
	if err != nil {
		return FileSpace{}, err // recorded by the read
	}
	return space, nil
}

// fileSpace reads the pages and the mode through q. THE PAGES ARE COUNTED FIRST
// (CROSS JOIN keeps the order): counting them begins a read of the file, and a
// connection learns a mode another one changed only when it begins one.
func fileSpace(ctx context.Context, q rowQuerier) (FileSpace, error) {
	var space FileSpace
	var mode int
	err := q.QueryRowContext(ctx, `SELECT page_count, freelist_count, page_size, auto_vacuum
FROM pragma_page_count() CROSS JOIN pragma_freelist_count() CROSS JOIN pragma_page_size() CROSS JOIN pragma_auto_vacuum()`).
		Scan(&space.Pages, &space.FreePages, &space.PageSize, &mode)
	if err != nil {
		return FileSpace{}, fmt.Errorf("wsm: read the state database's space: %w", err)
	}
	space.Incremental = mode == autoVacuumIncremental
	return space, nil
}

// logBytes answers the size of the write-ahead log's file, 0 when there is
// none. A database in memory has none.
func (s *store) logBytes() (int64, error) {
	if s.keeper != nil {
		return 0, nil
	}
	info, err := os.Stat(s.path + "-wal")
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("wsm: read the size of the state database's write-ahead log: %w", err)
	}
	return info.Size(), nil
}
