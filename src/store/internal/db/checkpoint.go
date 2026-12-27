package db

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"time"

	"zettel/logging/clock"
	"zettel/shim-store/internal/logging"
)

// CHECKPOINTS ARE BULK WORK, AND THEY NEVER RUN INSIDE ANYBODY'S COMMIT.
//
// SQLite's default is an AUTOCHECKPOINT: the commit that carries the WAL past
// 1000 pages runs the checkpoint itself, synchronously, before COMMIT returns.
// So whichever writer happened to cross the line paid for copying every page
// every other writer had appended — about 4 MB and an fsync — and on the
// owner's store that was routinely an INTERACTIVE commit paying for the
// sidecar's bulk ingestion. The write DSN therefore carries
// `wal_autocheckpoint(0)`, and the checkpoint is this file's scheduled job
// instead.
//
// THE CHECKPOINT DOES NOT HOLD THE WRITER, but for the one short copy that
// keeps the log bounded (THE BOUND, below). It runs on its own connection
// (DB.ckpt), and a PASSIVE checkpoint takes SQLite's checkpointer lock alone,
// never the WAL write lock, so producers keep committing while it copies. (Should
// it read the WAL-index header in the instant a commit is writing it, SQLite tries
// that lock once, to read it again; see CheckpointResult.Collided.) It
// used to take the one writer through the bulk tier for its whole pass: on a
// host at a load average of 33 an idle checkpoint of 114 frames took 3123ms,
// and the sidecar's batch committing a turn's transcript waited out all of it,
// past the 5s an e2e test gives a turn's cursor to advance. Only the
// checkpoint's two readings of the WAL-index header (before and after the
// pass) take the writer, through the bulk tier, for one 136-byte read each:
// the header is written by every commit, and read under the writer it is
// exact (see readWALIndex).
//
// WHAT TRIGGERS IT, and neither trigger is a guessed timer.
//
//   - GROWTH. Every writer's release reads the WAL-index header (see
//     readWALIndex) while it still holds the writer, and hands the reading to
//     the job. Once CheckpointPolicy.Pages frames have been appended since the
//     last checkpoint, the job runs. A page logged many times is copied once,
//     so a larger threshold writes less (DefaultCheckpointPages).
//   - IDLE. Once no writer has released for CheckpointPolicy.Idle and frames
//     are still waiting to be copied, the job runs, so a quiet store folds its
//     WAL back rather than carrying a partial one until the next burst. It is
//     re-armed by every release, so a live turn never looks idle.
//
// HOW THE LOG RESTARTS UNDER WRITES THAT NEVER PAUSE. SQLite begins the log
// again from its first frame only when a write begins with every frame copied.
// Commits land while a long copy runs, so after it that moment never comes, and
// the log grew to 788 MB on 2026-12-23. So a growth checkpoint that ends with
// frames waiting is followed at once by another, up to ShortCopies of them.
// Each copies only what arrived during the one before, so they shrink until one
// ends between two commits, and the next write restarts the log.
//
// THE BOUND. Once the log holds CheckpointBoundFactor times the threshold, the
// last short copy holds the writer, so nothing arrives while it runs. That is
// the one case in which a write waits for a copy of the job's, and it is always
// recorded. (A part of a rewrite makes one too, of a few frames; rewritecopy.go.)
// It is taken only after a copy that left no frame it saw behind, so the writer
// waits for the frames of one short copy, and those that landed during the sync
// below, and never for a backlog. A reader's
// snapshot can still keep the log from restarting; the next growth checkpoint
// then tries again.
//
// THE DATABASE FILE IS SYNCED BEFORE THE WRITER IS TAKEN. SQLite syncs it after
// a pass only when no commit landed while it copied, so the copies before this one
// have as a rule synced nothing, and the copy at the bound, during which nothing
// can land, would sync everything they wrote. Measured 2026-12-24 with 65,365
// frames copied before it, at a load average of 50: the writer was held 436 and
// 443ms without the sync, and 4 and 1ms after one, which took 614 and 444ms
// beside the writer. No write landed during those syncs; what does land is copied
// while the writer is held. A sync that fails is recorded, and the writer is not
// taken.
//
// NO PASS STARTS ON A LOG THAT IS COPIED WHOLE, and that keeps out the WAL-reset
// bug of the bundled SQLite 3.51.2 (https://www.sqlite.org/wal.html, section
// 11): a commit that restarts the log between a checkpoint's reading of the
// header and its copy leaves the backfill mark ahead of the new log, a later
// checkpoint skips those pages, and the database is corrupt. A commit restarts
// the log only when every frame is copied. Every pass, the short ones and the one
// at the bound included, begins with its own reading under the writer and is
// skipped when nothing waits (copyWAL), and one checkpoint runs at a time, so from
// that reading until the pass has copied them no commit of this store can restart
// the log. The rewrite of the file is the one other path that checkpoints
// (rewritecopy.go). It holds the same lock (lockCheckpoints), and either goes
// through copyWAL or holds the writer, under which no log restarts. A path that
// did neither would break this, so none may be added.
// A WRITER OUTSIDE THE STORE IS NOT COVERED: a `sqlite3` shell that writes to the
// file checkpoints it by itself once the log passes 1,000 pages. The live database
// is opened from outside read-only.
//
// WHY PASSIVE, ALWAYS. A PASSIVE checkpoint copies what it can and NEVER waits
// on a reader: FULL, RESTART and TRUNCATE all run the busy handler until every
// reader has left the WAL, and they would do it while holding the one writer —
// up to the DSN's 5s busy_timeout of every interactive write queued behind a
// page repaint's snapshot. The copy that holds the writer is PASSIVE too, for
// that reason. PASSIVE's duration is therefore exactly the copy, and the copy
// is bounded by the growth trigger. Frames a reader still pins are
// left for the next run. Shrinking the -wal file is not the checkpoint's job:
// `journal_size_limit` truncates it the next time the log restarts.
//
// WHY NO DEADLINE. SQLite has no page limit on a checkpoint, and an
// interrupted one keeps NONE of its progress: the backfill mark is advanced
// only after the whole pass has been copied. A deadline would
// therefore turn a slow checkpoint into one that is retried forever against a
// WAL that only grows, which is the 119 MB -wal this job exists to end. The
// bound SQLite allows is the one used: PASSIVE never waits on a lock, and the
// growth trigger bounds how much there is to copy.

// CheckpointOperation is the operation every checkpoint record carries.
const CheckpointOperation = "store.db.wal-checkpoint"

// StatementWALCheckpoint is the statement family a checkpoint is timed as.
const StatementWALCheckpoint = "wal_checkpoint"

// StatementWALCheckpointHeld is the family of the copy at the log's bound, timed
// from when it had the writer. Writes wait for that copy, so its budget is a point
// query's (DefaultSlowQuery), whatever it copied.
const StatementWALCheckpointHeld = "wal_checkpoint_held"

// CheckpointPerPage is the budget, on top of the point query's, for each page a
// pass copies or leaves on disk: 1,850ms for a pass of the default growth trigger.
//
// MEASURED on the owner's store on 2026-12-26 from 06:00 to 13:12 EST, 73 growth
// passes of 16,000 to 16,059 pages: 306ms at the median, 860ms at the 90th
// percentile and 3,300ms at the worst. The 90th is 54us a page, and this is about
// twice that. A fixed 250ms was passed by 47 of the 73, though no write waits for
// such a pass.
//
// PAGES EARLIER PASSES LEFT UNSYNCED COUNT TOO. SQLite syncs the database file
// after a pass only when no commit landed while it copied. So the short copy that
// follows a growth pass often syncs that pass's 16,000 pages beside its own few.
// In the same hours all 25 of the short copies past 250ms (7 to 350 pages, 308 to
// 1,389ms) came straight after a growth pass, and none of the third ones took more
// than 24ms.
const CheckpointPerPage = 100 * time.Microsecond

// DefaultCheckpointPages is the growth trigger: how many WAL frames may be
// appended since the last checkpoint before the job runs, about 64 MB of 4 KiB
// pages. A page logged many times between two checkpoints is copied once, and
// the copies are most of what the store writes: on one live log, log and copy
// together cost 13.7 KB a page logged at 1,000 pages and 10.0 at 16,000
// (docs/optimization/STORE.md).
//
// WHAT A LOG THIS LONG COSTS, measured 2026-12-24 on a 1 GB database at load
// averages of 40 to 80: opening after a crash, which reads the whole log, took
// 25 to 76ms; the copy took 376 to 645ms beside the writer; and an orderly
// close, which copies whatever still waits, took 352 to 368ms (27 to 33ms at
// 1,000 pages).
const DefaultCheckpointPages = 16000

// ShortCopies is how many checkpoints may follow a growth checkpoint at once,
// each copying what arrived during the one before it.
const ShortCopies = 3

// CheckpointBoundFactor is how many times the growth trigger the log may hold
// before the last short copy holds the writer: 256 MB at the default trigger.
const CheckpointBoundFactor = 4

// DefaultCheckpointIdle is the idle trigger: how long the writer must go
// unreleased, with frames still waiting, before the job runs. Each idle
// checkpoint copies pages the next burst logs again, and at two seconds idle
// checkpoints were most of an ordinary day's. The log is durable without the
// copy, so a longer wait risks nothing.
const DefaultCheckpointIdle = time.Minute

// DefaultPinWarnAfter is how long checkpoints may go on copying nothing while
// frames wait before the store says a reader is pinning its WAL. A read holds
// its snapshot only for the statements of one call; the slowest read seen on
// the owner's store, with the machine at a load average of 151, took 1.4s. A
// snapshot still held a minute on is no read in progress: it is a leak, and
// until it ends the WAL grows without bound and every read over it slows.
const DefaultPinWarnAfter = time.Minute

// CheckpointTrigger names why a checkpoint ran.
type CheckpointTrigger string

const (
	// TriggerGrowth is a checkpoint run because the WAL grew past the policy.
	TriggerGrowth CheckpointTrigger = "growth"
	// TriggerIdle is a checkpoint run because the writer went quiet with
	// frames still waiting.
	TriggerIdle CheckpointTrigger = "idle"
	// TriggerRewrite is a pass a rewrite of the file makes before it takes the
	// writer (copyWaiting). It is no run of the job, and no metric counts it.
	TriggerRewrite CheckpointTrigger = "rewrite"
)

// CheckpointPolicy is the job's two triggers, and how long a pin may last
// before it is reported. Zero values take the defaults.
type CheckpointPolicy struct {
	Pages        int64
	Idle         time.Duration
	PinWarnAfter time.Duration
}

func (p CheckpointPolicy) resolve() CheckpointPolicy {
	if p.Pages <= 0 {
		p.Pages = DefaultCheckpointPages
	}
	if p.Idle <= 0 {
		p.Idle = DefaultCheckpointIdle
	}
	if p.PinWarnAfter <= 0 {
		p.PinWarnAfter = DefaultPinWarnAfter
	}
	return p
}

// CheckpointResult is what one checkpoint did.
type CheckpointResult struct {
	Trigger CheckpointTrigger
	// WALFrames is how many frames the WAL held when the checkpoint ran, and
	// Checkpointed how many of them are now copied into the database. Fewer
	// checkpointed than held means a reader still pins the rest.
	WALFrames    int64
	Checkpointed int64
	// Copied is how many frames THIS run moved. Zero with frames still waiting
	// means a reader's snapshot pins every one of them.
	Copied int64
	// ReadMarks are the WAL-index's reader marks as this run left them, read
	// only when it copied nothing: they say which snapshot the pinning reader
	// holds (mark 0 is a reader of the database file alone, opened while the
	// WAL was fully checkpointed).
	ReadMarks []uint32
	// Skipped is true when there was nothing to copy, so no checkpoint ran.
	Skipped bool
	// Collided is true when SQLite could not start the pass: it read the WAL-index
	// header in the instant a commit was writing it, or a connection outside the
	// store was checkpointing. The run says nothing about the log or its readers,
	// and the next trigger tries again.
	Collided bool
	// before and after are the readings of the log on each side of the pass.
	before, after walIndex
}

// restarted says a producer's commit began the log again during the pass, which
// it can only do once every frame is copied.
func (r CheckpointResult) restarted() bool { return !r.after.sameLog(r.before) }

// waiting is how many frames of the log the pass saw are still to be copied:
// those a reader pins, and those that arrived while the pass ran. A log that
// restarted has none.
func (r CheckpointResult) waiting() int64 {
	if r.Skipped || r.restarted() {
		return 0
	}
	return r.after.pending()
}

// mark is the log as this checkpoint left it, which growth is counted from.
func (r CheckpointResult) mark() walIndex {
	return walIndex{frames: uint32(r.WALFrames), salt: r.before.salt}
}

// walIndex is the part of the WAL-index header the job reads: how many frames
// the log holds, how many of them a checkpoint has already copied, the frame
// each reader slot's snapshot ends at, and the log's salt.
type walIndex struct {
	frames     uint32
	backfilled uint32
	readMarks  [walReadMarks]uint32
	// salt changes every time the log RESTARTS, and only then: a writer that
	// begins with every frame copied starts the log again from its first
	// frame under a new salt. So two readings with the same salt read the
	// same log.
	salt [2]uint32
}

// sameLog says the log has not restarted between two readings of it.
func (w walIndex) sameLog(other walIndex) bool { return w.salt == other.salt }

// pending is how many frames are waiting to be checkpointed.
func (w walIndex) pending() int64 { return int64(w.frames) - int64(w.backfilled) }

// The WAL-index layout (https://www.sqlite.org/walformat.html, "The WAL-Index
// Header"): two copies of a 48-byte header, then the checkpoint info whose
// first word is nBackfill. Every field is in the host's byte order, because the
// file is shared memory. It is SQLite's documented on-disk format, fixed so
// that processes of different SQLite versions can share one WAL.
const (
	walIndexHeaderSize   = 48
	walReadMarks         = 5
	walIndexReadSize     = 2*walIndexHeaderSize + 4 + 4*walReadMarks
	walIndexVersion      = 3007000
	walIndexIsInitOffset = 12
	walIndexMxFrame      = 16
	walIndexSalt         = 32
	walIndexBackfill     = 2 * walIndexHeaderSize
	walIndexReadMark     = walIndexBackfill + 4
)

// readWALIndex reads the WAL-index header from the -shm file.
//
// IT IS READ UNDER THE WRITER, and that is what makes it exact. SQLite writes
// the header copies only when a write commits or the log restarts, and both of
// those only ever happen here while the one writer is held. A PASSIVE
// checkpoint, which may be running on its own connection at the same time,
// writes only the backfill mark and the read marks, each one aligned word. The
// two header copies are still compared, as SQLite's own readers do, so an
// outside writer (a `sqlite3` shell) mid-update is reported rather than
// misread.
func readWALIndex(f *os.File) (walIndex, error) {
	var buf [walIndexReadSize]byte
	if _, err := f.ReadAt(buf[:], 0); err != nil {
		return walIndex{}, fmt.Errorf("reading the WAL-index header: %w", err)
	}
	first, second := buf[:walIndexHeaderSize], buf[walIndexHeaderSize:2*walIndexHeaderSize]
	if string(first) != string(second) {
		return walIndex{}, errors.New("the WAL-index header's two copies disagree — a writer outside this store is mid-commit")
	}
	order := binary.NativeEndian
	if v := order.Uint32(first[0:4]); v != walIndexVersion {
		return walIndex{}, fmt.Errorf("the WAL-index header has version %d, want %d", v, walIndexVersion)
	}
	if first[walIndexIsInitOffset] != 1 {
		return walIndex{}, errors.New("the WAL-index header is not initialized")
	}
	index := walIndex{
		frames:     order.Uint32(first[walIndexMxFrame : walIndexMxFrame+4]),
		backfilled: order.Uint32(buf[walIndexBackfill : walIndexBackfill+4]),
		salt:       [2]uint32{order.Uint32(first[walIndexSalt : walIndexSalt+4]), order.Uint32(first[walIndexSalt+4 : walIndexSalt+8])},
	}
	for i := range index.readMarks {
		at := walIndexReadMark + 4*i
		index.readMarks[i] = order.Uint32(buf[at : at+4])
	}
	return index, nil
}

// walWatch is the hand-off from every writer's release to the checkpoint job.
// `kick` is a one-slot signal and `last` the latest reading, so a burst of
// releases costs the job one wake, never a queue.
type walWatch struct {
	kick chan struct{}
	// last is written only under the writer and read by the job under mu.
	last    walIndex
	lastErr error
	seen    bool
	shm     *os.File
}

// observeWAL reads the WAL-index and hands it to the checkpoint job. It runs
// in every writer's release, still holding the writer, so no commit can be
// moving the header underneath it (a checkpoint never writes the header; see
// readWALIndex).
//
// It is live only once the database is fully open (finishOpen makes the
// signal), so the schema creation inside Open never opens the -shm descriptor
// of a file the nuke path may still unlink.
func (d *DB) observeWAL() {
	if d.wal.kick == nil {
		return
	}
	index, err := d.readWAL()
	if err != nil {
		d.recordWALProbeFailure(err)
		return
	}
	// Only a writer's release writes the last reading, and this is one, so it
	// is read here without the lock.
	if d.wal.seen {
		d.metrics.walFrames.Add(float64(framesAppended(d.wal.last, index)))
	}
	d.keepWALReading(index)
	select {
	case d.wal.kick <- struct{}{}:
	default:
	}
}

// keepWALReading makes INDEX the latest reading of the log.
func (d *DB) keepWALReading(index walIndex) {
	d.walMu.Lock()
	defer d.walMu.Unlock()
	d.wal.last, d.wal.lastErr, d.wal.seen = index, nil, true
}

// beginWALCount takes the reading the first release's frames are counted from,
// so a log left by an earlier run is not counted as this one's. It runs as the
// open finishes, before any writer exists. A failure is recorded like any other
// failed reading, and the count then begins at the first release that can read.
func (d *DB) beginWALCount() {
	index, err := d.readWAL()
	if err != nil {
		d.recordWALProbeFailure(err)
		return
	}
	d.keepWALReading(index)
}

// recordWALProbeFailure is the one record a failed WAL-index read gets. The
// job is still woken, so it sees the failure and retries at the next trigger
// instead of silently going without a reading.
func (d *DB) recordWALProbeFailure(err error) {
	d.log.Log(logging.Fields{Operation: CheckpointOperation, DatabasePath: d.path, Level: "error", ErrorCause: err.Error()},
		"reading the WAL-index header failed, so the checkpoint job cannot tell how far the WAL has grown: {cause}", logging.Values{"cause": err.Error()})
	d.walMu.Lock()
	d.wal.lastErr = err
	d.walMu.Unlock()
	select {
	case d.wal.kick <- struct{}{}:
	default:
	}
}

// walReading is the job's view of the latest release.
func (d *DB) walReading() (walIndex, bool, error) {
	d.walMu.Lock()
	defer d.walMu.Unlock()
	return d.wal.last, d.wal.seen, d.wal.lastErr
}

// readWAL reads the WAL-index through the store's one -shm descriptor, opened
// on first use. The caller holds the writer.
//
// THE DESCRIPTOR IS NEVER CLOSED WHILE SQLITE HOLDS THE FILE. SQLite locks the
// -shm with POSIX fcntl locks, and closing ANY descriptor a process holds on a
// file releases EVERY fcntl lock that process holds on it — so closing this one
// while a connection is open would silently drop SQLite's read marks and let a
// checkpoint overwrite pages a reader is still using. It is opened once and
// closed (closeWALIndex) only by Close, after every pool has closed, and by a
// swap of the file, once every connection has left the old one
// (rewriteswap.go). The next reading then opens the new file's.
func (d *DB) readWAL() (walIndex, error) {
	if d.wal.shm == nil {
		f, err := os.Open(d.path + "-shm")
		if err != nil {
			return walIndex{}, fmt.Errorf("opening the WAL-index: %w", err)
		}
		d.wal.shm = f
	}
	return readWALIndex(d.wal.shm)
}

// Checkpoint runs one PASSIVE checkpoint as BULK work, on the checkpoint
// connection and without holding the writer. It reads the WAL-index under the
// writer (queued in the bulk tier), releases it, copies whatever was waiting,
// and reads the WAL-index under the writer again to learn what the pass did.
// Nothing waiting is a skip, not a checkpoint. A failure is recorded here,
// once, at error, and returned; the caller's cancellation is recorded at info,
// like every other abandoned statement.
func (d *DB) Checkpoint(ctx context.Context, trigger CheckpointTrigger) (CheckpointResult, error) {
	return d.checkpoint(ctx, trigger, false)
}

// checkpoint is Checkpoint, holding the writer from its first reading to its
// last when holdWriter says so.
func (d *DB) checkpoint(ctx context.Context, trigger CheckpointTrigger, holdWriter bool) (result CheckpointResult, err error) {
	result.Trigger = trigger
	base := logging.Fields{Operation: CheckpointOperation, DatabasePath: d.path, WriteClass: WriteBulk.String()}

	unlock := d.lockCheckpoints()
	defer unlock()
	started := d.mono()
	var pass walPass
	defer func() { d.metrics.observeCheckpoint(result, err, d.mono().Sub(started)-pass.lockWait) }()
	// Everything is recorded after copyWAL has returned, so no record is
	// written while the writer is held.
	pass, err = d.copyWAL(ctx, trigger, holdWriter)
	if err != nil {
		if pass.holding {
			err = fmt.Errorf("%w; the writer was held for %dms", err, pass.held.Milliseconds())
		}
		return result, d.refuse(base, err)
	}
	result.before, result.after = pass.before, pass.after
	if pass.skipped {
		result.Skipped = true
		result.WALFrames, result.Checkpointed = int64(pass.before.frames), int64(pass.before.backfilled)
		d.log.LogVerbose(base, "nothing to checkpoint trigger={trigger} wal_frames={wal_frames} checkpointed={checkpointed}",
			logging.Values{"trigger": string(trigger), "wal_frames": pass.before.frames, "checkpointed": pass.before.backfilled})
		return result, nil
	}
	if pass.collided {
		result.Collided = true
		result.WALFrames, result.Checkpointed = int64(pass.before.frames), int64(pass.before.backfilled)
		d.log.Log(base, "SQLite could not start the checkpoint: a commit was writing the log's header, or a connection outside the store was checkpointing; the next trigger tries again trigger={trigger} held_ms={held_ms} busy={busy}",
			logging.Values{"trigger": string(trigger), "held_ms": pass.held.Milliseconds(), "busy": pass.busy})
		return result, nil
	}
	result.WALFrames, result.Checkpointed = pass.frames, pass.checkpointed
	copied := pass.copied()
	result.Copied = copied
	fields := base
	fields.Statement = StatementWALCheckpoint
	fields.LockWait = pass.lockWait
	fields.Rows = copied
	d.observePass(fields, started, pass)
	fields.Duration = d.mono().Sub(started)
	fields.Exec = fields.Duration - pass.lockWait
	if copied <= 0 {
		// The read marks are the second reading's, taken under the writer, so
		// that if the pin outlasts DefaultPinWarnAfter the job's record can say
		// which snapshot holds it (RunCheckpoints, walPinWatch).
		result.ReadMarks = pass.after.readMarks[:]
	}
	if holdWriter {
		// A WRITE MAY HAVE WAITED FOR THIS COPY, so it is recorded whatever it
		// copied.
		d.log.Log(fields, "WAL checkpointed holding the writer for {held_ms}ms, because the log had passed its bound trigger={trigger} mode=PASSIVE wal_frames={wal_frames} checkpointed={checkpointed} copied={copied} busy={busy} duration_ms={duration_ms} lock_wait_ms={lock_wait_ms}",
			logging.Values{"held_ms": pass.held.Milliseconds(), "trigger": string(trigger), "wal_frames": result.WALFrames, "checkpointed": result.Checkpointed, "copied": copied, "busy": pass.busy,
				"duration_ms": fields.Duration.Milliseconds(), "lock_wait_ms": pass.lockWait.Milliseconds()})
		return result, nil
	}
	if copied <= 0 {
		// A reader pinned every waiting frame, so nothing moved. One such run
		// is narration, not an event: the next trigger tries again.
		d.log.LogVerbose(fields, "WAL checkpointed, nothing copied trigger={trigger} mode=PASSIVE wal_frames={wal_frames} checkpointed={checkpointed} copied={copied} busy={busy} duration_ms={duration_ms} lock_wait_ms={lock_wait_ms} exec_ms={exec_ms}",
			logging.Values{"trigger": string(trigger), "wal_frames": result.WALFrames, "checkpointed": result.Checkpointed, "copied": copied, "busy": pass.busy,
				"duration_ms": fields.Duration.Milliseconds(), "lock_wait_ms": pass.lockWait.Milliseconds(), "exec_ms": fields.Exec.Milliseconds()})
		return result, nil
	}
	d.log.Log(fields, "WAL checkpointed trigger={trigger} mode=PASSIVE wal_frames={wal_frames} checkpointed={checkpointed} copied={copied} busy={busy} duration_ms={duration_ms} lock_wait_ms={lock_wait_ms} exec_ms={exec_ms}",
		logging.Values{"trigger": string(trigger), "wal_frames": result.WALFrames, "checkpointed": result.Checkpointed, "copied": copied, "busy": pass.busy,
			"duration_ms": fields.Duration.Milliseconds(), "lock_wait_ms": pass.lockWait.Milliseconds(), "exec_ms": fields.Exec.Milliseconds()})
	return result, nil
}

// observePass reports a pass that was slow for what it did. FIELDS are its
// checkpoint record's, and STARTED is when it began to queue for the writer.
func (d *DB) observePass(fields logging.Fields, started time.Time, pass walPass) {
	if pass.holding {
		// Its queueing is on its checkpoint record. What writes waited for is the
		// time from here.
		fields.LockWait = 0
		d.observeQuery(StatementWALCheckpointHeld, "", fields, pass.taken, fields.Rows)
		return
	}
	fields.UnsyncedPages = pass.unsynced
	fields.Threshold = d.checkpointBudget(fields.Rows + pass.unsynced)
	d.observeQuery(StatementWALCheckpoint, "", fields, started, fields.Rows)
}

// checkpointBudget is how long a pass beside the writer may take when PAGES is
// what it copied and what earlier passes left for it to sync. Like budgetFor's, it
// is zero when reporting is disabled.
func (d *DB) checkpointBudget(pages int64) time.Duration {
	if d.slowQuery <= 0 {
		return 0
	}
	return d.slowQuery + time.Duration(pages)*CheckpointPerPage
}

// lockCheckpoints makes its holder the only one that checkpoints, or that puts
// another file under the checkpoint connection, until the release it answers.
//
// IT IS TAKEN BEFORE THE WRITE SLOT, never after: a checkpoint takes the slot
// for its two readings, and the rewrite takes both for a part and for its swap
// (rewritecopy.go, rewriteswap.go).
func (d *DB) lockCheckpoints() (release func()) {
	d.ckptMu.Lock()
	return d.ckptMu.Unlock
}

// walPass is what one pass over the log read and did.
type walPass struct {
	before, after        walIndex
	busy                 int
	frames, checkpointed int64
	// skipped is true when the first reading found nothing to copy.
	skipped bool
	// collided is true when SQLite answered that it did not run, which it says
	// by counting -1 frames.
	collided bool
	// holding is true once the pass has taken the writer for its whole length.
	holding bool
	// lockWait is how long the pass queued for the writer, and held how long
	// it then kept it: zero unless it held the writer throughout.
	lockWait, held time.Duration
	// taken is when a pass that holds the writer throughout had it.
	taken time.Time
	// unsynced is how many pages earlier passes had left to sync when this one
	// began (DB.unsyncedPages).
	unsynced int64
}

// copied is how many frames the pass moved.
//
// The log cannot have restarted between the first reading and the pass: a restart
// needs every frame copied, the first reading found frames waiting, and the
// checkpoints' lock is held.
func (p walPass) copied() int64 {
	if p.skipped || p.collided {
		return 0
	}
	return p.checkpointed - int64(p.before.backfilled)
}

// leavesUnsynced is how many copied pages the database file still has to sync
// after the pass.
//
// SQLite syncs the file at the end of a pass that copied something, when the log
// ends where the pass did. A log that has restarted since did end there. A commit
// that lands between the sync and the second reading reads as one that kept the
// sync from running, which gives the next pass a larger budget and nothing else.
func (p walPass) leavesUnsynced() int64 {
	copied := p.copied()
	if copied > 0 && (!p.after.sameLog(p.before) || p.after.pending() <= 0) {
		return 0
	}
	return p.unsynced + copied
}

// copyWAL reads the WAL-index, runs the checkpoint statement when frames wait,
// and reads the WAL-index again. Each reading takes the writer for itself,
// unless holdWriter keeps the writer from before the first to after the second.
// It records nothing; its caller does. THE CALLER HOLDS THE CHECKPOINTS' LOCK.
func (d *DB) copyWAL(ctx context.Context, trigger CheckpointTrigger, holdWriter bool) (pass walPass, err error) {
	pass.unsynced = d.unsyncedPages
	read := d.readWALUnderWriter
	if holdWriter {
		queued := d.mono()
		err := d.acquireSlot(ctx, WriteBulk)
		taken := d.mono()
		pass.lockWait = taken.Sub(queued)
		if err != nil {
			return pass, walReadingFailure(err, "taking the writer for the %s-triggered checkpoint", trigger)
		}
		pass.holding, pass.taken = true, taken
		// The scheduler's own release, as readWALUnderWriter's is.
		defer func() {
			pass.held = d.mono().Sub(taken)
			d.writes.release()
		}()
		read = func(context.Context) (walIndex, time.Duration, error) {
			index, err := d.readWAL()
			return index, 0, err
		}
	}

	var waited time.Duration
	pass.before, waited, err = read(ctx)
	pass.lockWait += waited
	if err != nil {
		return pass, walReadingFailure(err, "reading the WAL-index for the %s-triggered checkpoint", trigger)
	}
	// THE SKIP IS WHAT KEEPS THE LOG FROM RESTARTING UNDER A PASS, and with it
	// SQLite's WAL-reset bug (see the top of this file).
	if pass.before.pending() <= 0 {
		pass.skipped = true
		return pass, nil
	}
	pass.busy, pass.frames, pass.checkpointed, err = d.runPass(ctx)
	if err != nil {
		return pass, storagef(err, "running the %s-triggered checkpoint", trigger)
	}
	if pass.frames < 0 {
		pass.collided = true
		return pass, nil
	}
	pass.after, waited, err = read(ctx)
	pass.lockWait += waited
	if err != nil {
		return pass, walReadingFailure(err, "reading the WAL-index after the %s-triggered checkpoint", trigger)
	}
	// A LOG THAT RESTARTED WAS COPIED WHOLE. The pass reports the backfill
	// mark it reads once it is done, and a producer's commit may restart the
	// log in between, putting the mark back to zero. A restart needs every
	// frame of the log copied, and one checkpoint runs at a time, so a new
	// salt means this pass copied every frame it saw. Without a restart the
	// mark can only have moved by this pass, so it is exact.
	if !pass.after.sameLog(pass.before) {
		pass.checkpointed = pass.frames
	}
	d.unsyncedPages = pass.leavesUnsynced()
	return pass, nil
}

// readWALUnderWriter reads the WAL-index holding the writer for the read
// alone: it queues in the BULK tier, reads, and hands the writer on. It
// reports how long it queued. The release is the scheduler's own, not
// releaseWrite, so the checkpoint's readings never wake the checkpoint job: the
// job learns what a checkpoint did from its result, and a wake from here would
// re-run a failed checkpoint at once, in a loop, rather than at the next
// trigger.
func (d *DB) readWALUnderWriter(ctx context.Context) (walIndex, time.Duration, error) {
	started := d.mono()
	err := d.acquireSlot(ctx, WriteBulk)
	waited := d.mono().Sub(started)
	if err != nil {
		return walIndex{}, waited, err
	}
	defer d.writes.release()
	index, err := d.readWAL()
	return index, waited, err
}

// walReadingFailure is the error a failed reading of readWALUnderWriter
// becomes: the caller's own cancellation stays itself, so it is recorded as
// abandoned, and anything else is a storage failure naming which reading it
// was.
func walReadingFailure(err error, format string, args ...any) error {
	if IsContextError(err) {
		return err
	}
	return storagef(err, format, args...)
}

// copyWaiting copies the WAL into the database for a rewrite that is about to
// take the writer, so that little is left to copy and to flush while it holds
// it. THE CALLER HOLDS THE CHECKPOINTS' LOCK, not the writer.
//
// THE FILE IS SYNCED EVERY TIME, for the reason the copy at the log's bound has
// (THE DATABASE FILE IS SYNCED, at the top of this file).
func (d *DB) copyWaiting(ctx context.Context) error {
	if _, err := d.copyWAL(ctx, TriggerRewrite, false); err != nil {
		return err
	}
	if err := d.syncDatabaseFile(); err != nil {
		return storagef(err, "syncing the database file for a rewrite")
	}
	d.unsyncedPages = 0
	return nil
}

// runPass runs the checkpoint statement, or what a test put in its place.
func (d *DB) runPass(ctx context.Context) (busy int, frames, checkpointed int64, err error) {
	if d.runCheckpoint != nil {
		return d.runCheckpoint(ctx)
	}
	return d.passiveCheckpoint(ctx)
}

// passiveCheckpoint is the statement itself, on the checkpoint connection. It
// holds no lock a writer needs, so it may run however long the copy takes.
func (d *DB) passiveCheckpoint(ctx context.Context) (busy int, frames, checkpointed int64, err error) {
	err = d.ckpt.QueryRowContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &frames, &checkpointed)
	return busy, frames, checkpointed, err
}

// syncBeforeHold puts what earlier copies wrote to the database file on disk,
// beside the writer, so that the copy at the bound does not do it while every
// write waits (THE DATABASE FILE IS SYNCED, at the top of this file). A failure
// is recorded here, once, at error, and returned.
func (d *DB) syncBeforeHold() error {
	fields := logging.Fields{Operation: CheckpointOperation, DatabasePath: d.path, WriteClass: WriteBulk.String()}
	syncFile := d.syncDatabase
	if syncFile == nil {
		syncFile = d.syncDatabaseFile
	}
	// A swap of the file takes the descriptor this goes through.
	unlock := d.lockCheckpoints()
	defer unlock()
	started := d.mono()
	if err := syncFile(); err != nil {
		return d.refuse(fields, storagef(err, "syncing the database file before the checkpoint at the log's bound, so the writer is not taken for it"))
	}
	d.unsyncedPages = 0
	fields.Duration = d.mono().Sub(started)
	d.log.Log(fields, "database file synced beside the writer before the checkpoint at the log's bound duration_ms={duration_ms}",
		logging.Values{"duration_ms": fields.Duration.Milliseconds()})
	return nil
}

// syncDatabaseFile syncs the database file through the store's own descriptor.
// THE CALLER HOLDS THE CHECKPOINTS' LOCK.
//
// On macOS Go's Sync also flushes the drive's own cache, which SQLite's does not
// by default. No write waits for it. It cannot be interrupted, as a copy can, so a
// stop waits for it to end.
func (d *DB) syncDatabaseFile() error {
	if err := d.openDatabaseFile(); err != nil {
		return err
	}
	return d.files.sync(d.dbFile)
}

// openDatabaseFile opens the store's own descriptor on the database file, unless
// it is open.
//
// IT IS NEVER CLOSED WHILE SQLITE HOLDS THE FILE, for the reason readWAL's is
// not: SQLite's locks on the database file are fcntl locks too, and closing any
// descriptor on the file would release them. Close closes it last, and a swap of
// the file keeps it open on the old one, beside that file's last connection
// (replacedFile), and opens it on the new one.
func (d *DB) openDatabaseFile() error {
	if d.dbFile != nil {
		return nil
	}
	f, err := os.Open(d.path)
	if err != nil {
		return fmt.Errorf("opening the database file: %w", err)
	}
	d.dbFile = f
	return nil
}

// jobWaits is the clock the store's jobs arm their timers on.
func (d *DB) jobWaits() clock.Source {
	if d.jobClock != nil {
		return d.jobClock
	}
	return clock.System{}
}

// RunCheckpoints is the resident store's checkpoint job. It runs until ctx
// ends; main.go stops it BEFORE closing the database.
//
// GROWTH is measured from the frames the log held at the last checkpoint that
// succeeded, so a checkpoint a reader cut short is not re-run on every commit:
// the job waits for another Pages frames, or for the store to go idle. When the
// log has restarted since, which its salt says, everything in it is new
// (framesAppended). The frame count alone cannot say it: a new log that has
// grown past the mark would be counted from the mark, and would reach twice the
// threshold before its checkpoint.
//
// A GROWTH CHECKPOINT IS FOLLOWED BY SHORT ONES while frames wait (see the top
// of this file). They stop at one that reached the log's end, commits that landed
// during it included: the next write restarts the log by itself. And they stop at
// one that copied nothing: a reader holds the log, and copying again at once
// would meet the same reader.
//
// A FAILED CHECKPOINT IS RETRIED AT THE NEXT TRIGGER. It moves no mark, so when
// a growth checkpoint fails the very next release re-runs it; a short copy that
// fails leaves the mark of the copy before it, so growth is counted from there.
// Either way the idle timer is re-armed so a quiet store retries too. Nothing is
// dropped. A sync that fails before the copy at the bound counts as that copy's
// failure.
//
// A LOG A READER CUT A CHECKPOINT SHORT OF IS CHECKED AGAIN AN IDLE INTERVAL
// LATER, WHATEVER IS WRITTEN MEANWHILE. Releases re-arm the idle timer, so on a
// store that is written to more often than that the next checkpoint would be the
// next growth one, hours away under light writes, and a pin's warning with it.
// A checkpoint that copied up to the reader's snapshot counts too: the one after
// it is the first that can find nothing to copy, which is what opens the pin.
func (d *DB) RunCheckpoints(ctx context.Context, policy CheckpointPolicy) {
	policy = policy.resolve()
	waits := d.jobWaits()
	// idleC is the idle timer's channel while the timer is armed, nil otherwise.
	var idle clock.Timer
	var idleC <-chan time.Time
	disarm := func() {
		if idleC != nil {
			idle.Stop()
			idleC = nil
		}
	}
	arm := func() {
		disarm()
		idle = waits.NewTimer(policy.Idle)
		idleC = idle.C
	}
	defer disarm()

	var mark walIndex
	var pin walPinWatch
	// readerCut says the last checkpoint that ran left frames a reader pinned.
	readerCut := false
	// once runs one checkpoint and folds its result into the job's state. It
	// reports false when the checkpoint failed or did not run.
	once := func(trigger CheckpointTrigger, holdWriter bool) (CheckpointResult, bool) {
		result, err := d.checkpoint(ctx, trigger, holdWriter)
		if err == nil && !result.Collided {
			d.reportWALPin(&pin, result, policy.PinWarnAfter)
		}
		if d.checkpointDone != nil {
			d.checkpointDone(result, err)
		}
		if err != nil {
			if !IsContextError(err) {
				arm()
			}
			return result, false
		}
		if result.Collided {
			arm()
			return result, false
		}
		mark = result.mark()
		readerCut = !result.Skipped && result.Checkpointed < result.WALFrames
		return result, true
	}
	run := func(trigger CheckpointTrigger) {
		result, ok := once(trigger, false)
		for short := 1; ok && trigger == TriggerGrowth && short <= ShortCopies && result.Copied > 0 && result.waiting() > 0; short++ {
			hold := short == ShortCopies &&
				int64(result.after.frames) >= CheckpointBoundFactor*policy.Pages &&
				result.Checkpointed == result.WALFrames
			if hold && d.syncBeforeHold() != nil {
				// The failure is recorded. The next trigger tries again.
				arm()
				return
			}
			result, ok = once(trigger, hold)
		}
		if !ok {
			return
		}
		if result.waiting() > 0 {
			arm()
			return
		}
		disarm()
	}

	// A store that has just come up may carry a WAL from before it: the idle
	// trigger is armed at once so that backlog is folded without waiting for a
	// write.
	arm()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.wal.kick:
			index, seen, probeErr := d.walReading()
			if probeErr != nil || !seen {
				// The reading failed, and was recorded where it failed. The
				// idle trigger is what retries, since growth cannot be told.
				arm()
				continue
			}
			if int64(framesAppended(mark, index)) >= policy.Pages {
				run(TriggerGrowth)
				continue
			}
			switch {
			case index.pending() <= 0:
				disarm()
			case readerCut && idleC != nil:
				// The reader's own check is already due; a write does not put it off.
			default:
				arm()
			}
		case <-idleC:
			idleC = nil
			run(TriggerIdle)
		}
	}
}

// WALPinOperation is the operation of the records that open and close a pin.
const WALPinOperation = "store.db.wal-pin"

// walPinWatch follows one PIN: an unbroken run of checkpoints that each copied
// nothing while frames waited, which only a reader's snapshot can cause. It
// opens at the first such checkpoint and closes at the first one that copies
// anything, or finds nothing waiting.
//
// A PIN IS ONLY REPORTED ONCE IT OUTLASTS ANY READ. A checkpoint that meets a
// read in progress copies nothing and is followed, at the next trigger, by one
// that copies it all; that is SQLite working as designed. The owner's store
// instead ran four hours of checkpoints that each copied 0 of up to 47,506
// frames, and said so only at verbose level, so the WAL passed 137 MB and every
// read over it slowed with nothing in the log to say why.
//
// ONE PIN IS ONE PLACE IN ONE LOG. A rewrite of the file copies the log too
// (rewritecopy.go), and its parts read for seconds at a time. So two of the job's
// checkpoints can each meet a part while the log was copied whole between them. A
// log that restarted, or that more is copied of than before, says so.
type walPinWatch struct {
	open     bool
	since    time.Time
	reported bool
	// salt and copied are the log and how much of it was copied when the pin was
	// last seen.
	salt   [2]uint32
	copied int64
}

type walPinEvent int

const (
	walPinQuiet walPinEvent = iota
	// walPinOutlasted is the one report of a pin that has outlasted the policy.
	walPinOutlasted
	// walPinReleased closes a pin that was reported.
	walPinReleased
)

// observe folds one successful checkpoint into the watch and says whether it
// opened a report or closed one, with how long the pin had been held by then.
// The pin is measured from the first checkpoint that saw it, so the duration
// is a lower bound on how long the snapshot has been held.
func (w *walPinWatch) observe(result CheckpointResult, now time.Time, warnAfter time.Duration) (walPinEvent, time.Duration) {
	pinned := !result.Skipped && result.Copied <= 0 && result.Checkpointed < result.WALFrames
	if !pinned {
		if !w.open {
			return walPinQuiet, 0
		}
		held, reported := now.Sub(w.since), w.reported
		*w = walPinWatch{}
		if reported {
			return walPinReleased, held
		}
		return walPinQuiet, held
	}
	last := *w
	if !w.open || w.salt != result.before.salt || w.copied != result.Checkpointed {
		*w = walPinWatch{open: true, since: now, salt: result.before.salt, copied: result.Checkpointed}
		if last.reported {
			return walPinReleased, now.Sub(last.since)
		}
	}
	held := now.Sub(w.since)
	if !w.reported && held >= warnAfter {
		w.reported = true
		return walPinOutlasted, held
	}
	return walPinQuiet, held
}

// reportWALPin writes the pin's two records: a warning once it has outlasted
// warnAfter, since the WAL now grows until somebody finds the reader, and an
// info record when it ends. Both carry the WAL's state and the read pool's, so
// the log alone says how far behind the database file is, which snapshot is
// held, and whether the pool thinks any connection is still in use.
func (d *DB) reportWALPin(pin *walPinWatch, result CheckpointResult, warnAfter time.Duration) {
	event, held := pin.observe(result, d.mono(), warnAfter)
	if event == walPinQuiet {
		return
	}
	stats := d.read.current().Stats()
	fields := logging.Fields{
		Operation:    WALPinOperation,
		DatabasePath: d.path,
		WAL: &logging.WALState{
			Frames:        result.WALFrames,
			Backfilled:    result.Checkpointed,
			ReadMarks:     result.ReadMarks,
			PinnedFor:     held,
			ReadPoolOpen:  stats.OpenConnections,
			ReadPoolInUse: stats.InUse,
			ReadPoolIdle:  stats.Idle,
		},
	}
	if event == walPinOutlasted {
		fields.Level = "warn"
		d.log.Log(fields, "a reader has pinned the WAL for at least {held}: every checkpoint copies nothing while {waiting} frames wait, so the WAL grows until that snapshot ends wal_frames={wal_frames} backfilled={backfilled} read_marks={read_marks} read_pool_in_use={read_pool_in_use}",
			logging.Values{"held": held.Round(time.Second).String(), "waiting": result.WALFrames - result.Checkpointed, "wal_frames": result.WALFrames, "backfilled": result.Checkpointed, "read_marks": result.ReadMarks, "read_pool_in_use": stats.InUse})
		return
	}
	fields.Level = "info"
	d.log.Log(fields, "the WAL pin ended after at least {held} wal_frames={wal_frames} backfilled={backfilled}",
		logging.Values{"held": held.Round(time.Second).String(), "wal_frames": result.WALFrames, "backfilled": result.Checkpointed})
}
