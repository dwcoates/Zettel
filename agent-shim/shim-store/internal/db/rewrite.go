package db

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"zettel/shim-store/internal/logging"
)

// rewrite.go: the store writes its database anew, compact, while it serves, and
// puts the new file in the old one's place.
//
// WHY. SQLite never gives a page back. What a sweep or a retired index frees
// stays in the file, and dropping something large in the live file would hold
// the one writer throughout and leave the file as large as it was. So nothing
// is dropped there: a second file is written beside it without what is not
// needed (rewriterules.go), kept up to date in parts (rewritecopy.go), proven
// row by row (rewriteprove.go), and swapped in (rewriteswap.go).
//
// THE DESIGN, WITH ITS MEASUREMENTS, is docs/optimization/STORE.md, "Design: the
// store rewrites its own file while it serves".

// RewriteOperation is the operation of every record a rewrite writes.
const RewriteOperation = "store.db.rewrite"

// RewritePolicy is when a rewrite runs and what bounds it. Zero values take the
// defaults, which DefaultRewritePolicy states.
type RewritePolicy struct {
	// FirstLook is how long after the store's start it first looks at its file,
	// and Every how long after that it looks again.
	FirstLook, Every time.Duration
	// AfterFailure is how long no rewrite runs after one that failed.
	AfterFailure time.Duration
	// KeepOld is how long the old file is kept after a swap.
	KeepOld time.Duration
	// PartTime is how long one part copies or compares.
	PartTime time.Duration
	// PartPages is how many pages a part may find waiting in the WAL and still
	// copy them while it holds the write slot.
	PartPages int64
	// MaxChanges bounds the rows remembered as changed between two parts.
	MaxChanges int
	// FewChanges is how many changed rows a part may find for the swap to begin,
	// and SettleParts how many parts are given to come down to it.
	FewChanges, SettleParts int
	// ReadDrain bounds how long a swap waits for the reads in flight.
	ReadDrain time.Duration
	// Tries is how many times a swap is tried, BetweenTries apart.
	Tries        int
	BetweenTries time.Duration
	// Reserve is the free space left to the store beside the second file, with a
	// tenth of the live file on top.
	Reserve int64
	// Observed, when set, is told how every rewrite ended.
	Observed func(RewriteReport)

	// chunkRows and forms are for tests: rows per statement, and the columns
	// stored in another form.
	chunkRows int64
	forms     map[string]columnForm
}

// DefaultRewritePolicy is what the resident store runs with. Its times were
// measured on 2026-12-24 (STORE.md).
var DefaultRewritePolicy = RewritePolicy{
	FirstLook:    10 * time.Minute,
	Every:        24 * time.Hour,
	AfterFailure: 24 * time.Hour,
	KeepOld:      3 * 24 * time.Hour,
	PartTime:     2 * time.Second,
	// 2.2 times the most pages a part found waiting, 118, in three rewrites of a
	// synthetic database of 420 to 590 MB under 50 writes of 6 KB a second
	// (57 parts, 2026-12-24, an M4 Max at a load of 27 to 50).
	PartPages:   256,
	MaxChanges:  200_000,
	FewChanges:  500,
	SettleParts: 20,
	// About three times the slowest read on record, 1.4 s at a load of 151.
	ReadDrain:    4 * time.Second,
	Tries:        3,
	BetweenTries: time.Minute,
	Reserve:      1 << 30,
	chunkRows:    rewriteChunkRows,
}

// or answers value, or fallback when value is the zero value.
func or[T comparable](value, fallback T) T {
	var zero T
	if value == zero {
		return fallback
	}
	return value
}

func (p RewritePolicy) resolve() RewritePolicy {
	def := DefaultRewritePolicy
	p.FirstLook, p.Every = or(p.FirstLook, def.FirstLook), or(p.Every, def.Every)
	p.AfterFailure, p.KeepOld = or(p.AfterFailure, def.AfterFailure), or(p.KeepOld, def.KeepOld)
	p.PartTime, p.PartPages = or(p.PartTime, def.PartTime), or(p.PartPages, def.PartPages)
	p.MaxChanges, p.FewChanges = or(p.MaxChanges, def.MaxChanges), or(p.FewChanges, def.FewChanges)
	p.SettleParts, p.ReadDrain = or(p.SettleParts, def.SettleParts), or(p.ReadDrain, def.ReadDrain)
	p.Tries, p.BetweenTries = or(p.Tries, def.Tries), or(p.BetweenTries, def.BetweenTries)
	p.Reserve, p.chunkRows = or(p.Reserve, def.Reserve), or(p.chunkRows, def.chunkRows)
	return p
}

// RewriteOutcome is how a rewrite ended.
type RewriteOutcome string

const (
	// RewriteReplaced: the new file is in place.
	RewriteReplaced RewriteOutcome = "replaced"
	// RewriteStopped: the store was shut down during it.
	RewriteStopped RewriteOutcome = "stopped"
	// RewriteFailed: it ended on an error, which its record names.
	RewriteFailed RewriteOutcome = "failed"
)

// RewriteReport is what one rewrite did.
type RewriteReport struct {
	Outcome  RewriteOutcome
	Duration time.Duration
	// OldBytes and NewBytes are the two files' sizes, both read once the second
	// file is whole: the live one grows while it is copied, and the second file
	// holds those rows too. For a rewrite that ended before that, OldBytes is the
	// size it began with and NewBytes is zero.
	OldBytes, NewBytes int64
	Parts              int
	// PartHeld is the longest any part held the write slot.
	PartHeld time.Duration
	// WritesHeld and ReadsHeld are the longest any try of the swap held them.
	WritesHeld, ReadsHeld time.Duration
	Tries                 int
	// MostChanged is the most changed rows one part found, MostWaiting the most
	// pages one found waiting in the WAL, and LargestWAL that file's largest size.
	MostChanged int
	MostWaiting int64
	LargestWAL  int64
	// ComparedRows were found equal, and LeftBehind are the ledger rows a rule
	// left out, each with the time its question took.
	ComparedRows, LeftBehind    int64
	CompareTime, LeftBehindTime time.Duration
}

func (r *RewriteReport) notePart(held time.Duration) {
	r.Parts++
	r.PartHeld = max(r.PartHeld, held)
}

// noteWAL keeps the most the WAL was seen to hold.
func (r *RewriteReport) noteWAL(waiting int64, path string) {
	r.MostWaiting = max(r.MostWaiting, waiting)
	if info, err := os.Stat(path + "-wal"); err == nil {
		r.LargestWAL = max(r.LargestWAL, info.Size())
	}
}

// RunRewrites is the resident store's rewrite job. It looks at the file on the
// policy's schedule and rewrites it when that is worth it. It runs until ctx
// ends, and main.go stops it before closing the database.
//
// One goroutine runs it, so there are never two rewrites. It answers an error
// only when the store can no longer serve its database (errStoreUnusable): the
// process then has to end, and the next start opens the file that is there.
func (d *DB) RunRewrites(ctx context.Context, policy RewritePolicy) error {
	policy = policy.resolve()
	next := policy.FirstLook
	for {
		if !d.wait(ctx, next) {
			return nil
		}
		var err error
		if next, err = d.lookAtFile(ctx, policy); err != nil {
			return err
		}
	}
}

// wait waits, and answers false when ctx ended first.
func (d *DB) wait(ctx context.Context, how time.Duration) bool {
	timer := d.jobWaits().NewTimer(how)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// lookAtFile is one look: it deletes an old file kept long enough, and rewrites
// the database when nothing speaks against it. It answers when to look next.
// Its error is errStoreUnusable and nothing else.
func (d *DB) lookAtFile(ctx context.Context, policy RewritePolicy) (time.Duration, error) {
	base := logging.Fields{Operation: RewriteOperation, DatabasePath: d.path}
	fail := func(err error) (time.Duration, error) {
		if ctx.Err() == nil {
			failed := base
			failed.Level, failed.ErrorCause = "error", err.Error()
			d.log.Log(failed, "the look at the database file failed: {cause}", logging.Values{"cause": err.Error()})
		}
		return policy.Every, nil
	}
	kept := d.path + keptFileSuffix
	age, there, err := fileAge(kept, d.now())
	if err != nil {
		return fail(storagef(err, "reading the age of %q", kept))
	}
	if there {
		if age < policy.KeepOld {
			d.log.Log(base, "no rewrite is considered while the file from before the last one is kept age={age} keep_for={keep_for}",
				logging.Values{"age": age.Round(time.Minute).String(), "keep_for": policy.KeepOld.String()})
			return min(policy.Every, policy.KeepOld-age), nil
		}
		if err := d.files.remove(kept); err != nil {
			return fail(storagef(err, "deleting the file kept from before the last rewrite"))
		}
		d.log.Log(base, "deleted the file kept from before the last rewrite age={age}", logging.Values{"age": age.Round(time.Minute).String()})
	}
	// The lock on that file goes with it (replacedFile), and when a person has
	// removed the file. A failure is recorded there, and changes nothing here.
	if err := d.releaseReplaced(); err != nil {
		return policy.Every, nil
	}
	attempt := d.path + rewriteAttemptSuffix
	age, there, err = fileAge(attempt, d.now())
	if err != nil {
		return fail(storagef(err, "reading the age of %q", attempt))
	}
	if there && age < policy.AfterFailure {
		d.log.Log(base, "no rewrite is considered so soon after one that did not finish age={age} wait={wait}",
			logging.Values{"age": age.Round(time.Minute).String(), "wait": policy.AfterFailure.String()})
		return min(policy.Every, policy.AfterFailure-age), nil
	}
	judged, err := d.judgeFile(ctx)
	if err != nil {
		return fail(err)
	}
	d.log.Log(base, "looked at the database file worth_rewriting={worth_rewriting} bytes={bytes} free_bytes={free_bytes} expected_saving={expected_saving} saved_for_good={saved_for_good} saved_by_compressing={saved_by_compressing} ledger_left_behind={ledger_left_behind} duration_ms={duration_ms}",
		logging.Values{"worth_rewriting": judged.worth(), "bytes": judged.bytes, "free_bytes": judged.free, "expected_saving": judged.saving(),
			"saved_for_good": judged.forGood, "saved_by_compressing": judged.frames, "ledger_left_behind": judged.leftBehind, "duration_ms": judged.took.Milliseconds()})
	if !judged.worth() {
		return policy.Every, nil
	}
	free, err := d.files.free(filepath.Dir(d.path))
	if err != nil {
		return fail(storagef(err, "checking the disk space for a rewrite"))
	}
	// THE OLD FILE GIVES NOTHING BACK for as long as it is kept, so what is free
	// now has to be enough beside it.
	need := judged.bytes - judged.free + policy.Reserve + judged.bytes/10
	if free < need {
		// A database set aside never stops a rewrite by being there. But nothing
		// deletes it by itself, so its size stands beside what is missing.
		aside, err := setAsideFiles(d.path)
		if err != nil {
			return fail(err)
		}
		var asideBytes int64
		for _, file := range aside {
			asideBytes += file.Size()
		}
		d.log.Log(base, "the database is worth rewriting, but the disk has too little space for it free_space={free_space} needed={needed} set_aside_bytes={set_aside_bytes}",
			logging.Values{"free_space": free, "needed": need, "set_aside_bytes": asideBytes})
		return policy.Every, nil
	}
	report, err := d.Rewrite(ctx, policy)
	if policy.Observed != nil {
		policy.Observed(report)
	}
	if errors.Is(err, errStoreUnusable) {
		return 0, err
	}
	if report.Outcome == RewriteFailed {
		return policy.AfterFailure, nil
	}
	return policy.Every, nil
}

// Rewrite writes the database anew and swaps the new file in. It records every
// step, and its own end.
//
// A FINISHED FILE GOES IN HOWEVER MUCH SMALLER IT CAME OUT. That is what keeps
// one look's reason from being the next look's: whatever the file was rewritten
// for is no longer in it. Deleting a file for having saved less than was expected
// would leave the reason standing, and the same rewrite would run every day.
//
// THE MARKER IS WRITTEN FIRST and removed on every end but a failure. So a
// rewrite that took the store down with it counts as a failure at the next
// start, and none runs again until AfterFailure has passed.
func (d *DB) Rewrite(ctx context.Context, policy RewritePolicy) (RewriteReport, error) {
	policy = policy.resolve()
	base := logging.Fields{Operation: RewriteOperation, DatabasePath: d.path}
	var report RewriteReport
	started := d.mono()
	err := d.rewrite(ctx, policy, base, &report)
	report.Duration = d.mono().Sub(started)
	attempt := d.path + rewriteAttemptSuffix
	switch {
	case err == nil:
	case ctx.Err() != nil && wasCancelled(err) && !errors.Is(err, errStoreUnusable):
		report.Outcome = RewriteStopped
		d.log.Log(base, "the rewrite was stopped with the store; the database is as it was parts={parts} duration_ms={duration_ms} cause={cause}",
			logging.Values{"parts": report.Parts, "duration_ms": report.Duration.Milliseconds(), "cause": err.Error()})
	default:
		report.Outcome = RewriteFailed
		failed := base
		failed.Level, failed.ErrorCause = "error", err.Error()
		d.log.Log(failed, "the rewrite of the database failed: {cause} parts={parts} tries={tries} writes_held_ms={writes_held_ms} reads_held_ms={reads_held_ms} duration_ms={duration_ms} next_after={next_after}",
			logging.Values{"cause": err.Error(), "parts": report.Parts, "tries": report.Tries, "writes_held_ms": report.WritesHeld.Milliseconds(),
				"reads_held_ms": report.ReadsHeld.Milliseconds(), "duration_ms": report.Duration.Milliseconds(), "next_after": policy.AfterFailure.String()})
		return report, err
	}
	if removeErr := d.files.removeIfThere(attempt); removeErr != nil {
		failed := base
		failed.Level, failed.ErrorCause = "error", removeErr.Error()
		d.log.Log(failed, "removing the marker of the finished rewrite failed, so the next one waits as after a failure: {cause}", logging.Values{"cause": removeErr.Error()})
	}
	return report, err
}

// errNothingSaved is a second file no smaller than the live one, though the look
// before it expected a saving. The look then judges wrongly, which is a fault.
var errNothingSaved = errors.New("the second file is no smaller than the live one")

// errNotCleared is a rewrite that could not put away what it used.
var errNotCleared = errors.New("clearing up after the rewrite failed")

// wasCancelled reports whether err is what a cancelled context made of the
// statement it cut short, and nothing else went wrong with it.
func wasCancelled(err error) bool {
	return !errors.Is(err, errNotCleared) && IsContextError(err)
}

// markAttempt writes the marker, dated by the store's own clock.
func (d *DB) markAttempt() error {
	attempt := d.path + rewriteAttemptSuffix
	if err := os.WriteFile(attempt, nil, 0o600); err != nil {
		return storagef(err, "marking that a rewrite has begun")
	}
	now := time.UnixMilli(d.now())
	if err := os.Chtimes(attempt, now, now); err != nil {
		return storagef(err, "dating the marker of the rewrite")
	}
	return nil
}

// rewrite is Rewrite without its bookkeeping. Whatever it answers, the store
// serves the old file or the new one, unless it answers errStoreUnusable.
func (d *DB) rewrite(ctx context.Context, policy RewritePolicy, base logging.Fields, report *RewriteReport) (err error) {
	if err := d.markAttempt(); err != nil {
		return err
	}
	if err := d.readLiveBytes(ctx, report); err != nil {
		return err
	}
	d.log.Log(base, "the rewrite of the database began bytes={bytes}", logging.Values{"bytes": report.OldBytes})

	recorder, err := d.recordChanges(ctx, policy.MaxChanges)
	if err != nil {
		return err
	}
	clearing := func(failed error) {
		if failed != nil {
			err = errors.Join(err, fmt.Errorf("%w: %w", errNotCleared, failed))
		}
	}
	defer func() {
		if !errors.Is(err, errStoreUnusable) {
			clearing(d.stopRecording(context.WithoutCancel(ctx), recorder))
		}
	}()
	s, err := d.createSecondFile(ctx, policy, recorder, report)
	defer func() {
		if s != nil {
			clearing(s.close())
		}
		// Gone when it has the live name, and worth nothing otherwise.
		if removeErr := d.files.removeIfThere(d.path + rewriteSuffix); removeErr != nil {
			clearing(storagef(removeErr, "deleting the second file"))
		}
	}()
	if err != nil {
		return err
	}
	if err := d.fillSecondFile(ctx, s, base); err != nil {
		return err
	}
	if report.NewBytes >= report.OldBytes {
		return fmt.Errorf("%w: %d bytes, and the live one %d", errNothingSaved, report.NewBytes, report.OldBytes)
	}
	if err := d.trySwap(ctx, s, base); err != nil {
		return err
	}
	report.Outcome = RewriteReplaced
	d.log.Log(base, "the database file was replaced old_bytes={old_bytes} new_bytes={new_bytes} writes_held_ms={writes_held_ms} reads_held_ms={reads_held_ms} part_held_ms={part_held_ms} parts={parts} tries={tries} largest_wal={largest_wal} most_changed={most_changed} most_waiting_pages={most_waiting_pages}, and the old one is kept as {kept_as}",
		logging.Values{"old_bytes": report.OldBytes, "new_bytes": report.NewBytes, "writes_held_ms": report.WritesHeld.Milliseconds(), "reads_held_ms": report.ReadsHeld.Milliseconds(),
			"part_held_ms": report.PartHeld.Milliseconds(), "parts": report.Parts, "tries": report.Tries, "largest_wal": report.LargestWAL,
			"most_changed": report.MostChanged, "most_waiting_pages": report.MostWaiting, "kept_as": d.path + keptFileSuffix})
	return nil
}

// readLiveBytes notes how large the live database is now. It is counted in
// pages, as the new file is: the file on disk lacks what is still in the WAL.
func (d *DB) readLiveBytes(ctx context.Context, report *RewriteReport) error {
	if err := d.read.queryRow(ctx, []any{&report.OldBytes}, databaseBytes); err != nil {
		return storagef(err, "reading the size of the live database")
	}
	return nil
}

// fillSecondFile copies, indexes and proves the second file, and notes the size
// of both.
func (d *DB) fillSecondFile(ctx context.Context, s *secondFile, base logging.Fields) error {
	report, from := s.report, d.mono()
	took := func() int64 {
		now := d.mono()
		defer func() { from = now }()
		return now.Sub(from).Milliseconds()
	}
	for !s.copied() {
		if err := s.runPart(ctx, s.copyRows); err != nil {
			return err
		}
	}
	d.log.Log(base, "copied every row parts={parts} part_held_ms={part_held_ms} largest_wal={largest_wal} duration_ms={duration_ms}",
		logging.Values{"parts": report.Parts, "part_held_ms": report.PartHeld.Milliseconds(), "largest_wal": report.LargestWAL, "duration_ms": took()})
	if err := s.buildIndexes(ctx); err != nil {
		return err
	}
	d.log.Log(base, "built the indexes count={count} duration_ms={duration_ms}", logging.Values{"count": len(s.indexes), "duration_ms": took()})
	if err := s.checkIntegrity(ctx); err != nil {
		return err
	}
	d.log.Log(base, "SQLite's integrity_check passed on the new file duration_ms={duration_ms}", logging.Values{"duration_ms": took()})
	s.proving = true
	for !s.proven() {
		if err := s.runPart(ctx, s.proveRows); err != nil {
			return err
		}
	}
	d.log.Log(base, "compared every row with the live file rows={rows} rows_ms={rows_ms} left_behind={left_behind} left_behind_ms={left_behind_ms} duration_ms={duration_ms}",
		logging.Values{"rows": report.ComparedRows, "rows_ms": report.CompareTime.Milliseconds(), "left_behind": report.LeftBehind, "left_behind_ms": report.LeftBehindTime.Milliseconds(), "duration_ms": took()})
	var err error
	if report.NewBytes, err = s.bytes(ctx); err != nil {
		return err
	}
	return d.readLiveBytes(ctx, report)
}

// runPart is part with its count kept in the report.
func (s *secondFile) runPart(ctx context.Context, work func(context.Context) error) error {
	changed, err := s.part(ctx, work)
	s.report.MostChanged = max(s.report.MostChanged, changed)
	return err
}

// errChangesKeptComing is a swap put off because no part found few changed rows.
var errChangesKeptComing = errors.New("every part found more changed rows than a swap may hold writes for")

// settle runs parts until one finds few changed rows, and flushes the second
// file, so that the swap has little left to copy and to flush.
func (s *secondFile) settle(ctx context.Context) error {
	for range s.policy.SettleParts {
		changed, err := s.part(ctx, nil)
		if err != nil {
			return err
		}
		s.report.MostChanged = max(s.report.MostChanged, changed)
		if changed <= s.policy.FewChanges {
			return s.flush()
		}
	}
	return &notNow{cause: errChangesKeptComing}
}

// trySwap swaps the second file in, trying again after what passes: a read that
// would not end, another process holding the file, or a burst of writes. A try
// that is not the last is recorded at info and leaves reads and writes going.
func (d *DB) trySwap(ctx context.Context, s *secondFile, base logging.Fields) error {
	for try := 1; ; try++ {
		s.report.Tries = try
		err := s.settle(ctx)
		if err == nil {
			err = s.swap(ctx)
		}
		var passes *notNow
		if err == nil || !errors.As(err, &passes) {
			return err
		}
		if try >= s.policy.Tries {
			return fmt.Errorf("try %d of %d: %w", try, s.policy.Tries, err)
		}
		d.log.Log(base, "try {try} of {tries} to swap the files did not happen and is made again in {again_in}: {cause}",
			logging.Values{"try": try, "tries": s.policy.Tries, "again_in": s.policy.BetweenTries.String(), "cause": passes.cause.Error()})
		if err := s.waitForNextTry(ctx); err != nil {
			return err
		}
	}
}

// waitForNextTry lets the time between two tries pass, with a part of the copy
// right after the failed one, so the set of changed rows starts small.
func (s *secondFile) waitForNextTry(ctx context.Context) error {
	if err := s.runPart(ctx, nil); err != nil {
		return err
	}
	if !s.d.wait(ctx, s.policy.BetweenTries) {
		return ctx.Err()
	}
	return nil
}

// fileJudgement is what a look says a rewrite would save.
type fileJudgement struct {
	// bytes is the live file's size and free what its free pages hold.
	bytes, free int64
	// forGood is what a rewrite would take off once and never have to again:
	// retired indexes, ledger rows nobody asks about, and what frames shed by
	// being compressed, which is also in frames.
	forGood, frames int64
	// leftBehind is the share of the ledger's rows that would be left out, by
	// its sample, and zero when it was not asked.
	leftBehind float64
	took       time.Duration
}

// saving is what a rewrite is expected to take off.
func (j fileJudgement) saving() int64 { return j.free + j.forGood }

// worth reports whether enough of the file would go: a third of it, or a fifth
// that would stay gone. Free pages are filled again by the rows to come, so
// taking them off is worth less than what never comes back.
//
// NEITHER CAN HOLD AGAIN BECAUSE OF THE SAME BYTES: a rewrite leaves no free page
// and no retired index, and it stores every frame as storedForm answers it, which
// is what the next look compares with.
func (j fileJudgement) worth() bool {
	return j.bytes > 0 && (j.saving()*3 >= j.bytes || j.forGood*5 >= j.bytes)
}

// ledgerSample and frameSample are how many rows of each table a look reads to
// judge the rest by. Frames need more: a few long ones hold half of the bytes.
const (
	ledgerSample = 1000
	frameSample  = 4000
)

// judgeFile reads what a rewrite would save. The free pages stand in the file's
// header, and the frames are judged by a sample. Only while a retired index is
// there does it also measure the ledger and that index, which reads all their
// pages, and judge a sample of the ledger's rows: once they are gone, a rewrite
// leaves no more of the ledger behind than its sweep does.
func (d *DB) judgeFile(ctx context.Context) (fileJudgement, error) {
	started := d.mono()
	var pages, freePages, pageSize int64
	for _, pragma := range []struct {
		sql  string
		into *int64
	}{{"PRAGMA page_count", &pages}, {"PRAGMA freelist_count", &freePages}, {"PRAGMA page_size", &pageSize}} {
		if err := d.read.queryRow(ctx, []any{pragma.into}, pragma.sql); err != nil {
			return fileJudgement{}, storagef(err, "reading %s to judge the database file", pragma.sql)
		}
	}
	judged := fileJudgement{bytes: pages * pageSize, free: freePages * pageSize}
	var err error
	if judged.frames, err = d.sampleFrames(ctx); err != nil {
		return fileJudgement{}, err
	}
	judged.forGood = judged.frames
	named, err := d.scanStringPairs(ctx, `SELECT name, tbl_name FROM sqlite_schema WHERE type = 'index' OR name = ?`, ledgerTable)
	if err != nil {
		return fileJudgement{}, storagef(err, "reading the indexes to judge the database file")
	}
	var retired, ledger []string
	for _, tree := range named {
		switch {
		case contains(retiredIndexes, tree[0]):
			retired = append(retired, tree[0])
		case tree[1] == ledgerTable:
			ledger = append(ledger, tree[0])
		}
	}
	if len(retired) == 0 {
		judged.took = d.mono().Sub(started)
		return judged, nil
	}
	retiredBytes, err := d.treeBytes(ctx, retired)
	if err != nil {
		return fileJudgement{}, err
	}
	ledgerBytes, err := d.treeBytes(ctx, ledger)
	if err != nil {
		return fileJudgement{}, err
	}
	if judged.leftBehind, err = d.sampleLedger(ctx); err != nil {
		return fileJudgement{}, err
	}
	judged.forGood += retiredBytes + int64(math.Round(judged.leftBehind*float64(ledgerBytes)))
	judged.took = d.mono().Sub(started)
	return judged, nil
}

// treeBytes is what the pages of the named tables and indexes add up to. Each is
// a read of its own, so no snapshot is held for all of them.
func (d *DB) treeBytes(ctx context.Context, names []string) (int64, error) {
	var total int64
	for _, name := range names {
		var bytes int64
		if err := d.read.queryRow(ctx, []any{&bytes}, `SELECT coalesce(sum(pgsize), 0) FROM dbstat WHERE name = ? AND aggregate = TRUE`, name); err != nil {
			return 0, storagef(err, "measuring %s to judge the database file", name)
		}
		total += bytes
	}
	return total, nil
}

// sampleRows reads COUNT rows spread evenly over a table's rowids, each with a
// query of its own that binds the rowid to start at. It reads none of an empty
// table.
func (d *DB) sampleRows(ctx context.Context, table string, count int64, query string, into any, judge func()) error {
	var first, last *int64
	if err := d.read.queryRow(ctx, []any{&first, &last}, fmt.Sprintf(`SELECT (SELECT min(rowid) FROM %[1]s), (SELECT max(rowid) FROM %[1]s)`, table)); err != nil {
		return storagef(err, "reading the range of %s to judge it", table)
	}
	if first == nil {
		return nil
	}
	for i := range count {
		at := *first + int64(float64(*last-*first)*float64(i)/float64(count))
		if err := d.read.queryRow(ctx, []any{into}, query, at); err != nil {
			return storagef(err, "judging a sample of %s", table)
		}
		judge()
	}
	return nil
}

// sampleLedger judges ledgerSample rows spread evenly over the ledger by the
// rules of the copy, and answers the share that would be left behind.
func (d *DB) sampleLedger(ctx context.Context) (float64, error) {
	query := `SELECT ` + ledgerLeftBehind("main", "e.frame", d.now()-lateResendAge.Milliseconds()) + ` FROM write_ledger l WHERE l.rowid >= ? ORDER BY l.rowid LIMIT 1`
	var behind bool
	var left int
	err := d.sampleRows(ctx, ledgerTable, ledgerSample, query, &behind, func() {
		if behind {
			left++
		}
	})
	return float64(left) / ledgerSample, err
}

// sampleFrames answers how many bytes the entries' frames would shed by being
// stored as a rewrite stores them, judged by frameSample rows. A row that is
// compressed already, or that does not shrink, sheds none.
func (d *DB) sampleFrames(ctx context.Context) (int64, error) {
	var frame []byte
	var shed int64
	if err := d.sampleRows(ctx, "entry", frameSample, `SELECT frame FROM entry WHERE position >= ? ORDER BY position LIMIT 1`, &frame, func() {
		shed += int64(len(frame) - len(storedForm(frame)))
	}); err != nil || shed == 0 {
		return 0, err
	}
	var rows int64
	if err := d.read.queryRow(ctx, []any{&rows}, `SELECT count(*) FROM entry`); err != nil {
		return 0, storagef(err, "counting the entries to judge their frames")
	}
	return int64(math.Round(float64(shed) / frameSample * float64(rows))), nil
}
