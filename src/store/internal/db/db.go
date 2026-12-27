// Package db owns the shim-store SQLite database: the four-table schema, its
// nuke-never-migrate lifecycle, the transactional WriteBatch routing, and the
// indexed reads the store serves.
//
// WHAT IT PERSISTS IS store.v1.StoreEntry, and it opens that envelope EXACTLY
// far enough to route it — which table the write touches, which book a page
// line belongs to, and which lifecycle row a terminal closes. The frame itself
// stays a serialized blob: the activity vocabulary is conversation CONTENT, and
// unpacking it here would drag every conversation.v1 change into DDL.
//
// THREE ORDERINGS, AND THEY ARE NOT THE SAME ORDERING.
//   - The CONVERSATION PLACE (`entry_place`: at_ms, ordinal, then position as
//     a stable tiebreak) is the PAGE order: where each line sits in its
//     conversation, which a producer states and the store keeps from the first
//     write that stated it. Arrival order diverges from it whenever records
//     reach the store out of their own order.
//   - `position` is FIRST-INSERT order. It is what a StoreItemPointer encodes
//     — a pointer names an ITEM, never a place — so a pointer stays valid across
//     every upsert of the row it names, and a catch-up asks for exactly the
//     rows first written after the caller's mark.
//   - `write_seq` is a GLOBAL monotonic write ordinal, bumped on every insert
//     AND every upsert. It is the watch pin, it never reaches the wire, and it
//     is what makes an upsert of an OLD row stream to a live watcher at its
//     ORIGINAL pointer.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
	"zettel/logging/clock"
	"zettel/logging/logsite"
	"zettel/shim-store/internal/logging"
)

// SchemaVersion is the shape this binary creates. A database stamped at a lower
// value is deleted and recreated, and one stamped at a higher value is set aside
// for the build that wrote it (OpenWithOptions).
//
// IT IS NOT A MIGRATION LINEAGE. There is no ALTER anywhere in this package
// and there never will be: the store is nuked, never migrated, so the version
// answers exactly one question — "did this binary create what is on disk?" —
// and for "no" this binary starts a new database.
//
// AN INDEX IS NOT A SHAPE CHANGE, SO ADDING ONE NEVER BUMPS THIS. Bumping it
// would nuke the owner's database to add a lookup structure SQLite can build
// in place; the lineage indexes (lineageIndexes) are applied to a matching
// database by ensureIndexes instead.
const SchemaVersion = 8

// THE PAGE CACHE AND THE MAP. SQLite's default cache is 2 MB per connection,
// against an events.db of 1.1 GB on the owner's box, so an upsert's B-tree
// seeks below the top levels were each a read(2) from the OS. Measured on a
// copy of that database (the store's AGENTS.md has the numbers): the upsert's
// hashed-key probes went from p50 29us / p99 ~230us at the default to
// p50 24us / p99 ~60-120us with the sizes below.
//
// WHAT IT COSTS: at most 64 MiB for the writer plus 16 MiB per open reader —
// 96 MiB with database/sql's two idle readers — of heap SQLite fills lazily,
// and a map of up to 256 MiB of the file that is the kernel's own page cache,
// shared, not a copy.
const (
	// WriteCacheKiB is the ONE write connection's page cache, in KiB (SQLite's
	// negative cache_size). An interactive upsert touches the entry and
	// write_ledger B-trees and their eight indexes; the three it seeks by a
	// hashed key (entry.upsert_key, entry.write_id and the ledger's primary
	// key) are hit at random. With an index since retired they totaled about
	// 140 MB when this was sized,
	// while the write_seq and position indexes are only appended at their
	// right edge. 64 MiB holds every interior page and about half of those
	// leaves. The write connection lives as long as the store, so its cache is
	// never discarded.
	WriteCacheKiB = 64 * 1024
	// ReadCacheKiB is each READ connection's page cache. The read pool is not
	// capped, and a reader's private cache dies with its connection, so
	// readers lean on the shared map below and keep a small cache of their
	// own.
	ReadCacheKiB = 16 * 1024
	// MmapSizeBytes maps up to this much of the database file on every
	// connection, so a page read there is a memory access into the kernel's
	// file cache instead of a read(2) plus a copy into a private cache. The
	// map is shared by every connection and reclaimable by the kernel. Writes
	// still go through the WAL, and a file is never cut shorter in place: a
	// nuke unlinks it after closing, and a rewrite puts another file under its
	// name once nothing reads it any more (rewriteswap.go). So nothing
	// truncates a mapped region under a reader.
	MmapSizeBytes = 256 * 1024 * 1024
	// JournalSizeLimitBytes is the size the -wal file is cut back to when the
	// log restarts, so the space a long log took goes back to the disk. A log
	// that reached DefaultCheckpointPages (about 64 MB) is cut at its restart
	// and grown again by the commits that follow. That regrowth costs a commit
	// nothing that could be measured: in rounds of 16,000 pages taken in turns
	// (2026-12-24, 2,670 commits each, load averages above 80), a commit took
	// 2.36ms on average at this limit and 2.23ms at 128 MiB, and 0.29 and
	// 0.35ms at the median.
	JournalSizeLimitBytes = 16 * 1024 * 1024
)

// busyTimeoutMs is how long a connection waits for another process that holds
// the file, before SQLite refuses it (see writer.go).
const busyTimeoutMs = 5000

// mono reads the DB's monotonic clock — the one every measured duration is
// taken from. A zero-value DB (only constructible inside this package, by a
// test that cares about nothing else) falls back to time.Now rather than
// panicking on a nil field.
func (d *DB) mono() time.Time {
	if d.clock == nil {
		return time.Now()
	}
	return d.clock()
}

// nowMillis is the store's wall clock in unix millis.
func nowMillis() int64 { return time.Now().UnixMilli() }

// DB wraps the SQLite handle plus the store's logger.
type DB struct {
	// hookSweptThrough is the highest entry position the hook sweep has judged
	// (hooksweep.go). Only the sweep reads or writes it; it is atomic so a
	// test calling the sweep beside the resident loop cannot race it.
	hookSweptThrough atomic.Int64
	// sql is the WRITE handle, and it is capped at ONE connection: the store
	// is the single writer process, so a second write connection could only
	// ever contend with the first. Every statement on it goes through
	// beginWrite (writer.go).
	sql *sql.DB
	// read is the READ pool, on its own DSN: no `_txlock=immediate`, and
	// `query_only(true)` so the kernel of SQLite itself refuses a write on it.
	// Reads never queue behind a write, structurally, rather than by every
	// read path remembering to pass sql.TxOptions{ReadOnly: true}.
	// Every read holds a lease on it (readpool.go).
	read *readPool
	// ckpt is the CHECKPOINT connection: one connection, on its own DSN with
	// `query_only(true)`, that runs nothing but PASSIVE checkpoints: the job's
	// (checkpoint.go) and a rewrite's (rewritecopy.go). A PASSIVE checkpoint takes
	// none of SQLite's writer locks, so running it here rather than on the write
	// handle means a slow copy delays no write. Only the job's short copy at the
	// log's bound and the last few frames of a rewrite's part are copied holding the
	// writer, and both take the store's own write slot to do so.
	ckpt *sql.DB
	// ckptMu is held for every pass on that connection, and by whoever puts it
	// on another file (lockCheckpoints).
	ckptMu sync.Mutex
	log    *logging.Logger
	// marks is what this open of the database mints and judges write marks by
	// (writemark.go).
	marks markLife
	// slowQuery is the duration past which a completed statement is reported
	// at warn. Non-positive disables the reporting entirely, which only an
	// explicit Options caller can ask for.
	slowQuery time.Duration
	// bulkBase and bulkPerRow size the write_batch bulk budget: a healthy bulk
	// write is bounded by bulkBase + bulkPerRow*rows rather than the fixed
	// interactive threshold, so a large-but-healthy batch on a large database
	// does not warn while a pathological per-row cost still does.
	bulkBase   time.Duration
	bulkPerRow time.Duration
	// now is the clock every written timestamp is taken from. Injectable so a
	// test can assert an exact instant without sleeping for one.
	now func() int64
	// clock is the MONOTONIC clock every measured duration is taken from — the
	// slow-query elapsed time and the write gate's queue wait. It is separate
	// from `now`, which stamps rows in wall-clock millis, because a duration
	// and a timestamp are different questions. Injectable for the same reason:
	// a test asserts an exact wait by advancing it, never by waiting one out.
	clock func() time.Time
	// writes is the process-wide write slot and its two-tier queue: exactly
	// one write transaction at a time, so a batch never meets a sibling's
	// BEGIN IMMEDIATE, and an interactive writer is always handed the slot
	// before a queued bulk one. Its zero value is a free slot. See writer.go.
	writes writeScheduler
	// queuedForWrite, when set, is called by acquireWrite the moment a writer
	// finds the slot taken and has joined its class's queue. It is the seam a
	// test uses to observe a QUEUED writer — the state the gate exists to
	// create — without sleeping for one. Nil in production; nothing reads it
	// there.
	queuedForWrite func(WriteClass)
	// bulk bounds one bulk transaction: a bulk batch larger than this is
	// committed as several, yielding the writer between them. See write.go.
	bulk bulkBounds
	// bulkEntryApplied, when set, is called after each entry of a BULK
	// transaction is applied, still holding the slot. It is the seam a test
	// uses to advance the monotonic clock across the chunk's time bound, or
	// to queue an interactive writer mid-chunk, without sleeping. Nil in
	// production.
	bulkEntryApplied func()
	// transactionCommitted, when set, is called after each write transaction
	// of a WriteBatch commits, still holding the slot and BEFORE its lines are
	// handed out. It is the seam a test uses to observe the order the writer
	// took transactions in, and to act in the window between a commit and its
	// hand-out. Nil in production.
	transactionCommitted func(WriteClass)
	// blockRowsRead, when set, is called after a batch of fragments alone read
	// the rows of the blocks nobody holds, holding the slot and not the
	// hand-out's mutex. It is the seam a test uses to act between such a read
	// and the hand-out. Nil in production.
	blockRowsRead func()
	// ledgerRetention is how far behind a file's committed cursor a write_ledger
	// row must fall before the sweep may remove it. Non-positive keeps
	// everything. See prune.go.
	ledgerRetention int64
	// afterPruneBatch, when set, is called after each sweep batch has committed
	// AND given the write slot back. It is the seam a test uses to prove the
	// sweep does not hold the slot across the whole sweep. Nil in production.
	afterPruneBatch func()
	// ledgerFileSwept, when set, is called after each file a sweep batch
	// removes from, still holding the slot. It is the seam a test uses to
	// advance the monotonic clock across the batch's time bound without
	// sleeping. Nil in production.
	ledgerFileSwept func()
	// budgetMu guards budgets, which holds one rolling window of over-budget
	// verdicts per statement family. Every producer's rpc runs on its own
	// goroutine against this one DB, so the windows are shared state.
	budgetMu sync.Mutex
	budgets  map[string]*budgetWindow
	// metrics is the database's own series (metrics.go), made with the DB.
	metrics *storeMetrics
	// path is the database file, which the checkpoint job's WAL-index reading
	// sits beside (checkpoint.go).
	path string
	// dsns are what the three pools are opened with, kept so that a swap can open
	// them again on the rewritten file (rewriteswap.go).
	dsns poolDSNs
	// files are the file operations of a rewrite, as a field so a test can fail
	// one or read their order.
	files rewriteFiles
	// replaced is the file a swap put aside, locked for as long as it is kept
	// (rewriteswap.go).
	replaced *replacedFile
	// rewriteStep, when set, is called as each step of a swap is reached
	// (rewriteswap.go). It is the seam a test uses to read what is on disk there
	// and to fail the step. Nil in production.
	rewriteStep func(step string) error
	// wal is the hand-off from every writer's release to the checkpoint job,
	// and walMu guards the reading it carries. Its signal is made only once
	// the database is fully open, so nothing observes a half-opened one.
	wal   walWatch
	walMu sync.Mutex
	// runCheckpoint, when set, replaces the PRAGMA a checkpoint runs. It is
	// the seam a test uses to make a checkpoint FAIL and then succeed — the
	// retry path — which a real WAL will not do on demand. Nil in production.
	runCheckpoint func(context.Context) (busy int, frames, checkpointed int64, err error)
	// dbFile is the descriptor the database file is synced through, opened at the
	// open of the file that has the live name (openDatabaseFile).
	dbFile *os.File
	// unsyncedPages is how many pages checkpoints have copied into the database
	// file since it was last synced, which the next pass to sync it pays for
	// (CheckpointPerPage). Guarded by the checkpoints' lock (lockCheckpoints).
	unsyncedPages int64
	// syncDatabase, when set, replaces that sync. It is the seam a test uses to
	// make it fail and to see when it runs. Nil in production.
	syncDatabase func() error
	// checkpointDone, when set, is called by the checkpoint job after every
	// checkpoint it runs, with what it returned. It is the seam a test waits
	// on instead of sleeping. Nil in production.
	checkpointDone func(CheckpointResult, error)
	// jobClock, when set, is the clock the store's jobs arm their timers on (the
	// checkpoints, the rewrites and the open texts), so a test drives them. Nil in
	// production, which is the wall clock (jobWaits).
	jobClock clock.Source
	// open is the text of every open block, and the hand-out of lines to their
	// watchers (openblocks.go).
	open *openBlocks
	// openTextPassed, when set, is called after every pass of the open-text
	// job. It is the seam a test waits on. Nil in production.
	openTextPassed func()
	// closeHandle, when set, replaces (*sql.DB).Close for every handle Close
	// closes. It is the seam a test uses to make one handle's close fail,
	// which a real pool will not do on demand. Nil in production.
	closeHandle func(*sql.DB) error
}

// Options are the injectable knobs Open resolves from the environment.
type Options struct {
	// SlowQuery is the slow-query threshold; non-positive disables reporting.
	SlowQuery time.Duration
	// BulkBase and BulkPerRow size the write_batch bulk budget (base plus a
	// per-row budget). Zero values fall back to the shipped defaults, so an
	// Options caller that only cares about SlowQuery still gets a sane bulk
	// budget rather than a zero one that would flag every bulk write.
	BulkBase   time.Duration
	BulkPerRow time.Duration
	// Now overrides the wall clock rows are stamped from. Zero value means
	// time.Now().UnixMilli.
	Now func() int64
	// Clock overrides the monotonic clock measured DURATIONS are taken from —
	// the slow-query elapsed time and the write gate's queue wait. Zero value
	// means time.Now.
	Clock func() time.Time
	// BulkChunkRows, BulkChunkBytes and BulkChunkTime bound one bulk
	// transaction (see bulkBounds in write.go). Zero falls back to the shipped
	// default; only a test sets them.
	BulkChunkRows  int
	BulkChunkBytes int
	BulkChunkTime  time.Duration
	// LedgerRetentionBytes is how far behind a file's committed cursor a
	// write_ledger row must fall before the sweep removes it. Zero falls back
	// to DefaultLedgerRetentionBytes; NEGATIVE disables the sweep, which is how
	// a caller says "keep every row" without the zero value meaning it by
	// accident.
	LedgerRetentionBytes int64
	// unsynced turns SQLite's forced flushes OFF (synchronous=OFF) on the
	// write and checkpoint connections. It is a TEST-RUN seam: unexported, so
	// outside this package only Open reaches it, and Open sets it only from
	// UnsyncedFromEnv, which refuses it to a store without the vendor guard.
	unsynced bool
	// files are the store's file operations. Nil is the real ones, and only a test
	// sets it.
	files *rewriteFiles
}

// fileOperations are the file operations of a store opened with o.
func (o Options) fileOperations() rewriteFiles {
	if o.files != nil {
		return *o.files
	}
	return realRewriteFiles(o.unsynced)
}

// Open opens (creating if absent) the store database at path with WAL enabled
// and brings it to SchemaVersion, or fails. What becomes of a database that
// does not match is said where the first attempt fails.
//
// The slow-query threshold is resolved from the environment here. A malformed
// value aborts the open rather than running the shipped default underneath an
// operator who believes they changed it.
func Open(path string, log *logging.Logger) (*DB, error) {
	slowQuery, err := SlowQueryFromEnv()
	if err != nil {
		if log != nil {
			log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: err.Error()},
				"slow-query threshold rejected: {cause}", logging.Values{"cause": err.Error()})
		}
		return nil, err
	}
	bulkBase, bulkPerRow, err := BulkBudgetFromEnv()
	if err != nil {
		if log != nil {
			log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: err.Error()},
				"bulk write budget rejected: {cause}", logging.Values{"cause": err.Error()})
		}
		return nil, err
	}
	unsynced, err := UnsyncedFromEnv()
	if err != nil {
		if log != nil {
			log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: err.Error()},
				"the database's durability could not be settled: {cause}", logging.Values{"cause": err.Error()})
		}
		return nil, err
	}
	return OpenWithOptions(path, log, Options{SlowQuery: slowQuery, BulkBase: bulkBase, BulkPerRow: bulkPerRow, unsynced: unsynced})
}

// OpenWithOptions is Open with the knobs supplied rather than read from the
// environment. Tests use it to exercise both sides of a threshold without
// mutating process state.
func OpenWithOptions(path string, log *logging.Logger, opts Options) (*DB, error) {
	if log == nil {
		panic("shim-store db: nil logger")
	}
	log.LogVerbose(logging.Fields{Operation: "store.db.open", DatabasePath: path}, "opening SQLite database", nil)
	if opts.unsynced {
		log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path},
			"test run: the database skips SQLite's forced flushes (synchronous=OFF)", nil)
	}

	// THE LAYER THAT OWNS THE FILE OWNS ITS DIRECTORY. Nothing upstream may
	// create it: doing so would move an unwritable --db path's failure ahead of
	// the profiling surface the boot order opens first, exactly so a wedged or
	// doomed database step stays diagnosable.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: err.Error()},
			"creating the database directory failed: {cause}", logging.Values{"cause": err.Error()})
		return nil, storagef(err, "creating the directory for %q", path)
	}

	// modernc.org/sqlite takes PRAGMAs as _pragma query params. WAL for
	// concurrent readers during a live tail; NORMAL sync is durable under WAL;
	// busy_timeout answers an outside writer (see writer.go), since nothing in
	// this process ever contends with the one write connection.
	//
	// _txlock=immediate makes every Begin() issue BEGIN IMMEDIATE, which is
	// what the WRITE path needs: WriteBatch reads (MAX(write_seq), the write_id
	// probe) before it writes, and under the DEFERRED default such a
	// transaction takes a WAL READ snapshot and only later tries to upgrade to
	// a writer — SQLite refuses to run the busy handler for an upgrade, so a
	// contending writer is an immediate SQLITE_BUSY rather than a wait. Taking
	// the lock at BEGIN removes the upgrade entirely.
	//
	// A PURE READ NEVER TOUCHES THIS DSN — it runs on the read pool below.
	// _txlock is a property of the CONNECTION, so this one reached the read
	// path too and made a page repaint queue for the write lock a producer was
	// holding — and be refused by it. See beginRead in read.go for why a
	// deferred read still pins its watch in the page's own snapshot.
	//
	// wal_autocheckpoint(0): NO COMMIT CHECKPOINTS. The checkpoint is the
	// store's own bulk-class job (checkpoint.go), so an interactive commit
	// never pays for copying pages somebody else appended.
	//
	// journal_size_limit: the -wal file is cut back to this size the next time
	// the log restarts after a checkpoint, rather than staying at whatever
	// high-water a burst or a pinned reader once pushed it to.
	//
	// cache_size and mmap_size: WriteCacheKiB and MmapSizeBytes, at the top of
	// this file, say what they cost and why.
	writeDSN := "file:" + path + "?" + url.Values{
		"_pragma": syncFirstWhenUnsynced(opts, []string{
			"journal_mode(WAL)",
			fmt.Sprintf("busy_timeout(%d)", busyTimeoutMs),
			synchronousPragma(opts),
			"foreign_keys(ON)",
			"wal_autocheckpoint(0)",
			fmt.Sprintf("journal_size_limit(%d)", JournalSizeLimitBytes),
			fmt.Sprintf("cache_size(-%d)", WriteCacheKiB),
			fmt.Sprintf("mmap_size(%d)", MmapSizeBytes),
		}),
		"_txlock": {"immediate"},
	}.Encode()

	// THE READ POOL IS A SEPARATE POOL ON A SEPARATE DSN, and that is the
	// structural half of "a read never waits on a write".
	//
	// `_txlock` is a property of the CONNECTION, so one DSN carrying
	// `immediate` made EVERY transaction a writer — a page repaint queued for
	// the write lock a producer held, and could be refused by it, which is
	// precisely the failure WAL is chosen to remove. `beginRead`'s
	// sql.TxOptions{ReadOnly: true} fixed that per call site, and a per-call-
	// site fix is one forgotten option away from coming back. A pool the write
	// lock is not reachable from cannot forget.
	//
	// `query_only(true)` is the second half: SQLite itself refuses a write
	// statement on this pool, so a read path that grew one is a hard error at
	// the first attempt rather than a silent second writer. It is applied LAST
	// so the pragmas ahead of it are not themselves refused, and
	// `journal_mode` is not among them — the journal mode is a durable
	// property of the FILE that the write handle already established, and
	// setting it needs write access this pool does not have.
	readDSN := "file:" + path + "?" + url.Values{
		"_pragma": {
			fmt.Sprintf("busy_timeout(%d)", busyTimeoutMs),
			"foreign_keys(ON)",
			fmt.Sprintf("cache_size(-%d)", ReadCacheKiB),
			fmt.Sprintf("mmap_size(%d)", MmapSizeBytes),
			"query_only(true)",
		},
	}.Encode()

	// THE CHECKPOINT CONNECTION IS A THIRD DSN, and that is what keeps a slow
	// checkpoint off the writer. SQLite's PASSIVE checkpoint takes the
	// checkpointer lock alone, never the WAL write lock, so it runs beside an
	// open write transaction (TestTheCheckpointConnectionCheckpointsBesideAnOpenWriteTransaction).
	// Run on the write handle, as it used to be, it could only run while
	// holding the one writer, and a 3s copy on a loaded host was 3s in which
	// no producer could commit.
	//
	// `query_only(true)` makes it unable to be a second writer: the PRAGMA is
	// not a write statement, and everything that is one is refused.
	// synchronousPragma is the write handle's setting, so the checkpoint
	// syncs exactly as it did when it ran there.
	checkpointDSN := "file:" + path + "?" + url.Values{
		"_pragma": {
			fmt.Sprintf("busy_timeout(%d)", busyTimeoutMs),
			synchronousPragma(opts),
			"query_only(true)",
		},
	}.Encode()

	clock := opts.Now
	if clock == nil {
		clock = nowMillis
	}

	// THE LOG FIRST: what the others tell a person to do with a kept file is safe
	// only once no log of another database stands beside its new name.
	if err := checkLog(path, log, os.Remove); err != nil {
		return nil, err
	}
	if err := clearRewriteLeftovers(path, log, opts.fileOperations()); err != nil {
		return nil, err
	}
	if err := clearSetAsideNames(path, log, os.Remove); err != nil {
		return nil, err
	}
	dsns := poolDSNs{write: writeDSN, read: readDSN, checkpoint: checkpointDSN}
	d, err := openFirst(dsns, path, log, opts, clock)
	if err == nil {
		return finishOpen(d, log, path, opts)
	}
	// DAMAGE IS BELIEVED ONLY ONCE THE FILES CAN BE READ AND SQLITE SAYS IT AGAIN.
	// A read the drive failed inside a statement (EIO) reaches the caller as
	// SQLITE_CORRUPT, the code of a damaged file, so the first word alone would move
	// a whole database out of its place for one failed read.
	if unreadableDatabase(err) && isRegularFile(path) {
		// The socket is absent while a large file is read, and the second try may
		// fail for another reason, so the first one's word is recorded here.
		log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path},
			"SQLite calls the database damaged, so its files are read to the end and it is opened once more: {cause}", logging.Values{"cause": err.Error()})
		if readErr := readThrough(path); readErr != nil {
			failed := errors.Join(err, readErr)
			log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: failed.Error()},
				"the database could not be opened, and its files are left as they are, because reading them fails: {cause}", logging.Values{"cause": failed.Error()})
			return nil, failed
		}
		said := err
		if d, err = openFirst(dsns, path, log, opts, clock); err == nil {
			log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: said.Error()},
				"the database was called damaged once and opened at the second try, so a read of it failed in passing: {cause}", logging.Values{"cause": said.Error()})
			return finishOpen(d, log, path, opts)
		}
	}

	// A FAILED IN-PLACE INDEX BUILD NEVER REACHES THE NUKE. The database it
	// failed on is one THIS binary created, carrying its rows, and an index is
	// an optimization: discarding the owner's record because a lookup
	// structure could not be added would trade the data for its speed. The
	// failure was recorded once by ensureIndexes, and the open fails with it.
	var indexErr *indexMigrationError
	if errors.As(err, &indexErr) {
		return nil, err
	}

	// ONLY WHAT THIS BINARY CANNOT SERVE LEAVES ITS PLACE, and that is SQLite
	// saying that the file is damaged or no database, or a schema this binary did
	// not create. Every other failure (a full disk, a lock another process holds, a
	// read the drive failed) says nothing about the file. So the open fails, and
	// what is on disk stays.
	//
	// THE RECORDS CANNOT BE PRODUCED AGAIN. The sidecar reads the vendor's
	// transcripts again, but no producer has the stream-plane rows any more, nor a
	// conversation whose transcript the vendor has purged.
	var mismatch *schemaMismatchError
	mismatched := errors.As(err, &mismatch)
	if !mismatched && !unreadableDatabase(err) {
		log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: err.Error()},
			"the database could not be opened, and its files are left as they are, because nothing says that they are damaged: {cause}", logging.Values{"cause": err.Error()})
		return nil, err
	}
	// AND ONLY A REGULAR FILE. Moving whatever happens to sit at an
	// operator-supplied path is how a service loses somebody's data: a symlink or a
	// device at --db is a misconfiguration to report, not a database to replace.
	if !isRegularFile(path) {
		log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: err.Error()},
			"the database path cannot be opened and is not a regular file, so it will not be replaced: {cause}", logging.Values{"cause": err.Error()})
		return nil, err
	}
	superseded := mismatched && supersededVersion(mismatch.version)
	// NOTHING BUT A SUPERSEDED VERSION GOES WHILE A REWRITE'S OLD FILE IS KEPT
	// (rewriteswap.go). That file is what the records can still be repaired from, and
	// the daily look deletes it three days on, when an empty database in the live
	// one's place would long have looked healthy. A superseded version takes it along:
	// neither file is of any use to this binary.
	if kept := path + keptFileSuffix; !superseded {
		if _, statErr := os.Lstat(kept); !errors.Is(statErr, os.ErrNotExist) {
			refused := errors.Join(err, statErr)
			remedy := "repair it from that file, or remove both to start with an empty database"
			if mismatched && mismatch.version > SchemaVersion {
				// A rollback. That file is of the newer version too, and in the
				// live one's place it would be the next to go.
				remedy = "a newer build wrote both, so start that build, or remove both to start with an empty database"
			}
			log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: refused.Error()},
				"the database cannot be used ({cause}), and it is not replaced by an empty one while the file from before its last rewrite is kept as {kept_as}: {remedy}",
				logging.Values{"cause": refused.Error(), "kept_as": kept, "remedy": remedy})
			return nil, storagef(refused, "the database cannot be used, and %q is kept: %s", kept, remedy)
		}
	}
	// NEVER A DROP. Emptying a schema with DROP TABLE walks every page of whatever
	// was in it: a real deploy met an 11.5 GB events.db stamped at a superseded
	// version, and the DROP ran for minutes with the socket absent while the deploy
	// gave up waiting for it and left the rest of the stack un-bounced. Removing or
	// renaming the file is O(1) however large it is.
	if superseded {
		// A SUPERSEDED VERSION IS DELETED, at INFO. A stamp BELOW SchemaVersion is
		// the ordinary outcome of a deploy that bumped the schema, and there is no
		// retention during development (owner ruling 2026-09-13), so this is the
		// documented convention working. Held at warn, every schema bump put a
		// warning in the owner's log for doing exactly what it is supposed to do
		// (found version=5, want version=6, 2026-09-13 16:03:25).
		log.Log(logging.Fields{Operation: "store.db.schema", DatabasePath: path, Table: "schema_meta"},
			"the on-disk schema is a superseded version (found version={found_version} tables={found_tables}, want version={want_version} tables={want_tables}) — removing the database file and its WAL siblings and recreating; the store is nuked, never migrated",
			logging.Values{"found_version": mismatch.version, "found_tables": mismatch.tables, "want_version": SchemaVersion, "want_tables": schemaTables})
		if removeErr := removeDatabaseFiles(path); removeErr != nil {
			log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: removeErr.Error()},
				"removing the superseded database failed: {cause}", logging.Values{"cause": removeErr.Error()})
			return nil, removeErr
		}
	} else if err := setAsideDatabase(log, path, clock(), err, asideFilesFor(opts)); err != nil {
		return nil, err
	}
	// ONLY ONCE. A second failure, over a path with nothing at it, is a real
	// problem — an unwritable directory, a full disk — and is returned.
	d, err = reopenAfterNuke(dsns, path, log, opts, clock)
	if err != nil {
		// THE RECREATE IS THE LAST RESORT, so its failure is stated here rather
		// than left to whatever the caller does with the error: at this point
		// the file that was here has already gone from its place and there is no
		// database at all.
		log.Log(logging.Fields{Operation: "store.db.schema", DatabasePath: path, Table: "schema_meta", Level: "error", ErrorCause: err.Error()},
			"the database could not be recreated at version={version} after the file before it was removed or set aside: {cause}", logging.Values{"version": SchemaVersion, "cause": err.Error()})
		return nil, err
	}
	return finishOpen(d, log, path, opts)
}

// synchronousPragma is the write and checkpoint connections' sync level:
// NORMAL, which is durable under WAL, unless a test run asked for none.
func synchronousPragma(opts Options) string {
	if opts.unsynced {
		return "synchronous(OFF)"
	}
	return "synchronous(NORMAL)"
}

// syncFirstWhenUnsynced moves the sync level to the FRONT of an unsynced
// connection's pragmas: the driver applies them in order, and the WAL
// conversion journal_mode(WAL) commits would otherwise still run at SQLite's
// default FULL, an F_FULLFSYNC that once stalled a test store's open for
// seconds. A durable connection's pragmas keep their production order.
func syncFirstWhenUnsynced(opts Options, pragmas []string) []string {
	if !opts.unsynced {
		return pragmas
	}
	out := []string{synchronousPragma(opts)}
	for _, p := range pragmas {
		if p != synchronousPragma(opts) {
			out = append(out, p)
		}
	}
	return out
}

// reopenAfterNuke is openAt, reached through a variable so a test can construct
// the one failure the filesystem will not hold still for: a recreate that fails
// AFTER the file before it has already left its place. Every path that could
// make the real open fail (a read-only directory, a full disk) also makes the
// unlink fail, which is a different branch, so the record on this one would
// otherwise be untested.
var reopenAfterNuke = openAt

// openFirst is openAt too, for Open's first attempt: a test cannot have a disk
// fill up or a drive fail, nor wait out the bound on another process's lock.
var openFirst = openAt

// unreadableDatabase reports whether err is SQLite saying that the file is no
// database, or a damaged one.
func unreadableDatabase(err error) bool {
	code, _ := sqliteCode(err)
	return code == sqlite3.SQLITE_NOTADB || code == sqlite3.SQLITE_CORRUPT
}

// readThrough reads the database at path and its log to their ends, past SQLite,
// whose code does not tell a read that failed from one that found damage. It is
// called with no connection open: closing a file drops this process's locks on it.
func readThrough(path string) error {
	buffer := make([]byte, 1<<20)
	for _, suffix := range []string{"", "-wal"} {
		file, err := os.Open(path + suffix)
		if suffix != "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return storagef(err, "reading the database's files")
		}
		// The two wrappers hide the shortcuts that would ignore the buffer.
		_, err = io.CopyBuffer(struct{ io.Writer }{io.Discard}, struct{ io.Reader }{file}, buffer)
		if err := errors.Join(err, file.Close()); err != nil {
			return storagef(err, "reading %q", path+suffix)
		}
	}
	return nil
}

// finishOpen records the ready state. It is the one exit both the first attempt
// and the post-nuke attempt take.
func finishOpen(d *DB, log *logging.Logger, path string, opts Options) (*DB, error) {
	d.wal.kick = make(chan struct{}, 1)
	d.beginWALCount()
	log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path},
		"SQLite database ready schema_version={schema_version} slow_query_threshold_ms={slow_query_threshold_ms} bulk_base_ms={bulk_base_ms} bulk_per_row_ms={bulk_per_row_ms}",
		logging.Values{"schema_version": SchemaVersion, "slow_query_threshold_ms": opts.SlowQuery.Milliseconds(), "bulk_base_ms": d.bulkBase.Milliseconds(), "bulk_per_row_ms": d.bulkPerRow.Milliseconds()})
	return d, nil
}

// poolDSNs are the three DSNs a store opens its file on: the one write
// connection, the read pool, and the checkpoint connection.
type poolDSNs struct {
	write, read, checkpoint string
	// inMemory is a database without a file, which only a unit test has (memory.go).
	inMemory bool
}

// openAt opens the handle and brings it to SchemaVersion, closing the handle if
// either step fails so the caller may remove the file underneath it.
func openAt(dsns poolDSNs, path string, log *logging.Logger, opts Options, clock func() int64) (*DB, error) {
	monotonic := opts.Clock
	if monotonic == nil {
		monotonic = time.Now
	}
	// ONE WRITE CONNECTION, ENFORCED BY THE POOL AS WELL AS BY THE GATE. The
	// gate (writer.go) is what a queued caller waits on and what reports its
	// wait; this is what makes a second write connection unrepresentable, so
	// nothing that bypassed the gate could quietly recreate the contention.
	sqldb, err := openPool(dsns.write, 1, fmt.Sprintf("%q", path))
	if err != nil {
		return nil, err
	}
	bulkBase := opts.BulkBase
	if bulkBase == 0 {
		bulkBase = DefaultBulkBase
	}
	bulkPerRow := opts.BulkPerRow
	if bulkPerRow == 0 {
		bulkPerRow = DefaultBulkPerRow
	}
	ledgerRetention := opts.LedgerRetentionBytes
	if ledgerRetention == 0 {
		ledgerRetention = DefaultLedgerRetentionBytes
	}
	open := newOpenBlocks()
	d := &DB{
		sql:        sqldb,
		log:        log,
		slowQuery:  opts.SlowQuery,
		bulkBase:   bulkBase,
		bulkPerRow: bulkPerRow,
		now:        clock,
		clock:      monotonic,
		bulk:       resolveBulkBounds(opts),

		ledgerRetention: ledgerRetention,
		metrics:         newStoreMetrics(open),
		path:            path,
		dsns:            dsns,
		files:           opts.fileOperations(),
		open:            open,
	}
	// The descriptor goes after the connection (syncDatabaseFile). Its failure is
	// recorded here, because what the caller records depends on err alone.
	fail := func(err error) (*DB, error) {
		sqldb.Close()                        //nolint:errcheck // the open already failed
		d.recordClose(d.closeDatabaseFile()) //nolint:errcheck // recorded here; the caller has the open's own failure
		return nil, err
	}
	if err := d.makeWALModeLast(); err != nil {
		return fail(err)
	}
	if err := d.ensureSchema(context.Background(), path); err != nil {
		return fail(err)
	}
	if err := d.beginMarkLife(context.Background()); err != nil {
		return fail(err)
	}

	// THE READ POOL AND THE CHECKPOINT CONNECTION OPEN AFTER THE SCHEMA EXISTS,
	// because `query_only` would refuse the DDL that creates it and because a
	// pool opened against a file this binary is about to unlink would hold a
	// handle to the discarded inode.
	readdb, ckptdb, err := openReadPools(dsns, path)
	if err != nil {
		return fail(err)
	}
	d.read = newReadPool(readdb)
	d.ckpt = ckptdb
	return d, nil
}

// openReadPools opens the read pool and the checkpoint connection on a file
// whose schema exists.
func openReadPools(dsns poolDSNs, path string) (read, ckpt *sql.DB, err error) {
	if read, err = openPool(dsns.read, 0, fmt.Sprintf("the read pool on %q", path)); err != nil {
		return nil, nil, err
	}
	if ckpt, err = openPool(dsns.checkpoint, 1, fmt.Sprintf("the checkpoint connection on %q", path)); err != nil {
		read.Close() //nolint:errcheck // the open already failed
		return nil, nil, err
	}
	return read, ckpt, nil
}

// openPool is the ONE way a database/sql pool is opened on this store's file:
// it opens the DSN, caps the pool at maxOpen connections (zero leaves it
// uncapped), and proves the pool with a Ping, closing it again if the Ping
// fails so a failed open never leaves a handle behind. `what` names the pool in
// the error.
func openPool(dsn string, maxOpen int, what string) (*sql.DB, error) {
	pool, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, storagef(err, "opening %s", what)
	}
	if maxOpen > 0 {
		pool.SetMaxOpenConns(maxOpen)
	}
	if err := pool.Ping(); err != nil {
		pool.Close() //nolint:errcheck // the open already failed
		return nil, storagef(err, "pinging %s", what)
	}
	return pool, nil
}

// isRegularFile reports whether the path is an ordinary file this store may
// replace. A directory, a device, a symlink to either — anything that is not a
// plain file — is somebody else's, and is never moved or removed.
func isRegularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// removeDatabaseFiles removes the database and the two WAL siblings SQLite
// keeps beside it.
//
// THE SIBLINGS MUST GO TOO. A -wal or -shm left behind belongs to the file that
// was just deleted, and SQLite opening a fresh database next to a stale WAL is
// how a "recreated" store comes up carrying fragments of the one it replaced.
func removeDatabaseFiles(path string) error {
	// The file kept from before a rewrite is of a version at least as old, and it
	// goes FIRST: a start that found it without a live file would refuse to begin
	// (clearRewriteLeftovers). The log goes before the database for the same reason
	// (checkLog).
	for _, name := range []string{path + keptFileSuffix, path + "-wal", path + "-shm", path} {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return storagef(err, "removing the superseded database file %q", name)
		}
	}
	return nil
}

// Close closes the underlying handle.
// EVERY POOL IS CLOSED, AND NO FAILURE IS SWALLOWED. The read pool and the
// checkpoint connection are closed first because neither ever writes; the
// write handle is closed even if either fails, so their fault cannot leave
// the writer's file handle open, and the first error is the one reported.
func (d *DB) Close() error {
	d.log.LogVerbose(logging.Fields{Operation: "store.db.close"}, "closing SQLite database", nil)
	var firstErr error
	keep := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	if d.read != nil {
		keep(d.closePool(d.read.current(), logsite.Msg("closing the SQLite read pool failed: {cause}"), "closing the read pool"))
	}
	if d.ckpt != nil {
		keep(d.closePool(d.ckpt, logsite.Msg("closing the SQLite checkpoint connection failed: {cause}"), "closing the checkpoint connection"))
	}
	keep(d.closePool(d.sql, logsite.Msg("closing SQLite database failed: {cause}"), "closing the database"))
	// THE STORE'S OWN DESCRIPTORS CLOSE LAST, after every SQLite connection has,
	// so their close cannot release a lock SQLite still holds (see readWAL
	// and syncDatabaseFile).
	keep(d.recordClose(d.closeWALIndex()))
	keep(d.recordClose(d.closeDatabaseFile()))
	keep(d.releaseReplaced())
	if firstErr != nil {
		return firstErr
	}
	d.log.Log(logging.Fields{Operation: "store.db.close"}, "SQLite database closed", nil)
	return nil
}

// closeWALIndex closes the store's own -shm descriptor, if it is open. readWAL
// says when that is safe.
func (d *DB) closeWALIndex() error { return d.closeDescriptor(&d.wal.shm, "the WAL-index descriptor") }

// closeDatabaseFile closes the store's own descriptor on the database file, if
// it is open. syncDatabaseFile says when that is safe.
func (d *DB) closeDatabaseFile() error {
	return d.closeDescriptor(&d.dbFile, "the database file's descriptor")
}

// closeDescriptor closes one of the store's own descriptors and forgets it. It
// records nothing: a swap's failure is recorded once, where the rewrite ends.
func (d *DB) closeDescriptor(held **os.File, name string) error {
	f := *held
	if f == nil {
		return nil
	}
	*held = nil
	if err := f.Close(); err != nil {
		return storagef(err, "closing %s failed", name)
	}
	return nil
}

// recordClose records the failure of a descriptor's close, for a caller whose own
// caller does not, and hands it back.
func (d *DB) recordClose(err error) error {
	if err != nil {
		d.log.Log(logging.Fields{Operation: "store.db.close", Level: "error", ErrorCause: err.Error()},
			"letting go of the store's own descriptor failed: {cause}", logging.Values{"cause": err.Error()})
	}
	return err
}

// closePool closes one of the store's handles, recording a failure once at
// error and returning it as a storage failure. `logged` names the close in the
// record, `wrapped` in the returned error.
func (d *DB) closePool(pool *sql.DB, logged logsite.Message, wrapped string) error {
	closeHandle := d.closeHandle
	if closeHandle == nil {
		closeHandle = (*sql.DB).Close
	}
	if err := closeHandle(pool); err != nil {
		d.log.LogMessage(logging.Fields{Operation: "store.db.close", Level: "error", ErrorCause: err.Error()},
			logged, logging.Values{"cause": err.Error()})
		return storagef(err, "%s", wrapped)
	}
	return nil
}

// entryRunPositionDDL is the index a bash run's rows are read by. IT HOLDS NOTHING
// BUT ROWS WITH A RUN: every other row used to take a place in it that no
// statement could ask for, which was one page of nearly every commit. A database
// from before that has the full index until its next rewrite (reformedIndexes).
const entryRunPositionDDL = `CREATE INDEX entry_run_position ON entry(run_id, position) WHERE run_id IS NOT NULL`

// schemaDDL is the WHOLE schema, and it is the only DDL in this package.
//
// NO `IF NOT EXISTS` ANYWHERE, on purpose: this statement only ever runs
// against a database that was just emptied, and a CREATE that silently
// tolerated an existing object is exactly how two binaries end up believing
// they share a shape they do not.
//
// THE ONE EXCEPTION IS lineageIndexes, below: indexes added after a schema
// version shipped, applied IN PLACE to a matching database rather than by a
// version bump that would nuke it.
const schemaDDL = `
CREATE TABLE entry (
  position             INTEGER PRIMARY KEY AUTOINCREMENT,
  upsert_key           TEXT    NOT NULL UNIQUE,
  write_id             TEXT    NOT NULL UNIQUE,
  write_seq            INTEGER NOT NULL,
  plane                INTEGER NOT NULL,
  kind                 TEXT    NOT NULL,
  book_agent_id        TEXT,
  run_id               TEXT,
  top_level            TEXT,
  frame                BLOB    NOT NULL,
  first_inserted_at_ms INTEGER NOT NULL,
  last_written_at_ms   INTEGER NOT NULL
);
CREATE INDEX entry_book_position  ON entry(book_agent_id, position);
CREATE INDEX entry_book_write_seq ON entry(book_agent_id, write_seq);
CREATE INDEX entry_write_seq      ON entry(write_seq);
` + entryRunPositionDDL + `;

CREATE TABLE agent (
  agent_id              TEXT PRIMARY KEY,
  spawned_by_agent      TEXT,
  spawned_by_workflow   TEXT,
  description           TEXT,
  prompt_text           TEXT,
  subagent_type         TEXT,
  requested_name        TEXT,
  requested_model       TEXT,
  spawn_depth           INTEGER,
  working_dir           TEXT,
  transcript_suppressed INTEGER,
  isolation             TEXT,
  forked_from_caller    INTEGER,
  started_at_ms         INTEGER NOT NULL,
  ended_at_ms           INTEGER,
  terminal              BLOB
);
CREATE INDEX agent_live ON agent(ended_at_ms);

CREATE TABLE workflow (
  run_agent_id  TEXT PRIMARY KEY,
  spawner_agent TEXT,
  origin_unit   TEXT,
  name          TEXT,
  script        BLOB,
  resumed_from  TEXT,
  placement     TEXT,
  started_at_ms INTEGER NOT NULL,
  ended_at_ms   INTEGER,
  terminal      BLOB
);
CREATE INDEX workflow_live ON workflow(ended_at_ms);

-- detached_work holds THE JOIN AND NOTHING ELSE.
--
-- The announcement itself is a PAGE LINE of the announcing agent's book, and
-- that page line is the one copy of what was announced: the spool path, the
-- readability, the detach cause, the timeout. Unpacking any of it here as well
-- would give the same fact two homes that can disagree, and the store would be
-- re-deriving conversation content it is not entitled to interpret. What is
-- left is exactly what the store itself filters and joins on: the handle, the
-- kind, the origin unit a terminal closes the row through, the announcing
-- agent, and the terminal columns.
CREATE TABLE detached_work (
  work_id         TEXT PRIMARY KEY,
  kind            TEXT NOT NULL,
  origin_unit     TEXT,
  owner_agent     TEXT,
  announced_at_ms INTEGER NOT NULL,
  ended_at_ms     INTEGER,
  terminal        BLOB    -- as written, never compressed: recordedEnding reads it, and must follow if that changes
);
CREATE INDEX detached_work_origin ON detached_work(origin_unit);
CREATE INDEX detached_work_live   ON detached_work(ended_at_ms);

-- vendor_task pairs a subagent's VENDOR TASK LOCATOR (the <id> of
-- agent-<id>.jsonl, and the stream's task_id) with the agent it names (the
-- spawning call's tool_use_id, the cross-plane minting rule). The sidecar
-- writes it with the agent's rows (EntryBatch.agent_locators); the shim reads
-- it through GetAgentByVendorTask when a resume names the call that woke the
-- agent rather than the spawn. One row per (locator, agent), so a re-stated
-- pairing is absorbed and a locator paired with two agents stays visible to
-- the lookup, which refuses it rather than choosing.
CREATE TABLE vendor_task (
  vendor_task_id TEXT    NOT NULL,
  agent_id       TEXT    NOT NULL,
  recorded_at_ms INTEGER NOT NULL,
  PRIMARY KEY (vendor_task_id, agent_id)
);

CREATE TABLE cursor (
  file_id       TEXT PRIMARY KEY,
  path          TEXT    NOT NULL,
  offset        INTEGER NOT NULL,
  carry         BLOB,
  updated_at_ms INTEGER NOT NULL
);

-- write_ledger answers "has this write_id already been applied?" FOR THE
-- WRITES THE entry ROW CANNOT ANSWER FOR, and is RETAINED ONLY AS LONG AS
-- SOMEBODY CAN STILL ASK. A stream-plane write of a numbered batch is not here
-- while entry.write_id names it; it is added when another write displaces it,
-- unless it was progress (displaced.go). Every write of a batch nobody
-- numbered, and every file-plane write, is added as it lands. source_file_id and
-- source_offset are the batch's own cursor_advance — the file the rows were
-- read from and the offset the producer's NEXT read starts at, which is above
-- every offset the batch covered. They are what lets the sweep decide a row is
-- further behind its file's committed cursor than the sidecar's boot rewind can
-- ever reach. NULL for a write with no file behind it (stream plane, or a batch
-- that advanced no cursor), and a NULL row is never pruned. See prune.go.
CREATE TABLE write_ledger (
  write_id       TEXT    PRIMARY KEY,
  upsert_key     TEXT    NOT NULL,
  write_seq      INTEGER NOT NULL,
  applied_at_ms  INTEGER NOT NULL,
  source_file_id TEXT,
  source_offset  INTEGER
);
CREATE INDEX write_ledger_source ON write_ledger(source_file_id, source_offset);

-- residue_shapes is the catalog of key structures observed on lines NO
-- PRODUCER STORED (owner ruling 2026-09-13). A residue line the sidecar no
-- longer persists takes its bytes out of the store with it, and with them the
-- only evidence the vendor emits that line at all; one row per distinct
-- recursive key structure keeps the vendor's API discoverable at a cost that
-- does not grow with traffic.
--
-- THE TABLE HOLDS STRUCTURE, NOT CONTENT. key_structure is the canonical
-- rendering the hash was taken over -- key names and scalar TYPES, every value
-- dropped. first_example is the one verbatim line, written once on the insert
-- and never replaced, because a shape nobody can read an example of is a shape
-- nobody can act on.
--
-- NO RETENTION RULE, by ruling: the row count is bounded by the number of
-- distinct shapes a vendor emits, not by traffic, so there is nothing here for
-- a sweep to remove.
CREATE TABLE residue_shapes (
  shape_hash    TEXT PRIMARY KEY,
  kind          TEXT    NOT NULL,
  key_structure TEXT    NOT NULL,
  first_example BLOB,
  first_seen_ms INTEGER NOT NULL,
  last_seen_ms  INTEGER NOT NULL,
  count         INTEGER NOT NULL
);
CREATE INDEX residue_shapes_kind      ON residue_shapes(kind, last_seen_ms);
CREATE INDEX residue_shapes_last_seen ON residue_shapes(last_seen_ms);

CREATE TABLE schema_meta (version INTEGER NOT NULL);
`

// lineageIndexes are the indexes the session-lineage walk (sessionLineageCTE
// in live.go) seeks by. Each is AN OPTIMIZATION and nothing else: no answer
// changes with or without it, only how SQLite finds the rows.
//
// WHY THEY EXIST. Without them SQLite answered every GetLiveWork by building
// four AUTOMATIC indexes — one per spawn or owner column the recursive step
// joins on — from a full scan of the table, rebuilt on EVERY run and thrown
// away after it: 264-498ms per call in the owner's log (2026-09-24/25,
// statement=live_work over its 250ms budget), for an answer that is usually
// empty. With them each recursive step is a seek.
//
// WHY THEY ARE HERE AND NOT IN schemaDDL. They were added after SchemaVersion 7
// shipped, and a version bump nukes the database. An index is not a shape
// change — it holds nothing a query can observe — so ensureIndexes builds any
// missing one IN PLACE with `CREATE INDEX IF NOT EXISTS`, on a fresh database
// and on the owner's existing one alike. The statements are idempotent, so a
// database that already carries them is left exactly as it is.
var lineageIndexes = []struct{ name, ddl string }{
	// OPTIMIZATION: the lineage's subagent step, `agent.spawned_by_agent =
	// lineage.agent_id`, seeks here instead of building an automatic index
	// over every agent row on every live-work read.
	{"agent_spawned_by_agent", `CREATE INDEX IF NOT EXISTS agent_spawned_by_agent ON agent(spawned_by_agent)`},
	// OPTIMIZATION: both workflow steps of the lineage end in
	// `agent.spawned_by_workflow = <workflow or announcement id>`, which seeks
	// here instead of building an automatic index per read.
	{"agent_spawned_by_workflow", `CREATE INDEX IF NOT EXISTS agent_spawned_by_workflow ON agent(spawned_by_workflow)`},
	// OPTIMIZATION: the lineage's workflow-row step, `workflow.spawner_agent =
	// lineage.agent_id`, seeks here instead of building an automatic index
	// per read.
	{"workflow_spawner_agent", `CREATE INDEX IF NOT EXISTS workflow_spawner_agent ON workflow(spawner_agent)`},
	// OPTIMIZATION: the lineage's announcement step AND the live-work detached
	// listing both join `detached_work.owner_agent = lineage.agent_id`, which
	// seeks here instead of building an automatic index per read.
	{"detached_work_owner_agent", `CREATE INDEX IF NOT EXISTS detached_work_owner_agent ON detached_work(owner_agent)`},
}

// inPlaceTables are the tables added without a SchemaVersion bump, built IN
// PLACE on a matching database exactly as lineageIndexes are, because a version
// bump nukes the owner's database.
//
// A TABLE IS NUKE-WORTHY ONLY WHEN IT CHANGES A SHAPE THAT IS ALREADY THERE.
// These add a shape nothing on disk has, next to the rows that are, so the rows
// already stored keep every meaning they had: a database that predates one
// simply has no bookkeeping in it yet, and each table's reader states what that
// absence means. The statements are idempotent (`CREATE TABLE IF NOT EXISTS`);
// a fresh database gets them in createSchema's own transaction, and nothing
// here is ever altered, dropped or rewritten.
//
// WHY THIS ONE COULD NOT BE A VERSION BUMP. cursor_conversion exists so a
// conversion change heals the stored rows it made wrong (owner ruling
// 2026-09-27: the stale rows go and nothing else changes). Nuking the database
// would also throw away every stream-plane row the shim wrote live — asks,
// stream-only frames — which no producer can rebuild.
//
// A TABLE MAY CARRY A BACKFILL, run in the SAME transaction as its create and
// only then: the statement that gives the rows already stored the bookkeeping
// the table would have held had it existed when they were written. A fresh
// database runs it too, over no rows. It never runs against a database that
// already carries the table, so it is a one-time step per database.
// A TABLE WHOSE BOOKKEEPING LIVES INSIDE THE STORED FRAMES carries its backfill
// as Go instead (`backfillRows`): SQL cannot open a frame, so the rows are
// read and decoded in the same transaction as the create. It runs exactly when
// a SQL backfill would.
//
// A BUILD THAT DOES NOT KNOW A TABLE KEEPS THE DATABASE, and leaves the table
// alone. A failed deploy puts the previous build back onto a database the new
// one has already added its table to, and recreating the database there would
// lose every stream-plane row. So two things must hold of every table added
// here, and adding one is the moment to check them:
//   - the build before it must read and write the other tables correctly
//     without it, whatever the new build had already stored in them;
//   - its own reader must survive rows written while an older build ran. The
//     table is on disk by then, so its backfill does not run a second time.
//
// NO TABLE HERE MAY BE `WITHOUT ROWID`, nor any other table of this database.
// The rewrite that copies the live database into a compact file learns which
// rows changed under it by their rowid, and SQLite reports 0 for every row of a
// table that has none. The rewrite would have to refuse the database, and the
// file would never shrink.
var inPlaceTables = []struct {
	name, ddl, backfill string
	backfillRows        func(context.Context, *sql.Tx) error
}{
	// THE FILE PLANE'S CONVERSION BOOKKEEPING, one row per cursor (store.v1
	// CursorConversion): the conversion version every byte below the cursor's
	// offset was converted under, and — while a re-derivation is in progress —
	// the offset the older conversion had read to (NULL when none is). It rides
	// the cursor advance's own transaction (upsertCursor). A cursor with NO row
	// here was written before conversion versions existed and is served with
	// the conversion unset, which the reader reads as version 0.
	{"cursor_conversion", `CREATE TABLE IF NOT EXISTS cursor_conversion (
  file_id         TEXT    PRIMARY KEY,
  version         INTEGER NOT NULL,
  healing_through INTEGER
)`, "", nil},
	// THE CONVERSATION PLACE EVERY BOOK IS ORDERED BY (conversation.v1
	// ConversationPlace), one row per row that has a book: the `entry` row at
	// `position`, its book (copied, because the page order is an index over
	// book-then-place and an index cannot span two tables), the place, and
	// whether a producer STATED it (`recorded` = 1: the row's first stated
	// StoreEntry.place) or the store's first-insert receipt instant stands in
	// (`recorded` = 0: `entry.first_inserted_at_ms`, ordinal 0). It is THE ONE
	// HOME of the served place: every page, catch-up, replay and live line reads
	// its place arm from here, and placeRow (write.go) is the one writer, in the
	// transaction of the write that decided it.
	//
	// WHY IN PLACE AND NOT A VERSION BUMP: a bump nukes the owner's database,
	// and with it every stream-plane row the shim wrote live, which no producer
	// can rebuild.
	//
	// THE BACKFILL'S STAND-IN FOR A ROW STORED BEFORE PLACES EXISTED IS EXACT.
	// Such a row was written by a producer that stated no place (the field did
	// not exist), so its served arm is `received_place`, and its receipt instant
	// is not a guess: `entry.first_inserted_at_ms` has recorded every row's
	// first-insert instant since the table existed, and no upsert rewrites it.
	// The file plane's next re-derivation states the recorded place of every
	// row it re-reads, and the row takes it then (the first stated place).
	{"entry_place", `CREATE TABLE IF NOT EXISTS entry_place (
  position      INTEGER PRIMARY KEY,
  book_agent_id TEXT    NOT NULL,
  at_ms         INTEGER NOT NULL,
  ordinal       INTEGER NOT NULL,
  recorded      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS entry_place_book_order ON entry_place(book_agent_id, at_ms, ordinal, position)`,
		`INSERT INTO entry_place (position, book_agent_id, at_ms, ordinal, recorded)
  SELECT position, book_agent_id, first_inserted_at_ms, 0, 0 FROM entry WHERE book_agent_id IS NOT NULL`, nil},
	// THE SHELL RUN CLAIMS (store.v1 ShellRunClaim): the vendor's task id —
	// the name of a detached shell's spool — paired with the run, as the shim
	// read both off the vendor's task stream (EntryBatch.shell_run_claims). The
	// sidecar reads them back through GetShellRunClaims to claim a spool no
	// transcript line claimed. One row per (task id, run), so a re-stated claim
	// is absorbed and a task id claimed by two runs stays visible to the
	// reader, which refuses it rather than choosing. A database that predates
	// the table simply holds no claims, which reads as "no claim yet".
	{"shell_run_claim", `CREATE TABLE IF NOT EXISTS shell_run_claim (
  vendor_task_id TEXT    NOT NULL,
  run_id         TEXT    NOT NULL,
  recorded_at_ms INTEGER NOT NULL,
  PRIMARY KEY (vendor_task_id, run_id)
)`, "", nil},
	// THE PROMPT LINE OF EVERY TURN, by book and turn: the index a page's turn
	// heads are read through (turnhead.go). One row per page line whose item is
	// a prompt and whose row is stamped with a turn, at the row's position.
	// writeTurnPrompt is its one writer, in the write's own transaction.
	//
	// WHY IN PLACE AND NOT A VERSION BUMP: as for entry_place, a bump nukes the
	// owner's database and every stream-plane row in it.
	//
	// ITS BACKFILL DECODES THE STORED FRAMES, because the turn and the item arm
	// live only there (the frame is a blob the store never unpacks into DDL);
	// backfillTurnPrompts reads every page line once, in the create's own
	// transaction.
	{turnPromptTable, turnPromptDDL, "", backfillTurnPrompts},
	// EVERY PAGE LINE STAMPED WITH A TURN, by book, turn and place: the index a
	// turn head's `between` is answered through (turnhead.go). One row per page
	// line whose row is stamped with a turn, its place copied from entry_place
	// by the same write. writeTurnLine is its one writer, in the write's own
	// transaction.
	//
	// WHY IN PLACE AND NOT A VERSION BUMP: as for entry_place.
	//
	// ITS BACKFILL DECODES THE STORED FRAMES, as turn_prompt's does, and reads
	// each row's place from entry_place, which is built before it.
	{turnLineTable, turnLineDDL, "", backfillTurnLines},
	// THE DELIVERY INDEX (peerdelivery.go): which book holds each
	// cross-session message, by its delivery id. One row per page line holding
	// an inter-session peer message that states one. writePeerDelivery is its
	// one writer, in the write's own transaction.
	//
	// WHY IN PLACE AND NOT A VERSION BUMP: as for entry_place.
	//
	// ITS BACKFILL DECODES THE STORED FRAMES, as turn_prompt's does: the
	// delivery id lives only inside them.
	{peerDeliveryTable, peerDeliveryDDL, "", backfillPeerDeliveries},
	// THE ASK INDEX (openask.go): every page line recording an ask, and
	// whether the ask is still open. One row per such line. writeAskLine is
	// its one writer, in the write's own transaction.
	//
	// WHY IN PLACE AND NOT A VERSION BUMP: as for entry_place.
	//
	// ITS BACKFILL DECODES THE STORED FRAMES, as peer_delivery's does, so an
	// ask a shim left open before the table existed is answered too.
	{askLineTable, askLineDDL, "", backfillAskLines},
	// WHERE EACH FILE'S KEEP-ALIVE LINES BEGIN, AND THE OFFSET THAT SET IS
	// COMPLETE TO (cursorkeepalive.go; store.v1 CursorKeepalive). One row each
	// per cursor whose advances state the set. The advance's own transaction
	// writes both, and both go with the cursor's row.
	//
	// WHY IN PLACE AND NOT A VERSION BUMP: as for entry_place. A database that
	// predates them holds no set, so every cursor is served without one and its
	// reader reads the whole prefix once.
	//
	// ACROSS A ROLLBACK the build before leaves both alone and moves the cursor
	// without them. The offset the set is complete to then differs from the
	// cursor's, and that difference is what keeps the stale set from being
	// served when this build returns.
	{cursorKeepaliveTable, cursorKeepaliveDDL, "", nil},
	{cursorKeepaliveThroughTable, cursorKeepaliveThroughDDL, "", nil},
	// EACH WRITER'S HIGHEST COMMITTED BATCH AND THE ANSWER IT WAS GIVEN
	// (writerbatch.go; store.v1 WriterBatch), one row per writer, which is one
	// shim process. recordBatchWriter is its one writer, in the batch's own
	// transaction.
	//
	// WHY IN PLACE AND NOT A VERSION BUMP: as for entry_place. A database that
	// predates the table holds no writer, which reads as "nothing of this
	// writer is committed yet", and every write it holds is in the ledger.
	//
	// ACROSS A ROLLBACK the build before leaves the table alone and records
	// every write as it lands. A number it did not see is then higher than the
	// row's, so the batch is judged write by write and the ledger answers.
	{batchWriterTable, batchWriterDDL, "", nil},
}

// indexMigrationError is a failure to build a missing lineage index or
// in-place table. It is a storage failure (it wraps ErrStorage through its
// cause), and it is its own type so Open can tell it apart from a file it
// should discard: the database it failed on is one this binary created, and is
// never nuked for it.
type indexMigrationError struct{ err error }

func (e *indexMigrationError) Error() string { return e.err.Error() }
func (e *indexMigrationError) Unwrap() error { return e.err }

// schemaTables is the exact table set schemaDDL produces, sorted. It is
// compared against what is on disk so a database carrying the RIGHT version
// stamp on the WRONG shape — a half-applied create, a hand-edited file, a
// binary that crashed between DROP and CREATE — is set aside rather than trusted.
// A database that lacks one of these is that shape. One that holds a table
// besides them is not (compareTables).
var schemaTables = []string{"agent", "ask_line", "batch_writer", "cursor", "cursor_conversion", "cursor_keepalive", "cursor_keepalive_through", "detached_work", "entry", "entry_place", "peer_delivery", "residue_shapes", "schema_meta", "shell_run_claim", "turn_line", "turn_prompt", "vendor_task", "workflow", "write_ledger"}

// compareTables sets a database's tables against the ones this build knows.
//
// MISSING are the tables this build cannot serve without and the database does
// not hold; one of them makes the file a shape this build did not create. An
// in-place table is never among them, because a database this build created may
// still lack one, and ensureInPlaceTables adds it.
//
// UNKNOWN are the tables this build has never heard of. They do not make the
// file foreign: under this build's own SchemaVersion they can only be in-place
// tables a LATER build added, which a rollback leaves behind.
func compareTables(onDisk []string) (missing, unknown []string) {
	for _, table := range schemaTables {
		if !contains(onDisk, table) && !isInPlaceTable(table) {
			missing = append(missing, table)
		}
	}
	for _, table := range onDisk {
		if !contains(schemaTables, table) {
			unknown = append(unknown, table)
		}
	}
	return missing, unknown
}

// isInPlaceTable reports whether NAME is one of inPlaceTables.
func isInPlaceTable(name string) bool {
	for _, table := range inPlaceTables {
		if table.name == name {
			return true
		}
	}
	return false
}

// supersededVersion reports whether an on-disk stamp names a schema THIS
// binary superseded: any version below its own, and not the 0 of a database
// that carries no `schema_meta` at all (somebody else's file, never a version
// of ours). It is what separates the ordinary deploy-time bump from a database
// this binary has no account of.
func supersededVersion(onDisk int) bool { return onDisk > 0 && onDisk < SchemaVersion }

// schemaMismatchError is an on-disk shape this binary did not create. It is
// NOT a storage failure and nothing outside Open ever sees it: it is the signal
// that carries what was found up to the one layer that owns the file, so that
// layer can take the file out of the way.
//
// IT DOES NOT WRAP ErrStorage. Nothing is wrong with the database; it is simply
// somebody else's, and classing it as a storage fault would put a routine
// version bump in the same bucket as a full disk.
type schemaMismatchError struct {
	version int
	tables  []string
}

func (e *schemaMismatchError) Error() string {
	return fmt.Sprintf("on-disk schema version %d tables %v was not created by this binary (want version %d tables %v)",
		e.version, e.tables, SchemaVersion, schemaTables)
}

// errRecordsKept is an empty or missing database beside the file kept from
// before its last rewrite.
var errRecordsKept = errors.New("the file from before the last rewrite still holds the records: give it the database's name, with no log beside it, or remove it to start with an empty database")

// ensureSchema brings the database to SchemaVersion, or reports that the file
// underneath it has to go.
//
// THERE IS NO MIGRATION AND THERE IS NO BACKFILL. That is a decision for the time
// of development (owner ruling 2026-09-13), and not because the rows are worth
// nothing: the stream-plane rows, and every conversation whose transcript the
// vendor has purged, exist nowhere else. Writing an ALTER here would be the first
// half of a compatibility surface the whole design exists to not have.
//
// AND THERE IS NO DROP EITHER. This function does not empty a foreign database
// in place: DROP TABLE walks every page of whatever it discards, which on a
// large events.db is minutes of boot with no socket. It returns a
// schemaMismatchError and Open unlinks or renames the file, which costs the same
// whatever the file weighs.
func (d *DB) ensureSchema(ctx context.Context, path string) error {
	current, tables, err := d.inspectSchema(ctx)
	if err != nil {
		// Open records it, with what it makes of it.
		return err
	}
	missing, unknown := compareTables(tables)
	if current == SchemaVersion && len(missing) == 0 {
		if len(unknown) != 0 {
			// A LATER BUILD WAS HERE, and a failed deploy put this one back. Its
			// tables stand beside the rows this build reads and change none of
			// them, so they are named and left alone (inPlaceTables).
			d.log.Log(logging.Fields{Operation: "store.db.schema", DatabasePath: path, Table: "sqlite_master"},
				"the database holds tables this build does not know, and they are left alone unknown_tables={unknown_tables} version={version}",
				logging.Values{"unknown_tables": unknown, "version": current})
		}
		d.log.LogVerbose(logging.Fields{Operation: "store.db.schema", DatabasePath: path, Table: "schema_meta"},
			"schema already current version={version}", logging.Values{"version": current})
		if err := d.ensureInPlaceTables(ctx, path, tables); err != nil {
			return err
		}
		return d.ensureIndexes(ctx, path)
	}
	// AN EMPTY FILE IS A FIRST CREATE, NOT A NUKE. Every fresh store — every
	// launch on a new machine, every test process, and every reopen after Open
	// removed a superseded file — arrives here with no tables at all, and
	// warning about it would bury the one case that genuinely deserves the
	// weight: a shape this binary did not create leaving its place with whatever
	// was in it. Open records that, because Open is what moves it.
	if len(tables) != 0 {
		return &schemaMismatchError{version: current, tables: tables}
	}
	// AN EMPTY FILE BESIDE A KEPT ONE IS NO FIRST CREATE. Any tool that opens a
	// missing database leaves an empty one, and a store that served it would look
	// healthy on the day the kept file, with every record, is deleted.
	kept := path + keptFileSuffix
	if _, err := os.Lstat(kept); !errors.Is(err, os.ErrNotExist) {
		// Open records it, as it does every failure that is not the file's.
		return storagef(errors.Join(errRecordsKept, err), "the database is empty, and no new one is made in it while %q is there", kept)
	}
	d.log.Log(logging.Fields{Operation: "store.db.schema", DatabasePath: path, Table: "schema_meta"},
		"no schema on disk; creating it at version={version} tables={tables}", logging.Values{"version": SchemaVersion, "tables": schemaTables})
	if err := d.createSchema(ctx); err != nil {
		// Open records this one too.
		return err
	}
	d.log.Log(logging.Fields{Operation: "store.db.schema", DatabasePath: path, Table: "schema_meta"},
		"schema created at version={version}", logging.Values{"version": SchemaVersion})
	return nil
}

// inspectSchema reports the stamped version (0 when there is none) and the
// user tables present, sorted.
func (d *DB) inspectSchema(ctx context.Context) (int, []string, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return 0, nil, storagef(err, "listing tables")
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close() //nolint:errcheck // the scan already failed
			return 0, nil, storagef(err, "scanning a table name")
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close() //nolint:errcheck // the iteration already failed
		return 0, nil, storagef(err, "iterating table names")
	}
	if err := rows.Close(); err != nil {
		return 0, nil, storagef(err, "closing the table listing")
	}
	sort.Strings(tables)

	if !contains(tables, "schema_meta") {
		return 0, tables, nil
	}
	var stamped any
	err = d.sql.QueryRowContext(ctx, `SELECT version FROM schema_meta LIMIT 1`).Scan(&stamped)
	// The table exists and claims nothing. Unstamped is not current.
	if errors.Is(err, sql.ErrNoRows) {
		return 0, tables, nil
	}
	// A `schema_meta` without a version this binary can read is a shape it did not
	// create, so it is reported as version 0. SQLite answers a missing column with
	// its general error, and a read that failed for any other reason says nothing
	// about the shape.
	if code, _ := sqliteCode(err); code == sqlite3.SQLITE_ERROR {
		return 0, tables, nil
	}
	if err != nil {
		return 0, nil, storagef(err, "reading the schema's version")
	}
	version, whole := stamped.(int64)
	if !whole {
		return 0, tables, nil
	}
	return int(version), tables, nil
}

// createSchema applies schemaDDL to an EMPTY database, stamping the version in
// the SAME transaction so the schema and the claim about it can never disagree.
//
// IT NEVER DROPS ANYTHING. Its only caller has already established that there
// are no tables — a foreign shape never reaches here, because Open removed the
// file it was in.
func (d *DB) createSchema(ctx context.Context) error {
	// THROUGH THE GATE LIKE EVERY OTHER WRITE. Nothing else is running yet at
	// open, so this never queues; it goes through beginWrite anyway so that
	// "every write transaction in this package is opened by beginWrite" is a
	// property anyone can check by grepping for BeginTx rather than a habit.
	fields := logging.Fields{Operation: "store.db.schema", DatabasePath: d.path, Table: "sqlite_master"}
	tx, release, err := d.beginTimedBulkWrite(ctx, StatementSchemaBuild, fields, 0)
	if err != nil {
		return storagef(err, "begin schema creation")
	}
	defer release()
	defer d.endTx(tx, fields)

	if _, err := tx.ExecContext(ctx, schemaDDL); err != nil {
		return storagef(err, "creating the schema")
	}
	// A fresh database gets the in-place tables and the lineage indexes in the
	// SAME transaction as the rest, so no database this binary creates is ever
	// without them.
	for _, table := range inPlaceTables {
		if err := createInPlaceTable(ctx, tx, table.name, table.ddl, table.backfill, table.backfillRows); err != nil {
			return err
		}
	}
	for _, index := range lineageIndexes {
		if _, err := tx.ExecContext(ctx, index.ddl); err != nil {
			return storagef(err, "creating index %s", index.name)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_meta(version) VALUES (?)`, SchemaVersion); err != nil {
		return storagef(err, "stamping schema version %d", SchemaVersion)
	}
	if err := tx.Commit(); err != nil {
		return storagef(err, "committing schema creation")
	}
	return nil
}

// ensureIndexes builds, IN PLACE, every lineage index a matching database is
// missing. It is the store's one in-place schema step, and it only ever ADDS an
// index: nothing is dropped, rebuilt or rewritten, and a database carrying
// every index is left untouched (one verbose record, no write transaction).
//
// A failure is recorded here, once, at ERROR, and returned as an
// indexMigrationError, which Open refuses to answer with a nuke.
func (d *DB) ensureIndexes(ctx context.Context, path string) error {
	fields := logging.Fields{Operation: "store.db.schema", DatabasePath: path, Table: "sqlite_master"}
	fail := func(err error) error {
		failed := fields
		failed.Level = "error"
		failed.ErrorCause = err.Error()
		d.log.Log(failed, "building the missing lineage indexes in place failed; the database is left as it was and the open fails: {cause}", logging.Values{"cause": err.Error()})
		return &indexMigrationError{err: err}
	}
	present, err := d.indexNames(ctx)
	if err != nil {
		return fail(err)
	}
	var missing []string
	for _, index := range lineageIndexes {
		if !contains(present, index.name) {
			missing = append(missing, index.name)
		}
	}
	if len(missing) == 0 {
		d.log.LogVerbose(fields, "every lineage index is present count={count}", logging.Values{"count": len(lineageIndexes)})
		return nil
	}

	started := d.mono()
	tx, release, err := d.beginTimedBulkWrite(ctx, StatementSchemaBuild, fields, 0)
	if err != nil {
		return fail(storagef(err, "begin the lineage index build"))
	}
	defer release()
	defer d.endTx(tx, fields)
	for _, index := range lineageIndexes {
		if !contains(missing, index.name) {
			continue
		}
		if _, err := tx.ExecContext(ctx, index.ddl); err != nil {
			return fail(storagef(err, "creating index %s", index.name))
		}
	}
	if err := tx.Commit(); err != nil {
		return fail(storagef(err, "committing the lineage index build"))
	}
	d.log.Log(fields, "built the missing lineage indexes in place indexes={indexes} duration_ms={duration_ms}",
		logging.Values{"indexes": missing, "duration_ms": d.mono().Sub(started).Milliseconds()})
	return nil
}

// ensureInPlaceTables builds, IN PLACE, every inPlaceTables entry a matching
// database is missing. Like ensureIndexes it only ever ADDS: a database carrying
// every such table is left untouched (one verbose record, no write
// transaction), and a failure is recorded once at ERROR and returned as an
// indexMigrationError, which Open refuses to answer with a nuke.
func (d *DB) ensureInPlaceTables(ctx context.Context, path string, present []string) error {
	fields := logging.Fields{Operation: "store.db.schema", DatabasePath: path, Table: "sqlite_master"}
	var missing []string
	for _, table := range inPlaceTables {
		if !contains(present, table.name) {
			missing = append(missing, table.name)
		}
	}
	if len(missing) == 0 {
		d.log.LogVerbose(fields, "every in-place table is present count={count}", logging.Values{"count": len(inPlaceTables)})
		return nil
	}
	fail := func(err error) error {
		failed := fields
		failed.Level = "error"
		failed.ErrorCause = err.Error()
		d.log.Log(failed, "building the missing in-place tables failed; the database is left as it was and the open fails: {cause}", logging.Values{"cause": err.Error()})
		return &indexMigrationError{err: err}
	}
	started := d.mono()
	tx, release, err := d.beginTimedBulkWrite(ctx, StatementSchemaBuild, fields, 0)
	if err != nil {
		return fail(storagef(err, "begin the in-place table build"))
	}
	defer release()
	defer d.endTx(tx, fields)
	for _, table := range inPlaceTables {
		if !contains(missing, table.name) {
			continue
		}
		if err := createInPlaceTable(ctx, tx, table.name, table.ddl, table.backfill, table.backfillRows); err != nil {
			return fail(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fail(storagef(err, "committing the in-place table build"))
	}
	d.log.Log(fields, "built the missing in-place tables tables={tables} duration_ms={duration_ms}",
		logging.Values{"tables": missing, "duration_ms": d.mono().Sub(started).Milliseconds()})
	return nil
}

// createInPlaceTable creates one in-place table and runs its backfill, if it
// has one, inside the caller's transaction, so the table never exists without
// the bookkeeping its reader relies on.
func createInPlaceTable(ctx context.Context, tx *sql.Tx, name, ddl, backfill string, backfillRows func(context.Context, *sql.Tx) error) error {
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return storagef(err, "creating table %s", name)
	}
	if backfillRows != nil {
		if err := backfillRows(ctx, tx); err != nil {
			return storagef(err, "backfilling table %s", name)
		}
	}
	if backfill == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, backfill); err != nil {
		return storagef(err, "backfilling table %s", name)
	}
	return nil
}

// indexNames lists every index on disk, sorted.
func (d *DB) indexNames(ctx context.Context) ([]string, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'index'`)
	if err != nil {
		return nil, storagef(err, "listing indexes")
	}
	defer rows.Close() //nolint:errcheck // the deferred close of a read
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, storagef(err, "scanning an index name")
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, storagef(err, "iterating index names")
	}
	sort.Strings(names)
	return names, nil
}

func contains(haystack []string, needle string) bool {
	for _, value := range haystack {
		if value == needle {
			return true
		}
	}
	return false
}

// queryError records one database failure exactly once, at its owning layer,
// and hands the caller an ErrStorage.
func (d *DB) queryError(operation, table string, fields logging.Fields, err error) error {
	fields.Operation = operation
	fields.Table = table
	fields.Level = "error"
	fields.ErrorCause = err.Error()
	d.log.Log(fields, "database statement failed: {cause}", logging.Values{"cause": err.Error()})
	return err
}
