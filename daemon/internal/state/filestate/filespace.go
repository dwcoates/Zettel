package filestate

import (
	"zettel/daemon/internal/dlog"
)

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

// Fields is the space as a record names it.
func (f FileSpace) Fields() dlog.Context {
	return dlog.Context{
		"file_bytes": f.Bytes(), "free_bytes": f.FreeBytes(), "live_bytes": f.LiveBytes(),
		"log_bytes": f.LogBytes, "incremental": f.Incremental,
	}
}
