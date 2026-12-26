package ramdisk

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"zettel/testrun/internal/seats"
	"zettel/testrun/seatwait"
)

// A RUN'S RAM DISK TAKES A MEMORY SEAT. A RAM disk's memory is wired: nothing
// pages it out, and `nice 19`, which keeps test runs off the owner's CPU, does
// nothing for memory. So every run's RAM disk holds a seat from before it is
// attached until it is released, and a seat is granted under two rules:
//
//   - A CEILING: every run's RAM disk together wires at most CeilingMiB, a
//     share of the host's memory (CeilingNum/CeilingDen). It is kept by the
//     disks' sizes, never by their count: a run of a few named tests takes a
//     disk of SmallSizeMiB, a full one of DefaultSizeMiB.
//   - DYNAMIC ADMISSION below it: a seat is granted only while FloorMiB stays
//     available once every seated disk, this one included, has filled
//     (Admits).
//
// Seats go to waiting runs in RANK order, the merge queue's head first, as
// core seats do (cores.Rank). Each seat is a lock file under the registry
// naming its holder (seats.Pool.Admit), and the kernel drops a dead holder's
// seat with it.
//
// NO RUN IS SEATED PAST THE ONE AT THE HEAD OF ITS RANK'S LINE
// (seats.Pool.Admit). Small disks fit where a large one does not, so without
// the line a stream of them would keep a full run waiting for as long as it
// lasted. A run lets the next one ask once its own disk is recorded (Acquire),
// so the runs of one rank never queue for the registry lock, whose bound is
// sized for one holder ahead (LockBound).
//
// HOW A WAITING RUN WAKES. A run refused for memory or for the ceiling blocks
// on the kernel's locks of the held seats, waking the moment one is let go, and
// asks again every MemoryRecheck in between, since the rest of the host frees
// memory with no seat let go, and a smaller run may retake a seat before the
// waiting one sees it go. A run behind a better rank wakes only once that run
// has its seat, and a run in line only once the one ahead lets it ask.
//
// RULING HISTORY.
//   - 2026-10-14: the RAM disk takes a memory seat, half the host's memory.
//   - 2026-10-23: cut to an eighth: three runs' 8 GiB disks held 24 GiB of a
//     48 GiB host while it swapped 20 GiB, and one process wedged in execve
//     under that paging hung every ps on the host.
//   - 2026-11-09: an eighth was one 4 GiB seat on a 48 GiB host, and a merge
//     queue gate waited 2m10s for it behind ordinary workspace runs while the
//     host had about 60% of its memory free. The owner ruled "I'm fine with 20
//     gigs being used if we've got 30 free": a 20 GiB ceiling (five 4 GiB
//     disks) with admission keeping 10 GiB available after the disk, in rank
//     order.
//   - 2026-12-23: the disks had grown to 8 GiB on 2026-12-01, which made the
//     same ceiling two seats. Of the last 100 runs 98 waited, half of them over
//     641s, while a run of a few named tests used at most 1,163 MiB. The ceiling
//     and the floor stand as ruled; the disks are sized to their runs, and the
//     seats counted by size.

// CeilingNum/CeilingDen is the share of the host's memory every run's RAM
// disk together may wire: five twelfths, 20 GiB of the 48 GiB host the
// ruling was made on. A SHARE, not a fixed 20 GiB: on a smaller host a fixed
// 20 GiB clamped to its memory would leave the host nothing, and on a larger
// one a share grows with it; the absolute FloorMiB, which admission keeps,
// is what protects every host from the disks.
const (
	CeilingNum = 5
	CeilingDen = 12
)

// FloorMiB is the memory that must stay available once every seated disk has
// filled: 10 GiB, the owner's "30 free, 20 used" leaving 10.
const FloorMiB = 10 << 10

// MemoryRecheck is how often a run waiting for memory or for the ceiling asks
// again while no seat is let go.
const MemoryRecheck = 10 * time.Second

// CeilingMiB is the most every run's RAM disk together may wire on a host of
// totalBytes.
func CeilingMiB(totalBytes uint64) uint64 {
	return (totalBytes >> 20) * CeilingNum / CeilingDen
}

// MemorySeats is how many seats the pool has: more than any host's disks can
// fill, since a run is bounded by its disk's size beside the held ones' (fits)
// and never by the count. A CONSTANT, whatever the host or the disks' sizes, so
// two builds of the runner never read pools of different sizes: a runner that
// does not look at a seat does not count its disk.
const MemorySeats = 32

// fits reports whether a disk of sizeMiB fits under ceilingMiB beside the
// held ones, each at its whole size.
func fits(ceilingMiB uint64, held []seats.Holder, sizeMiB int) bool {
	return wiredMiB(held)+uint64(sizeMiB) <= ceilingMiB
}

// Admits reports whether a disk of sizeMiB may be seated while the seated
// disks may still wire unfilledMiB and availableMiB is available: whether
// FloorMiB stays available once every seated disk, this one included, has
// filled.
//
// A SEATED DISK IS COUNTED FOR WHAT IT CAN STILL TAKE, never its whole size
// (owner ruling, 2026-11-23). A disk's memory is wired as its blocks are first
// written, so the reading already lacks what each seated disk wrote; counted
// at its whole size as well, a disk's written blocks were reserved twice, and
// a gate waited behind two near-empty disks with 20 GiB available. What a
// disk can still take is its size less the peak use it published
// (unfilledMiB), and its peak use is never more than the blocks it wrote,
// since a block in use was written: so the reading less every seated disk's
// unfilled part is still a lower bound on what stays available once they
// fill, and the floor holds then too.
func Admits(availableMiB, unfilledMiB uint64, sizeMiB int) bool {
	return availableMiB >= unfilledMiB+uint64(sizeMiB)+FloorMiB
}

// seatPool is the registry's memory seats: their lock files live in the
// registry's seats directory, never beside the runs' records, which the
// registry reads as every *.lock in it. Their prefix is "ram": each names its
// holder and keeps a watch lock, which the single "seat" seat of the runners
// before 2026-11-09 did not, so the two never share a file.
func seatPool(registry string) seats.Pool {
	return seats.Pool{Dir: filepath.Join(registry, "seats"), Prefix: "ram", N: MemorySeats, What: "RAM disk"}
}

// unfilledMiB is what the held seats' disks may still wire together: each
// one's size less the peak use it published (seats.Seat.Publish).
func unfilledMiB(held []seats.Holder) uint64 {
	var sum uint64
	for _, h := range held {
		sum += uint64(max(h.Size-h.Used, 0))
	}
	return sum
}

// wiredMiB is what the held seats' disks may wire together.
func wiredMiB(held []seats.Holder) uint64 {
	var sum uint64
	for _, h := range held {
		sum += uint64(h.Size)
	}
	return sum
}

// seatHolders is the held seats as the seat lines name them.
func seatHolders(held []seats.Holder) []seatwait.Holder {
	out := make([]seatwait.Holder, len(held))
	for i, h := range held {
		out[i] = seatwait.Holder{Workspace: h.Workspace, Pid: h.Pid}
	}
	return out
}

// reasons is each seats wait as the seat lines name it. A run in line waits for
// what the earlier run waits for, room under the ceiling almost always, and the
// line says ceiling for it: a daemon that predates a reason refuses the line
// that names it, and the running one reads the gate of the build that would
// replace it.
var reasons = map[seats.Why]seatwait.Reason{
	seats.Outranked: seatwait.Outranked,
	seats.InLine:    seatwait.Ceiling,
	seats.Full:      seatwait.Ceiling,
	seats.Refused:   seatwait.Memory,
}

// SeatWait is one state of a run's wait for a memory seat, as it is told to the
// run's caller (Manager.Waiting).
type SeatWait struct {
	// Why is what the run waits for, and Ahead how many runs of its rank came
	// before it (zero unless Why is seats.InLine).
	Why   seats.Why
	Ahead int
	// NeededMiB is the size of the disk the run waits to attach.
	NeededMiB uint64
	// Reading is who holds seats, and the figures the wait was decided on.
	seatwait.Reading
}

// sameAs reports whether w says what earlier said: only the memory figures,
// which never stand still, may differ.
func (w SeatWait) sameAs(earlier SeatWait) bool {
	return w.Why == earlier.Why && w.Ahead == earlier.Ahead && slices.Equal(w.Holders, earlier.Holders)
}

// seat takes this run's memory seat for a disk of sizeMiB, stating every
// wait and the grant on the run's log (seatwait's lines, which the merge
// gate draws in the bubble's tests tab).
func (m Manager) seat(sizeMiB int) (*seats.Seat, error) {
	mem, err := m.Memory()
	if err != nil {
		return nil, fmt.Errorf("read the host's memory to size the RAM disk seats: %w", err)
	}
	ceiling := CeilingMiB(mem.TotalBytes)
	if !fits(ceiling, nil, sizeMiB) {
		return nil, fmt.Errorf("the host's %d MiB allow RAM disks %d MiB together, less than one %d MiB disk", mem.TotalBytes>>20, ceiling, sizeMiB)
	}
	if !Admits(mem.TotalBytes>>20, 0, sizeMiB) {
		return nil, fmt.Errorf("the host's %d MiB can never seat a %d MiB RAM disk and keep %d MiB available", mem.TotalBytes>>20, sizeMiB, FloorMiB)
	}
	reading := func(available uint64, held []seats.Holder) seatwait.Reading {
		return seatwait.Reading{Holders: seatHolders(held), AvailableMiB: available, WiredMiB: wiredMiB(held),
			CeilingMiB: ceiling, FloorMiB: FloorMiB, Rank: m.Rank}
	}
	latest := mem
	var start time.Time
	var last *seatwait.Wait
	var told *SeatWait
	seat, err := seatPool(m.Registry).Admit(seats.Admission{
		Me: seats.Holder{Pid: m.Pid, Workspace: m.Workspace, Rank: m.Rank, Size: sizeMiB},
		Check: func(held []seats.Holder, _ *seats.Holder) (seats.Why, error) {
			if !fits(ceiling, held, sizeMiB) {
				return seats.Full, nil
			}
			if latest, err = m.Memory(); err != nil {
				return seats.Refused, fmt.Errorf("read the host's memory to admit a RAM disk seat: %w", err)
			}
			if !Admits(latest.AvailableBytes>>20, unfilledMiB(held), sizeMiB) {
				return seats.Refused, nil
			}
			return seats.Granted, nil
		},
		Waiting: func(w seats.Wait) error {
			if w.Why != seats.Refused {
				// The check read no memory this turn, so the line's reading is
				// read now.
				if latest, err = m.Memory(); err != nil {
					return fmt.Errorf("read the host's memory to state the RAM disk seat wait: %w", err)
				}
			}
			wait := seatwait.Wait{Reason: reasons[w.Why], Reading: reading(latest.AvailableBytes>>20, w.Held)}
			if last == nil {
				start = m.Now()
			}
			// A wait is stated when it begins and whenever its reason or its
			// holders change; a recheck that changes neither says nothing.
			if last == nil || last.Reason != wait.Reason || !slices.Equal(last.Holders, wait.Holders) {
				m.Log.Infof("%s", wait.Line())
			}
			last = &wait
			now := SeatWait{Why: w.Why, Ahead: w.Ahead, NeededMiB: uint64(sizeMiB), Reading: wait.Reading}
			if m.Waiting != nil && (told == nil || !now.sameAs(*told)) {
				m.Waiting(now)
				told = &now
			}
			return nil
		},
		Recheck: m.Recheck,
		Cut:     m.Cut,
	})
	if errors.Is(err, seats.ErrCut) {
		when := "before it waited"
		if last != nil {
			when = "after waiting " + m.Now().Sub(start).Round(time.Millisecond).String()
		}
		m.Log.Infof("RAM disk seat: the run was cut %s; it takes no seat and attaches no disk", when)
		// A cut is no failure, but what failed beside it is one, and nobody
		// reads the error of a cut for it.
		if beside := seats.BesideCut(err); beside != nil {
			m.Log.Errorf("RAM disk seat: the cut run's wait also failed: %v", beside)
		}
		return nil, err
	}
	if err != nil {
		if last != nil {
			m.Log.Infof("%s", seatwait.FailedLine(err))
		}
		return nil, err
	}
	waited := ""
	if last != nil {
		waited = m.Now().Sub(start).Round(time.Millisecond).String()
	}
	held := append(slices.Clone(seat.Held), seats.Holder{Pid: m.Pid, Workspace: m.Workspace, Rank: m.Rank, Size: sizeMiB})
	m.Log.Infof("%s", seatwait.TookLine(seat.Index, MemorySeats, waited, reading(latest.AvailableBytes>>20, held)))
	return seat, nil
}
