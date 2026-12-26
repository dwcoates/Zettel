package main

// pickup.go — WHAT WAS READ IS COUNTED, AND STATED ONCE A BURST.
//
// Each batch read used to write one INFO `tail-pickup`: 34,000 on 2026-12-23, 14%
// of the records left, and a reader the kernel wakes reads smaller batches, so
// there would be more. What they said is kept, in three places:
//
//   - EACH PICKUP is stated as before, at debug. THE FIRST OF A FILE BY THIS
//     PROCESS stays INFO: it is what says that the file is read at all.
//   - A FILE'S BURST is one INFO `pickup-burst`: the offsets it went from and to,
//     its batches and records, and its slowest pickup. It is stated once the file
//     has been quiet for a rescan interval, when the file is dropped, and as the
//     process stops.
//   - EVERY DELAY goes into zettel_sidecar_pickup_seconds.
//
// THE DELAY of a pickup is from the vendor's timestamp on its last record that
// carries one to the store's answer. A spool's bytes carry none.
//
// A RESTART'S BACKLOG IS NO DELAY. A record from before this process began
// producing was waiting for a reader and not for this one, and a re-derivation
// (heal.go) reads again what was read long ago, as does a watch that starts over at
// its turn's first record (rewindOnce). None of them is counted or timed; all are
// in their file's burst.
//
// DURING STARTUP CATCH-UP every pickup is INFO, which the catch-up window levels
// and tallies (catchupOperations), and the bursts so far are stated as the window
// ends. So the boot walk's bursts are tallied like its pickups, and one stated
// after the window is news.

import (
	"sort"
	"time"

	sharedlogging "zettel/logging"
	"zettel/shim-claude-sidecar/internal/convert"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/tail"

	"github.com/prometheus/client_golang/prometheus"
)

// pickedFile is a file under one name: another file that takes the name is
// picked up for the first time.
type pickedFile struct{ path, fileID string }

// pickupBurst is what was read of one file since it was last quiet.
type pickupBurst struct {
	fileID, taskID, kind string
	from, to             int64
	batches, records     int
	last                 time.Time
	// slowest is the longest delay, of the pickup whose record is from slowestAt;
	// zero while no pickup had one.
	slowest   time.Duration
	slowestAt time.Time
}

// pickups accounts for what was read. It is process-scoped: a store outage ends
// no burst, for a file is read on from where the store left it.
type pickups struct {
	first  map[pickedFile]bool // each file picked up already
	bursts map[string]*pickupBurst
	delays prometheus.Histogram
	log    *logging.Bound
}

func newPickups(log *logging.Bound) *pickups {
	return &pickups{
		first:  map[pickedFile]bool{},
		bursts: map[string]*pickupBurst{},
		delays: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "zettel_sidecar_pickup_seconds",
			Help: "From the vendor's timestamp on a batch's last record to the store's answer that holds it.",
			// From a read the kernel's report prompted, about 10ms, through the 30s
			// a change nothing reported waits for its rescan, to a store outage.
			Buckets: []float64{.005, .01, .02, .04, .08, .15, .3, .6, 1.2, 2.5, 5, 10, 30, 60, 300},
		}),
		log: log,
	}
}

// notePickup accounts for one batch the store has just taken. healing says it was
// part of a re-derivation. A batch that ends where an earlier watch had read to
// holds nothing new, and its last record's time says nothing of this read.
func (s *sidecar) notePickup(path string, w *watched, result tail.PollResult, answered time.Time, healing bool) {
	var recordAt time.Time
	again := result.Next.GetOffset() <= w.readTo
	if ms := convert.ParseInstant(result.LastTimestamp); ms != 0 && !healing && !again && !s.isBacklog(ms) {
		recordAt = time.UnixMilli(ms)
	}
	s.pickups.note(path, w, result, answered, recordAt, !s.catchupEnded)
}

// note counts a batch, states it, and adds it to its file's burst. recordAt is
// its last record's time, zero when the batch has no delay to speak of.
func (p *pickups) note(path string, w *watched, result tail.PollResult, answered, recordAt time.Time, catchingUp bool) {
	fileID, to, kind := result.Next.GetFileId(), result.Next.GetOffset(), w.target.Kind.String()
	file := pickedFile{path: path, fileID: fileID}
	news := catchingUp || !p.first[file]
	p.first[file] = true
	bound := p.log.With(logging.Context{Operation: "tail-pickup", Path: path, TaskID: w.target.TaskID, FileID: fileID, Offset: logging.Off(to)})
	if news {
		stateNews(bound, len(result.Entries), kind)
	} else {
		bound.LogVerbose("picked up {entries_length} record(s) kind={kind}", logging.Values{"entries_length": len(result.Entries), "kind": kind})
	}

	burst := p.bursts[path]
	if burst != nil && (burst.fileID != fileID || burst.to != result.From) {
		// ANOTHER FILE, or the same one read again from somewhere else: the burst
		// would name a range that was not read through.
		p.state(path)
		burst = nil
	}
	if burst == nil {
		burst = &pickupBurst{fileID: fileID, taskID: w.target.TaskID, kind: kind, from: result.From}
		p.bursts[path] = burst
	}
	burst.to, burst.last = to, answered
	burst.batches++
	burst.records += len(result.Entries)
	if recordAt.IsZero() {
		return
	}
	// THE WALL CLOCK CAN BE SET BACK between the vendor's reading of it and ours,
	// and a histogram's sum must not fall.
	delay := max(answered.Sub(recordAt), 0)
	p.delays.Observe(delay.Seconds())
	if burst.slowestAt.IsZero() || delay > burst.slowest {
		burst.slowest, burst.slowestAt = delay, recordAt
	}
}

// stateNews states one pickup at INFO, in the words of every other.
func stateNews(bound *logging.Bound, entries int, kind string) {
	bound.Log("picked up {entries_length} record(s) kind={kind}", logging.Values{"entries_length": entries, "kind": kind})
}

// stateQuiet states every burst that has had no pickup since then.
func (p *pickups) stateQuiet(since time.Time) {
	var quiet []string
	for path, burst := range p.bursts {
		if !burst.last.After(since) {
			quiet = append(quiet, path)
		}
	}
	p.state(quiet...)
}

// stateAll states every burst there is.
func (p *pickups) stateAll() {
	paths := make([]string, 0, len(p.bursts))
	for path := range p.bursts {
		paths = append(paths, path)
	}
	p.state(paths...)
}

// state states and forgets the bursts of paths. One with none is passed over.
func (p *pickups) state(paths ...string) {
	sort.Strings(paths)
	for _, path := range paths {
		burst := p.bursts[path]
		if burst == nil {
			continue
		}
		delete(p.bursts, path)
		bound := p.log.With(logging.Context{
			Operation: "pickup-burst", Path: path, TaskID: burst.taskID, FileID: burst.fileID,
			Offset: logging.Off(burst.to), Repeat: logging.Repeat(burst.batches),
		})
		if burst.slowestAt.IsZero() {
			bound.Log("read from {from_offset} to {offset}: {records} record(s) in {batches} batch(es) kind={kind}, and no delay to tell of", logging.Values{
				"from_offset": burst.from, "offset": burst.to, "records": burst.records, "batches": burst.batches, "kind": burst.kind})
			continue
		}
		bound.Log("read from {from_offset} to {offset}: {records} record(s) in {batches} batch(es) kind={kind}; the slowest pickup was durable {slowest_ms}ms after its record's {slowest_record_at}", logging.Values{
			"from_offset": burst.from, "offset": burst.to, "records": burst.records, "batches": burst.batches, "kind": burst.kind,
			"slowest_ms": burst.slowest.Milliseconds(), "slowest_record_at": sharedlogging.Timestamp(burst.slowestAt)})
	}
}
