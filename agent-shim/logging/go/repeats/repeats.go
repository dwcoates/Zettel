// Package repeats counts a log record that says again what the record before
// it said, instead of letting it be written again (logging-contract.md
// "Repeated records"). It sits between a runtime's logger and one of its
// sinks: the logger asks Admit whether a record is to be written, and is
// handed each count when its window ends.
//
// WHAT REPEATS. A record whose Identity and context both equal those of a
// record written in full less than Window ago. A call may declare context
// fields that only MEASURE (a duration, a port), whose values need not match;
// declaring none is the default, and then the whole context must.
//
// WHAT IS WRITTEN. The first record, in full and at once. Its repeats are
// counted, and when its window ends one record of the same site says how many
// there were, from when to when, and the least and greatest value of each
// measuring field (Count). No repeat, no such record.
//
// ONLY INFO RECORDS ARE FOLDED: Admit answers "write it" for every other. A
// warning or an error is each news, and a debug record is written only where
// someone asked to see every step, or a test counts them.
//
// THE TABLE HOLDS A RECORD FOR ITS WINDOW AND NO LONGER. One timer ends every
// window that is over, whether or not the sink is written to again, and a
// table with none open holds nothing: a process keeps a Folder for each file
// it writes, hundreds of them, and most are quiet.
//
// NO COUNT IS LOST BUT TO A KILL. A count leaves the table only in the hands
// of the writer that writes it (Options.Write), under the lock its sink is
// written, rolled and closed under, and Flush writes every open one into a
// file about to be let go of (logging.HeldSink). So a roll, a close and a
// window's end can meet in any order, and each count is written once.
//
// The table is an exact one: a repeat is found by the bytes of what it says,
// never by a hash alone, so two different records can never be taken for one.
package repeats

import (
	"bytes"
	"fmt"
	"hash/maphash"
	"slices"
	"sync"
	"time"

	"zettel/logging"
	"zettel/logging/clock"
	"zettel/logging/logsite"
)

const (
	// Window is how long after a record written in full its repeats are
	// counted. proto/vocab/log-repeats.json holds every runtime to it.
	Window = 60 * time.Second
	// TableSize is how many records one sink's table holds open. Replaying the
	// standing logs through tables of 8 to 4096 (2026-12-24), 256 folded all
	// that any size could in the store's, the sidecar's and the busiest
	// workspaces' logs (7.09 of 29.7 MB, 64.5 of 83.0 MB), where 64 still
	// missed 14 MB of the last. Only the daemon's run log gained past it, 0.3
	// MB of 11.7.
	TableSize = 256
	// TableBytes bounds the table's KEYS, together: a record's context is
	// whatever its call had in hand. The same logs' records held 0.2 to 0.6 KB
	// each at the median and 1.4 KB at the 99th percentile, so a full table of
	// ordinary records stays well inside it.
	//
	// It does not bound the copy a slot also keeps of its record's fields once
	// the record repeats. A copied string shares the caller's bytes and costs
	// about as much as it does in the key; a list or a map is copied whole,
	// each of its values boxed, at several times what it takes in the key.
	TableBytes = 1 << 20
	// keptKeyBytes is the largest key buffer handed from a record dropped for
	// want of room to the one that takes its place, which is what keeps a full
	// table from allocating for every record.
	keptKeyBytes = 4 << 10
	// foldedLevel is the one level whose records repeat.
	foldedLevel = "info"
)

// The context fields of a count record, and the two of a measuring field's
// range. proto/vocab/log-repeats.json is their contract.
const (
	FieldRepeats     = "repeats"
	FieldFirstRepeat = "first_repeat"
	FieldLastRepeat  = "last_repeat"
	FieldLeast       = "least"
	FieldGreatest    = "greatest"
)

// Identity is everything a record says besides its context and its instant.
// It is part of what must match, so a writer fills in every one it knows.
type Identity struct {
	Runtime   string
	Level     string
	Verbosity string
	Operation string
	Site      string
	Template  string
	// Message is set only for a record whose writer was handed the message
	// already rendered (the daemon's, of a client's record). Otherwise the
	// message follows from the template and the context.
	Message string
	PID     int

	WorkspaceDir    string
	WorkspaceID     string
	ZettelSessionID string
	ClaudeSessionID string
	RequestID       string
}

// field is the identity a template may name as it names a context field: a
// writer that takes them from its call's context (the daemon's) moves them out
// of it.
func (id *Identity) field(name string) (string, bool) {
	switch name {
	case "workspace_dir":
		return id.WorkspaceDir, true
	case "workspace_id":
		return id.WorkspaceID, true
	case "zettel_session_id":
		return id.ZettelSessionID, true
	case "claude_session_id":
		return id.ClaudeSessionID, true
	case "request_id":
		return id.RequestID, true
	}
	return "", false
}

// Count is one window's repeats, as the record that states them.
type Count struct {
	// Identity is the repeated record's own.
	Identity Identity
	// Message is the repeated record's message, each measuring field shown
	// as its range.
	Message string
	// Context is the repeated record's context, each measuring field holding
	// its range, with the count's own fields added. It is the caller's.
	Context map[string]any
}

// AfterFunc runs f once after d, unless the stop it answers is called first.
type AfterFunc func(d time.Duration, f func()) (stop func() bool)

// SystemAfterFunc is the one production AfterFunc.
func SystemAfterFunc(d time.Duration, f func()) (stop func() bool) {
	return clock.System{}.AfterFunc(d, f).Stop
}

// Options are a Folder's collaborators. All are required.
type Options struct {
	// Write writes one count. It takes the lock its sink is written and let
	// go of under, calls take exactly once, and writes what take answers. A
	// take that answers false has nothing to write: a Flush got there first.
	// It is called with none of the Folder's locks held, and what it cannot
	// write is its own to report.
	Write func(take func() (Count, bool))
	// Now is the clock the records are stamped by. It is called with the
	// Folder's lock held.
	Now func() time.Time
	// AfterFunc schedules the end of the windows open.
	AfterFunc AfterFunc
}

// Verdict is what is to become of a record.
type Verdict int

const (
	// Full: the record is written in full.
	Full Verdict = iota
	// Counted: it repeats one that was, and is not written.
	Counted
	// Closed: the Folder's sink is being let go of for good, so the record
	// belongs in whatever sink has taken its place.
	Closed
)

// Ticket names the record an Admit let through, for Refused.
type Ticket struct {
	slot       *slot
	generation uint64
}

// Folder is one sink's table of records whose window is open. It is safe for
// concurrent use.
type Folder struct {
	write     func(take func() (Count, bool))
	now       func() time.Time
	afterFunc AfterFunc
	seed      maphash.Seed

	// mu is a leaf. What is called with it held is the clock, Flush's own
	// writer, and the String method of a value that is itself a plain number
	// or string; never an error's or any other value's method, which may do
	// what it likes, a log call included.
	mu sync.Mutex
	// heads maps a key's hash to its first slot; slot.chain holds the others
	// of the same hash. It is nil while no slot is open.
	heads map[uint64]*slot
	// oldest and newest end the list of open slots, in the order their
	// records were written.
	oldest, newest *slot
	open, held     int
	generation     uint64
	closed         bool

	// timer is the timer set or running, and 0 exactly when no slot is open;
	// timers numbers them, so one that fires as it is stopped does nothing.
	timer, timers uint64
	stop          func() bool
	// due is when the timer set fires.
	due time.Time
}

// slot is one record written in full, and the repeats of it since.
type slot struct {
	// generation is this record's own, and 0 once the slot is dropped, so a
	// ticket of an earlier record never touches a later one.
	generation uint64
	identity   Identity
	key        []byte
	hash       uint64
	at         time.Time

	older, newer, chain *slot

	repeats     int
	first, last time.Time
	said        said
	ranges      []span
}

// New answers an empty Folder.
func New(o Options) *Folder {
	if o.Write == nil || o.Now == nil || o.AfterFunc == nil {
		panic("repeats: New needs a writer, a clock and an AfterFunc")
	}
	return &Folder{write: o.Write, now: o.Now, afterFunc: o.AfterFunc, seed: maphash.MakeSeed()}
}

// Admit answers what is to become of the record of ID and FIELDS, stamped AT.
// MEASURING names the fields its call declared as measuring only. A writer
// whose sink then refuses the record tells Refused, so no repeat is ever
// counted against a record that was never written.
//
// The writer renders the record's message first, so that a template its fields
// do not fill panics on the call that wrote it, never when a count is made.
//
// A measuring field holds a number; any other value is a defect of the call,
// and panics.
func (f *Folder) Admit(id Identity, at time.Time, fields map[string]any, measuring []string) (Ticket, Verdict) {
	if id.Level != foldedLevel || holdsCountField(fields) {
		return Ticket{}, Full
	}
	// Wall time alone: the monotonic clock stands still while the host
	// sleeps, and a record from before a sleep is not one of a moment ago.
	at = at.Round(0)
	s := scratches.Get().(*scratch)
	defer scratches.Put(s)
	s.encode(&id, fields, measuring)
	hash := maphash.Bytes(f.seed, s.key)

	var kept said
	var spare *slot
	f.mu.Lock()
	defer f.mu.Unlock()
	for !f.closed {
		e := f.findLocked(hash, s.key)
		switch {
		case e == nil && f.open > 0 && (f.open >= TableSize || f.held+len(s.key) > TableBytes):
			spare = f.endLocked(f.oldest)
		case e == nil:
			return f.insertLocked(spare, id, at, hash, s.key), Full
		case left(e.at, at) <= 0:
			spare = f.endLocked(e)
		case e.repeats == 0 && kept.fields == nil:
			// The first repeat keeps what the record says, whose copy calls
			// its values' own methods.
			f.unlocked(func() { kept = keep(fields, measuring) })
		default:
			e.countLocked(at, kept, fields, measuring)
			return Ticket{}, Counted
		}
	}
	return Ticket{}, Closed
}

// left is how much of the window of a record stamped AT is left at NOW, and 0
// or less when it is over. Two goroutines may stamp their records in one order
// and get here in the other, so NOW may be a little before AT; a whole window
// before it, the clock was set back and the record is of another time.
func left(at, now time.Time) time.Duration {
	since := now.Sub(at)
	if since <= -Window {
		return 0
	}
	return Window - since
}

// unlocked runs DO with mu let go of.
func (f *Folder) unlocked(do func()) {
	f.mu.Unlock()
	defer f.mu.Lock()
	do()
}

// holdsCountField reports whether FIELDS names a count record's own field: a
// count another writer already made, or a call's field of that name, which a
// count could not be told from.
func holdsCountField(fields map[string]any) bool {
	for _, name := range [...]string{FieldRepeats, FieldFirstRepeat, FieldLastRepeat} {
		if _, ok := fields[name]; ok {
			return true
		}
	}
	return false
}

// Refused forgets the record T names, which its sink did not take: the next
// one like it is written in full. Repeats counted meanwhile are written.
func (f *Folder) Refused(t Ticket) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t.slot != nil && t.slot.generation == t.generation {
		f.endLocked(t.slot)
	}
}

// Close has every later Admit answer Closed. It is for a sink about to be let
// go of for good, and comes before the Flush that writes its open counts, so
// none is opened behind that Flush; a sink that only rolls is not closed.
func (f *Folder) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

// Flush hands every open count to WRITE, oldest first, and empties the table,
// so the next record like any of them is written in full. It is for a sink
// about to be rolled or closed, whose lock the caller holds; WRITE must not
// come back to the Folder, and a count its sink refuses is its own to report.
func (f *Folder) Flush(write func(Count)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.oldest != nil {
		e := f.oldest
		f.dropLocked(e)
		if e.repeats > 0 {
			write(e.count())
		}
	}
}

// FlushInto is Flush for a sink that must not be let go of owing a count:
// each is written, as LINE encodes it, with WRITE, and one that WRITE refuses
// is handed to REFUSED. Every count is tried, and the first refusal answered.
func (f *Folder) FlushInto(write func(line []byte) error, line func(Count) []byte, refused func(line []byte)) error {
	var first error
	lost := 0
	f.Flush(func(c Count) {
		encoded := line(c)
		if err := write(encoded); err != nil {
			refused(encoded)
			lost++
			if first == nil {
				first = err
			}
		}
	})
	if first != nil {
		return fmt.Errorf("repeats: %d counts of repeated records were refused, the first: %w", lost, first)
	}
	return nil
}

// GiveUp closes the Folder and answers the line LINE encodes of each open
// count, oldest first. It is for a sink that has failed: its writer says them
// somewhere else, and every later record comes back to meet the failure
// instead of being counted against one the sink refused.
func (f *Folder) GiveUp(line func(Count) []byte) [][]byte {
	f.Close()
	var lines [][]byte
	f.Flush(func(c Count) { lines = append(lines, line(c)) })
	return lines
}

// WriteEach hands each of LINES to WRITE, whatever became of the one before,
// and answers those it refused, joined, with the first refusal.
func WriteEach(write func(line []byte) error, lines ...[]byte) (refused []byte, first error) {
	for _, line := range lines {
		if err := write(line); err != nil {
			refused = append(refused, line...)
			if first == nil {
				first = err
			}
		}
	}
	return refused, first
}

// endLocked ends E's window: its repeats, if any, are written and the slot
// dropped. A slot that had none is answered, for the record that takes its
// place. mu is let go of while a count is written.
func (f *Folder) endLocked(e *slot) *slot {
	if e.repeats == 0 {
		f.dropLocked(e)
		return e
	}
	generation := e.generation
	f.unlocked(func() {
		f.write(func() (Count, bool) {
			if !f.take(e, generation) {
				return Count{}, false
			}
			return e.count(), true
		})
	})
	if e.generation == generation {
		panic("repeats: the writer was handed a count and did not take it")
	}
	return nil
}

// take drops E, when it still is the record GENERATION, and answers whether
// it was: the caller alone holds it from then on.
func (f *Folder) take(e *slot, generation uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e.generation != generation {
		return false
	}
	f.dropLocked(e)
	return true
}

// nextLocked answers the open slot whose window ends first, the oldest of
// those that end together, and how much of it is left at NOW. It looks at
// each: a clock that was set back leaves a later record the earlier end.
func (f *Folder) nextLocked(now time.Time) (*slot, time.Duration) {
	now = now.Round(0)
	next, least := f.oldest, left(f.oldest.at, now)
	for e := next.newer; e != nil; e = e.newer {
		if l := left(e.at, now); l < least {
			next, least = e, l
		}
	}
	return next, least
}

// armLocked sets the one timer to fire once D has passed since NOW, and never
// later than a whole Window, whatever the clock reads. One set before it is
// stopped, or does nothing if it is firing already.
func (f *Folder) armLocked(now time.Time, d time.Duration) {
	if f.stop != nil {
		f.stop()
	}
	d = min(max(d, 0), Window)
	f.timers++
	timer := f.timers
	f.timer, f.due = timer, now.Add(d)
	f.stop = f.afterFunc(d, func() { f.expire(timer) })
}

// expire is what the timer runs: it ends every window that is over, and sets
// the timer again while one is open. A table emptied meanwhile, by a Flush or
// by the last window's end, has no timer, and one filled since has its own.
func (f *Folder) expire(timer uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.timer == timer {
		now := f.now()
		e, d := f.nextLocked(now)
		if d > 0 {
			f.armLocked(now, d)
			return
		}
		f.endLocked(e)
	}
}

// countLocked counts one repeat of E's record, stamped AT. The first keeps
// KEPT, what the record said.
func (e *slot) countLocked(at time.Time, kept said, fields map[string]any, measuring []string) {
	if e.repeats == 0 {
		e.first, e.last = at, at
		e.said = kept
	}
	e.repeats++
	if at.Before(e.first) {
		e.first = at
	}
	if at.After(e.last) {
		e.last = at
	}
	e.ranges = widen(e.ranges, fields, measuring)
}

// count is the slot's repeats as a record.
func (e *slot) count() Count {
	context := make(map[string]any, len(e.said.fields)+len(e.ranges)+3)
	for name, v := range e.said.fields {
		context[name] = v
	}
	for _, r := range e.ranges {
		context[r.name] = map[string]any{FieldLeast: r.least.value, FieldGreatest: r.greatest.value}
	}
	message := e.identity.Message
	if message == "" {
		message = e.message()
	}
	context[FieldRepeats] = e.repeats
	context[FieldFirstRepeat] = logging.Timestamp(e.first)
	context[FieldLastRepeat] = logging.Timestamp(e.last)
	return Count{Identity: e.identity, Message: message, Context: context}
}

// message renders the record's template, a measuring field as its range.
func (e *slot) message() string {
	text, err := logsite.Render(e.identity.Template, func(name string) (string, bool) {
		for _, r := range e.ranges {
			if r.name == name {
				return r.text(), true
			}
		}
		if text, ok := e.said.texts[name]; ok {
			return text, true
		}
		if v, ok := e.said.fields[name]; ok {
			return logsite.Text(v), true
		}
		return e.identity.field(name)
	})
	if err != nil {
		// The writer rendered the first record from this template and these
		// names.
		panic(fmt.Sprintf("repeats: the count of operation %s cannot be rendered: %v", e.identity.Operation, err))
	}
	return text
}

func (f *Folder) findLocked(hash uint64, key []byte) *slot {
	for e := f.heads[hash]; e != nil; e = e.chain {
		if bytes.Equal(e.key, key) {
			return e
		}
	}
	return nil
}

// insertLocked opens a slot for a record written in full: SPARE, one just
// dropped, or a new one when it is nil.
func (f *Folder) insertLocked(spare *slot, id Identity, at time.Time, hash uint64, key []byte) Ticket {
	if spare == nil {
		spare = new(slot)
	}
	buffer := spare.key[:0]
	if cap(buffer) > keptKeyBytes {
		buffer = nil
	}
	if f.heads == nil {
		f.heads = map[uint64]*slot{}
	}
	f.generation++
	e := spare
	*e = slot{
		generation: f.generation, identity: id, key: append(buffer, key...), hash: hash, at: at,
		older: f.newest, chain: f.heads[hash],
	}
	f.heads[hash] = e
	if f.newest == nil {
		f.oldest = e
	} else {
		f.newest.newer = e
	}
	f.newest = e
	f.open++
	f.held += len(key)
	// A record stamped in the past, as a client's is, may end before every
	// one open. NOW keeps its monotonic reading, which is what a timer runs
	// by; the window of a record is counted in wall time.
	now := f.now()
	if d := left(at, now.Round(0)); f.timer == 0 || d < f.due.Sub(now) {
		f.armLocked(now, d)
	}
	return Ticket{slot: e, generation: e.generation}
}

// dropLocked takes E out of the table, and lets go of the table's own memory
// and its timer with the last of them. What E says is left in it.
func (f *Folder) dropLocked(e *slot) {
	if e.older == nil {
		f.oldest = e.newer
	} else {
		e.older.newer = e.newer
	}
	if e.newer == nil {
		f.newest = e.older
	} else {
		e.newer.older = e.older
	}
	switch head := f.heads[e.hash]; {
	case head == e && e.chain == nil:
		delete(f.heads, e.hash)
	case head == e:
		f.heads[e.hash] = e.chain
	default:
		for head.chain != e {
			head = head.chain
		}
		head.chain = e.chain
	}
	e.generation, e.older, e.newer, e.chain = 0, nil, nil, nil
	f.open--
	f.held -= len(e.key)
	if f.open == 0 {
		f.heads = nil
		f.stop()
		f.timer, f.stop = 0, nil
	}
}

// scratch is the buffers one Admit encodes its record in.
type scratch struct {
	key   []byte
	names []string
}

var scratches = sync.Pool{New: func() any { return new(scratch) }}

// encode writes what the record says into s.key: every part with its length
// or its type, so two records share a key only when they say the same. A
// measuring field is there by its name alone.
func (s *scratch) encode(id *Identity, fields map[string]any, measuring []string) {
	if cap(s.key) > TableBytes {
		s.key = nil
	}
	key := s.key[:0]
	for _, part := range [...]string{
		id.Runtime, id.Level, id.Verbosity, id.Operation, id.Site, id.Template, id.Message,
		id.WorkspaceDir, id.WorkspaceID, id.ZettelSessionID, id.ClaudeSessionID, id.RequestID,
	} {
		key = appendString(key, part)
	}
	key = appendInt(key, int64(id.PID))
	s.names = s.names[:0]
	for name := range fields {
		s.names = append(s.names, name)
	}
	slices.Sort(s.names)
	for _, name := range s.names {
		key = appendString(key, name)
		if slices.Contains(measuring, name) {
			requireNumber(name, fields[name])
			key = append(key, 'm')
			continue
		}
		key = appendValue(key, fields[name])
	}
	clear(s.names)
	s.key = key
}
