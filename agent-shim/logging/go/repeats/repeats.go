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
// WARNINGS AND ERRORS ARE NEVER FOLDED: Admit answers "write it" for each.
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
	// TableBytes bounds what the table's records say, together: a record's
	// context is whatever its call had in hand. The same logs' records held
	// 0.2 to 0.6 KB each at the median and 1.4 KB at the 99th percentile, so
	// a full table of ordinary records stays well inside it.
	TableBytes = 1 << 20
	// keptKeyBytes is the largest key buffer a freed slot keeps for its next
	// record.
	keptKeyBytes = 4 << 10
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
	return time.AfterFunc(d, f).Stop
}

// Options are a Folder's collaborators. Both are required.
type Options struct {
	// Write writes one count. It takes the lock its sink is written and let
	// go of under, calls take exactly once, and writes what take answers. A
	// take that answers false has nothing to write: a Flush got there first.
	// It is called with none of the Folder's locks held, and what it cannot
	// write is its own to report.
	Write func(take func() (Count, bool))
	// AfterFunc schedules a window's end.
	AfterFunc AfterFunc
}

// Ticket names the record an Admit let through, for Refused.
type Ticket struct {
	slot       int
	generation uint64
}

// Folder is one sink's table of records whose window is open. It is safe for
// concurrent use.
type Folder struct {
	write     func(take func() (Count, bool))
	afterFunc AfterFunc
	seed      maphash.Seed

	// mu is a leaf: nothing is called with it held but Flush's own writer.
	mu    sync.Mutex
	slots []slot
	// heads maps a key's hash to its first slot; slot.chain holds the others
	// of the same hash.
	heads map[uint64]int
	free  []int
	// oldest and newest end the list of open slots, in the order their
	// records were written.
	oldest, newest int
	open, held     int
	generation     uint64
}

const none = -1

// slot is one record written in full, and the repeats of it since.
type slot struct {
	// generation is this record's own, and 0 in a free slot, so a ticket or a
	// timer of an earlier record never touches a later one.
	generation uint64
	identity   Identity
	key        []byte
	hash       uint64
	at         time.Time

	older, newer, chain int

	repeats     int
	first, last time.Time
	said        said
	ranges      []span
	stop        func() bool
}

// New answers an empty Folder.
func New(o Options) *Folder {
	if o.Write == nil || o.AfterFunc == nil {
		panic("repeats: New needs a writer and an AfterFunc")
	}
	return &Folder{write: o.Write, afterFunc: o.AfterFunc, seed: maphash.MakeSeed(), heads: map[uint64]int{}, oldest: none, newest: none}
}

// Admit answers whether the record of ID and FIELDS, stamped AT, is to be
// written in full; one that is not was counted. MEASURING names the fields
// its call declared as measuring only. A writer whose sink then refuses the
// record tells Refused, so no repeat is ever counted against a record that
// was never written.
//
// The writer renders the record's message first, so that a template its fields
// do not fill panics on the call that wrote it, never when a count is made.
//
// A measuring field holds a number; any other value is a defect of the call,
// and panics.
func (f *Folder) Admit(id Identity, at time.Time, fields map[string]any, measuring []string) (Ticket, bool) {
	if logging.IsWarningsLevel(id.Level) || holdsCountField(fields) {
		return Ticket{}, true
	}
	// Wall time alone: the monotonic clock stands still while the host
	// sleeps, and a record from before a sleep is not one of a moment ago.
	at = at.Round(0)
	s := scratches.Get().(*scratch)
	defer scratches.Put(s)
	s.encode(&id, fields, measuring)
	hash := maphash.Bytes(f.seed, s.key)

	f.mu.Lock()
	defer f.mu.Unlock()
	for {
		i := f.findLocked(hash, s.key)
		if i != none {
			// Two goroutines may stamp their records in one order and get
			// here in the other, so a repeat may be stamped a little early.
			if since := at.Sub(f.slots[i].at); since > -Window && since < Window {
				f.countLocked(i, at, since, fields, measuring)
				return Ticket{}, false
			}
		} else if f.open >= TableSize || f.open > 0 && f.held+len(s.key) > TableBytes {
			i = f.oldest
		} else {
			break
		}
		f.endLocked(i)
	}
	return f.insertLocked(id, at, hash, s.key), true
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
	if t.generation != 0 && f.slots[t.slot].generation == t.generation {
		f.endLocked(t.slot)
	}
}

// Flush hands every open count to WRITE, oldest first, and empties the table,
// so the next record like any of them is written in full. It is for a sink
// about to be rolled or closed, whose lock the caller holds; WRITE must not
// come back to the Folder. It stops at the first count WRITE refuses, which
// stays open with every one after it.
func (f *Folder) Flush(write func(Count) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.oldest != none {
		i := f.oldest
		if f.slots[i].repeats > 0 {
			if err := write(f.slots[i].count()); err != nil {
				return fmt.Errorf("repeats: the count of %d more %s records was refused, with %d records still open: %w",
					f.slots[i].repeats, f.slots[i].identity.Operation, f.open, err)
			}
		}
		f.dropLocked(i)
	}
	return nil
}

// endLocked ends slot I's window: its repeats, if any, are written and the
// slot freed. mu is released while the count is written.
func (f *Folder) endLocked(i int) {
	if f.slots[i].repeats == 0 {
		f.dropLocked(i)
		return
	}
	generation := f.slots[i].generation
	func() {
		f.mu.Unlock()
		defer f.mu.Lock()
		f.end(i, generation)
	}()
	if f.slots[i].generation == generation {
		panic("repeats: the writer was handed a count and did not take it")
	}
}

// end hands the count of the record GENERATION in slot I to the writer. It is
// what a window's timer runs.
func (f *Folder) end(i int, generation uint64) {
	f.write(func() (Count, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.slots[i].generation != generation {
			return Count{}, false
		}
		c := f.slots[i].count()
		f.dropLocked(i)
		return c, true
	})
}

// countLocked counts one repeat of slot I, stamped AT, SINCE after the record
// it repeats. The first one keeps what the record said and sets the window's
// end.
func (f *Folder) countLocked(i int, at time.Time, since time.Duration, fields map[string]any, measuring []string) {
	e := &f.slots[i]
	if e.repeats == 0 {
		e.first, e.last = at, at
		e.said = keep(fields, measuring)
		generation := e.generation
		e.stop = f.afterFunc(min(Window-since, Window), func() { f.end(i, generation) })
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

func (f *Folder) findLocked(hash uint64, key []byte) int {
	i, ok := f.heads[hash]
	if !ok {
		return none
	}
	for ; i != none; i = f.slots[i].chain {
		if bytes.Equal(f.slots[i].key, key) {
			return i
		}
	}
	return none
}

func (f *Folder) insertLocked(id Identity, at time.Time, hash uint64, key []byte) Ticket {
	var i int
	if n := len(f.free); n > 0 {
		i, f.free = f.free[n-1], f.free[:n-1]
	} else {
		i = len(f.slots)
		f.slots = append(f.slots, slot{})
	}
	head, ok := f.heads[hash]
	if !ok {
		head = none
	}
	f.heads[hash] = i
	f.generation++
	f.slots[i] = slot{
		generation: f.generation, identity: id, key: append(f.slots[i].key[:0], key...), hash: hash, at: at,
		older: f.newest, newer: none, chain: head,
	}
	if f.newest == none {
		f.oldest = i
	} else {
		f.slots[f.newest].newer = i
	}
	f.newest = i
	f.open++
	f.held += len(key)
	return Ticket{slot: i, generation: f.generation}
}

func (f *Folder) dropLocked(i int) {
	e := &f.slots[i]
	if e.stop != nil {
		e.stop()
	}
	if e.older == none {
		f.oldest = e.newer
	} else {
		f.slots[e.older].newer = e.newer
	}
	if e.newer == none {
		f.newest = e.older
	} else {
		f.slots[e.newer].older = e.older
	}
	switch head := f.heads[e.hash]; {
	case head == i && e.chain == none:
		delete(f.heads, e.hash)
	case head == i:
		f.heads[e.hash] = e.chain
	default:
		for f.slots[head].chain != i {
			head = f.slots[head].chain
		}
		f.slots[head].chain = e.chain
	}
	f.open--
	f.held -= len(e.key)
	kept := e.key[:0]
	if cap(kept) > keptKeyBytes {
		kept = nil
	}
	*e = slot{key: kept}
	f.free = append(f.free, i)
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
