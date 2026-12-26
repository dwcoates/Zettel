package seats

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"zettel/logging/clock"
)

// ADMITTED SEATS: a pool whose seats are granted only while a check of the
// host, beyond the count of seats, admits one more (the RAM disk seats, whose
// check is the host's available memory). Admit is Take with four additions:
//
//   - THE CHECK AND THE TAKE ARE ONE STEP. A taker reads who holds seats,
//     runs the admission check and takes its seat all while holding the
//     pool's turnstile, so two takers can never both be admitted on the same
//     reading of the host.
//   - EVERY HOLDER IS NAMED. A taker writes who it is (Holder) into its seat's
//     lock file before it lets the turnstile go, and a taker reads the held
//     seats' records only under the turnstile, so a record read is always the
//     current holder's; a record of a holder that died sits only in a seat the
//     kernel already freed, which no reader reads.
//   - ONE TAKER OF A RANK ASKS AT A TIME. Seats may cost the host different
//     sizes (Holder.Size), so a taker of a small one could be admitted, again
//     and again, past a waiting taker of a large one until the large one never
//     ran. So a taker first stands in its rank's line (line.go), and leaves it
//     once it has let the next one ask (Seat.LetNext): nobody of its rank is
//     admitted past it, whatever it needs, and the line moves in the order its
//     takers came.
//   - RANK ORDER, as TakeN keeps it: a taker holds its rank's lane, shared,
//     while it waits, and a taker finding a better rank's lane held waits for
//     it to empty before it even checks admission.
//
// A REFUSED TAKER WAKES ON A SEAT LET GO, OR ON A RECHECK. Every holder also
// holds its seat's watch lock (<Prefix>-<i>.watch), exclusive, for as long as
// it holds the seat; for a refused or full-pool taker its process blocks, one goroutine
// per held seat (watches), on a shared lock of that watch, which the kernel
// grants the moment the holder lets the seat go or dies. It also wakes on
// Admission.Recheck, since what the check reads (the host's memory) changes
// with no seat let go, and a seat let go and retaken by a smaller holder before
// the taker's shared lock was granted leaves room with every watch still held.

// Holder is the record a seat's holder writes into the seat.
type Holder struct {
	// Pid is the holding run's process id.
	Pid int
	// Workspace is the name of the workspace whose run holds the seat, empty
	// for a run started outside Zettel.
	Workspace string
	// Rank is the holder's rank (zero is the best).
	Rank int
	// Size is what the holder's seat costs the host, in the pool's unit (a
	// RAM disk's MiB).
	Size int
	// Ends is when the holder expects to let its seat go, in milliseconds of
	// the Unix clock, or zero when it states none.
	Ends int64
	// Used is how much of Size the holder has already taken from the host,
	// as it last published (Seat.Publish): zero when it published none. It
	// is no part of the seat's record, which is written once; a survey reads
	// it from the seat's used file.
	Used int
}

// Why is why an admitting taker waits.
type Why int

const (
	// Granted: the admission check admits the taker; it does not wait.
	Granted Why = iota
	// Outranked: a taker of a better rank waits.
	Outranked
	// InLine: an earlier taker of the same rank has not been seated yet.
	InLine
	// Full: every seat is held, or the admission check answered that the held
	// ones leave no room for this one.
	Full
	// Refused: a seat is free, but the admission check refused it.
	Refused
)

// Wait is one wait of an admitting taker: why, and every held seat's holder.
type Wait struct {
	Why Why
	// Ahead is how many takers of the same rank stand in line before this one,
	// zero unless Why is InLine.
	Ahead int
	// Held is every held seat's holder, in seat order.
	Held []Holder
	// at is the held seats' indexes, Held's order: the seats a full or
	// refused taker watches.
	at []int
}

// Admission is what Admit takes a seat with.
type Admission struct {
	// Me is the taker's record, written into the seat it takes.
	Me Holder
	// Check decides, under the turnstile, whether the taker may take a free
	// seat while held hold theirs: Granted, Full when the held seats leave no
	// room for it, or Refused when the host itself does not. It is asked only
	// while a seat is free and no better rank waits. A taker that learns what
	// it takes the seat for only as it is granted completes ME, the record
	// written into the seat, whose pid and rank stay as they are.
	Check func(held []Holder, me *Holder) (Why, error)
	// Waiting is told each time the taker begins to wait, why, and who holds
	// the seats; an error it answers ends the wait, and Admit answers it.
	Waiting func(Wait) error
	// Recheck is how long a taker waiting for room or for the host waits on
	// Clock before it checks again with no seat let go.
	Recheck time.Duration
	Clock   clock.Source
	// Wake, when set, makes a taker waiting for room or for the host check
	// again each time it receives: what it asks for has changed.
	Wake <-chan struct{}
	// Cut closes once the taker's run is cut: its wait ends with ErrCut and
	// it takes no seat. A nil Cut never closes.
	Cut <-chan struct{}
}

// Seat is one admitted seat; Release gives it back.
type Seat struct {
	// Index is the seat's number in the pool.
	Index int
	// Held is every OTHER seat's holder when this one was taken.
	Held        []Holder
	lock, watch *os.File
	// line is the taker's place in its rank's line, held until LetNext.
	line *ticket
	pool Pool
	pid  int
}

// A HOLDER PUBLISHES WHAT IT HAS ALREADY TAKEN (2026-11-23). An admission
// check that reads the host (the available memory) already sees what each
// holder has taken of its Size, so a check that also counts every held seat's
// whole Size counts that part twice: a RAM disk's written blocks are gone from
// the available memory and were reserved again in full. A holder states its
// Used in the seat's used file (<Prefix>-<i>.used), which names its pid, so a
// survey reads it as the holder's own and never a last holder's; the file is
// swapped in whole by a rename, so a survey never reads half of one.

// usedPath is seat i's used file.
func (p Pool) usedPath(i int) string {
	return filepath.Join(p.Dir, fmt.Sprintf("%s-%d.used", p.Prefix, i))
}

// Publish states that the holder has taken USED of its Size from the host.
func (s *Seat) Publish(used int) error {
	path := s.pool.usedPath(s.Index)
	tmp := fmt.Sprintf("%s.%d.tmp", path, s.pid)
	if err := os.WriteFile(tmp, fmt.Appendf(nil, "pid=%d\nused=%d\n", s.pid, used), 0o644); err != nil {
		return fmt.Errorf("write what the %s seat %d's holder has taken: %w", s.pool.What, s.Index, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.Join(fmt.Errorf("publish what the %s seat %d's holder has taken: %w", s.pool.What, s.Index, err), os.Remove(tmp))
	}
	return nil
}

// readUsed answers what seat i's holder, PID, published it has taken: zero
// when it published nothing, or when the file is a last holder's.
func (p Pool) readUsed(i, pid int) (int, error) {
	raw, err := os.ReadFile(p.usedPath(i))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read what the holder of the %s seat %d has taken: %w", p.What, i, err)
	}
	var owner, used int
	if _, err := fmt.Sscanf(string(raw), "pid=%d\nused=%d\n", &owner, &used); err != nil {
		return 0, fmt.Errorf("the %s seat %d's used file %q does not read: %w", p.What, i, raw, err)
	}
	if owner != pid {
		return 0, nil
	}
	return used, nil
}

// LetNext lets the next taker of the seat's rank ask for its own. The holder
// calls it once it has done what must not overlap another holder's start; a
// Release calls it for a holder that never got that far.
func (s *Seat) LetNext() error {
	if s.line == nil {
		return nil
	}
	line := s.line
	s.line = nil
	return line.leave()
}

// Release lets the seat go: its used file first, then its lock, so a taker
// woken by the watch finds the seat free, then its watch.
func (s *Seat) Release() error {
	var errs []error
	if err := os.Remove(s.pool.usedPath(s.Index)); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, fmt.Errorf("remove the %s seat %d's used file: %w", s.pool.What, s.Index, err))
	}
	if err := s.lock.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close the seat %s: %w", s.lock.Name(), err))
	}
	if err := s.watch.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close the seat's watch %s: %w", s.watch.Name(), err))
	}
	return errors.Join(append(errs, s.LetNext())...)
}

// watchPath is seat i's watch lock.
func (p Pool) watchPath(i int) string {
	return filepath.Join(p.Dir, fmt.Sprintf("%s-%d.watch", p.Prefix, i))
}

// heldNow surveys the pool for a wait of WHY.
func (p Pool) heldNow(why Why) (Wait, error) {
	turnstile, err := p.lock(p.turnstilePath(), syscall.LOCK_EX)
	if err != nil {
		return Wait{}, err
	}
	free, held, err := p.survey()
	if free != nil {
		err = errors.Join(err, free.f.Close())
	}
	if err := errors.Join(err, turnstile.Close()); err != nil {
		return Wait{}, err
	}
	others, at := holders(held)
	return Wait{Why: why, Held: others, at: at}, nil
}

// usable is why a cannot be admitted to the pool whatever holds it, nil when it
// can.
func (p Pool) usable(a Admission) error {
	if p.N < 1 {
		return fmt.Errorf("the %s seat pool %s has %d seats; it needs at least one", p.What, p.Dir, p.N)
	}
	if a.Check == nil || a.Waiting == nil || a.Recheck <= 0 || a.Clock == nil {
		return fmt.Errorf("take a %s seat: an admission needs its Check, Waiting and Recheck, and the Clock it rechecks on", p.What)
	}
	if a.Me.Rank < 0 {
		return fmt.Errorf("take a %s seat at rank %d: a rank is zero or more", p.What, a.Me.Rank)
	}
	return nil
}

// Admit takes one of the pool's seats once a.Check admits it, no better rank
// waits, and every earlier taker of its rank has let it ask, waiting,
// unbounded, until then. The caller lets the next one ask (Seat.LetNext).
func (p Pool) Admit(a Admission) (*Seat, error) {
	var place Place
	seat, err := place.Admit(p, a)
	if err != nil {
		return nil, errors.Join(err, place.Leave())
	}
	seat.line, place.line = place.line, nil
	if err := place.Leave(); err != nil {
		return nil, errors.Join(err, seat.Release())
	}
	return seat, nil
}

// Place is where a taker that asks for one seat after another stands among the
// takers of a pool. The zero Place stands nowhere. It is one goroutine's.
//
// NOBODY COMES BETWEEN TWO ASKS OF ONE PLACE. A taker that left its lane with
// each seat it took let the worse ranks in before its next ask, though it had
// more to ask for all along; one that left its line had others of its rank take
// what it had kept free for a taker too big for what was left. So a place keeps
// its lane until it leaves (Leave), and its turn until it gives that up
// (LetNext).
type Place struct {
	lane *os.File
	line *ticket
}

// Admit is Pool.Admit from this place, which joins its lane and its rank's line
// where it does not stand in them yet, and stays in both once it is the head of
// its line, whatever it answers.
// Every ask of a place is of one pool and one rank.
func (l *Place) Admit(p Pool, a Admission) (*Seat, error) {
	if err := p.usable(a); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("make the %s seats directory: %w", p.What, err)
	}
	var err error
	if l.lane == nil {
		if l.lane, err = p.lock(p.lanePath(a.Me.Rank), syscall.LOCK_SH); err != nil {
			return nil, err
		}
	}
	if l.line == nil {
		if l.line, err = p.joinLine(a.Me); err != nil {
			return nil, err
		}
		if err := p.awaitHead(l.line, a); err != nil {
			// A place that is not the head has no turn to keep.
			return nil, errors.Join(err, l.LetNext())
		}
	}
	return p.admitNext(a)
}

// LetNext lets the next taker of the rank ask before this place does again.
func (l *Place) LetNext() error {
	if l.line == nil {
		return nil
	}
	line := l.line
	l.line = nil
	return line.leave()
}

// Leave gives the place up, its turn and its lane.
func (l *Place) Leave() error {
	err := l.LetNext()
	if l.lane == nil {
		return err
	}
	lane := l.lane
	l.lane = nil
	// Closing the lane's file drops the taker's share of it.
	if closeErr := lane.Close(); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("leave the lane %s: %w", lane.Name(), closeErr))
	}
	return err
}

// admitNext takes a seat for the one taker of its rank that may ask.
func (p Pool) admitNext(a Admission) (*Seat, error) {
	for {
		// Asked before the seats are, each time: a wait the kernel granted as
		// the run was cut seats nobody either.
		select {
		case <-a.Cut:
			return nil, p.cutShort()
		default:
		}
		seat, wait, above, err := p.tryAdmit(a)
		if err != nil {
			return nil, err
		}
		if seat != nil {
			return seat, nil
		}
		if err := a.Waiting(wait); err != nil {
			return nil, err
		}
		// A CUT RUN STOPS WAITING (seats.ErrCut), whichever wait it is in.
		switch wait.Why {
		case Outranked:
			err = p.awaitLaneEmpty(a.Cut, above)
		case Full, Refused:
			// A FULL TAKER RECHECKS TOO. A seat let go may be retaken by a
			// smaller holder before this taker's hold of its watch is
			// granted: there is room then, and the watch still blocks.
			// Stopped once the wait ends.
			recheck := a.Clock.NewTimer(a.Recheck)
			err = p.untilLetGo(a, wait.at, recheck.C)
			recheck.Stop()
		}
		if err != nil {
			return nil, err
		}
	}
}

// tryAdmit is one turn under the turnstile: a seat taken, or the wait that
// follows (and, outranked, the better rank it waits for).
func (p Pool) tryAdmit(a Admission) (*Seat, Wait, int, error) {
	turnstile, err := p.lock(p.turnstilePath(), syscall.LOCK_EX)
	if err != nil {
		return nil, Wait{}, 0, err
	}
	free, held, err := p.survey()
	if err != nil {
		return nil, Wait{}, 0, errors.Join(err, turnstile.Close())
	}
	// let goes back, closing the free seat this turn holds (if any) and the
	// turnstile, joining their errors to err.
	let := func(err error) error {
		if free != nil {
			err = errors.Join(err, free.f.Close())
		}
		return errors.Join(err, turnstile.Close())
	}
	above, err := p.waiterAbove(a.Me.Rank)
	if err != nil {
		return nil, Wait{}, 0, let(err)
	}
	others, at := holders(held)
	if above >= 0 {
		return nil, Wait{Why: Outranked, Held: others, at: at}, above, let(nil)
	}
	if free == nil {
		return nil, Wait{Why: Full, Held: others, at: at}, 0, let(nil)
	}
	me := a.Me
	why, err := a.Check(others, &me)
	if err == nil && (why != Granted && why != Full && why != Refused || why == Full && len(others) == 0) {
		// Nothing would ever end such a wait.
		err = fmt.Errorf("the %s seats' admission check answered %d with %d seats held: a check answers Granted or Refused, or Full while a seat is held", p.What, why, len(others))
	}
	if err != nil || why != Granted {
		return nil, Wait{Why: why, Held: others, at: at}, 0, let(err)
	}
	// The watch is held before the turnstile goes, so every taker that sees
	// this seat held finds its watch held too. A waiter's shared hold of it is
	// only ever momentary, so this waits at most that.
	watch, err := p.lock(p.watchPath(free.i), syscall.LOCK_EX)
	if err != nil {
		return nil, Wait{}, 0, let(err)
	}
	if err := writeHolder(free.f, me); err != nil {
		return nil, Wait{}, 0, errors.Join(let(err), watch.Close())
	}
	if err := turnstile.Close(); err != nil {
		return nil, Wait{}, 0, errors.Join(fmt.Errorf("let the %s seats' turnstile go: %w", p.What, err), free.f.Close(), watch.Close())
	}
	return &Seat{Index: free.i, Held: others, lock: free.f, watch: watch, pool: p, pid: me.Pid}, Wait{}, 0, nil
}

// freeSeat is the first free seat a survey found, held by the surveyor.
type freeSeat struct {
	i int
	f *os.File
}

// survey reads every seat under the turnstile: the first free one, which it
// holds, and every seat's holder, a free seat's entry the zero Holder. A held
// seat whose record does not read is an error: every holder writes its record
// before it lets the turnstile go.
func (p Pool) survey() (*freeSeat, []Holder, error) {
	var free *freeSeat
	held := make([]Holder, p.N)
	fail := func(err error) (*freeSeat, []Holder, error) {
		if free != nil {
			err = errors.Join(err, free.f.Close())
		}
		return nil, nil, err
	}
	for i := range p.N {
		f, err := p.TryTake(i)
		if err != nil {
			return fail(err)
		}
		if f != nil {
			if free == nil {
				free = &freeSeat{i: i, f: f}
			} else if err := f.Close(); err != nil {
				return fail(fmt.Errorf("let the probed %s seat %s go: %w", p.What, p.Path(i), err))
			}
			continue
		}
		raw, err := os.ReadFile(p.Path(i))
		if err != nil {
			return fail(fmt.Errorf("read the holder of the %s seat %s: %w", p.What, p.Path(i), err))
		}
		h, err := parseHolder(string(raw))
		if err != nil {
			return fail(fmt.Errorf("the %s seat %s is held, and its holder's record %q does not read: %w", p.What, p.Path(i), raw, err))
		}
		if h.Used, err = p.readUsed(i, h.Pid); err != nil {
			return fail(err)
		}
		held[i] = h
	}
	return free, held, nil
}

// holders is a survey's held seats alone, in seat order: their records and
// their indexes.
func holders(held []Holder) ([]Holder, []int) {
	var out []Holder
	var at []int
	for i, h := range held {
		if h != (Holder{}) {
			out, at = append(out, h), append(at, i)
		}
	}
	return out, at
}

// writeHolder writes h into its seat's lock file, replacing the last
// holder's record.
func writeHolder(f *os.File, h Holder) error {
	body := fmt.Sprintf("pid=%d\nworkspace=%s\nrank=%d\nsize=%d\n", h.Pid, strconv.Quote(h.Workspace), h.Rank, h.Size)
	if h.Ends != 0 {
		body += fmt.Sprintf("ends=%d\n", h.Ends)
	}
	if err := f.Truncate(0); err != nil {
		return fmt.Errorf("empty the seat %s to name its holder: %w", f.Name(), err)
	}
	if _, err := f.WriteAt([]byte(body), 0); err != nil {
		return fmt.Errorf("name the holder in the seat %s: %w", f.Name(), err)
	}
	return nil
}

// parseHolder reads a seat's record; every field must be there and read, but
// for ends, which only a holder that states one writes.
func parseHolder(raw string) (Holder, error) {
	var h Holder
	seen := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(raw), "\n") {
		key, v, _ := strings.Cut(line, "=")
		var err error
		switch key {
		case "pid":
			h.Pid, err = strconv.Atoi(v)
		case "workspace":
			h.Workspace, err = strconv.Unquote(v)
		case "rank":
			h.Rank, err = strconv.Atoi(v)
		case "size":
			h.Size, err = strconv.Atoi(v)
		case "ends":
			h.Ends, err = strconv.ParseInt(v, 10, 64)
			if err == nil {
				continue
			}
		default:
			return Holder{}, fmt.Errorf("an unknown line %q", line)
		}
		if err != nil {
			return Holder{}, fmt.Errorf("%s=%q: %w", key, v, err)
		}
		seen[key] = true
	}
	if len(seen) != 4 || h.Pid <= 0 {
		return Holder{}, errors.New("it names no pid, workspace, rank and size")
	}
	return h, nil
}

// untilLetGo returns once a held seat is let go (or its holder dies), or
// recheck or a.Wake fires (a nil one never does), or with ErrCut once a.Cut
// closes, joined with the failure of a watch that had failed by then.
func (p Pool) untilLetGo(a Admission, held []int, recheck <-chan time.Time) error {
	told := processWatches.join(p, held)
	defer processWatches.leave(p, told)
	select {
	case err := <-told:
		return err
	case <-recheck:
		return nil
	case <-a.Wake:
		return nil
	case <-a.Cut:
	}
	select {
	case err := <-told:
		return errors.Join(p.cutShort(), err)
	default:
		return p.cutShort()
	}
}
