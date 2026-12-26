package cores

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/proctable"
)

// tagged is proc in the tree of the unit tagged tag.
func tagged(tag string, pid, ppid int, own, children float64) proctable.Usage {
	p := proc(pid, ppid, own, children)
	p.Tag = tag
	return p
}

// scripted is a TestsCPU whose reads find scans in turn.
func scripted(scans [][]proctable.Usage) *TestsCPU {
	i := 0
	return &TestsCPU{Scan: func() ([]proctable.Usage, error) {
		i++
		return scans[i-1], nil
	}}
}

// averaged is what the governor journals at each read of cores per second: the
// mean of the last AverageTicks.
func averaged(perRead []float64) []float64 {
	out := make([]float64, len(perRead))
	for i := range perRead {
		out[i] = mean(perRead[max(0, i+1-AverageTicks) : i+1])
	}
	return out
}

// THE GOVERNOR'S JOURNAL HOLDS WHAT NO READ SAW, each second of CPU once, and
// decides exactly as it does without it.
func TestGovernorJournalsTheCPUNoReadSaw(t *testing.T) {
	const a, b = "7/a", "8/b"
	many := make([]EndedUnit, 30)
	for i := range many {
		many[i] = EndedUnit{Tag: UnitTag(7, string(rune('A'+i))), CPU: 0.1}
	}
	type scan = []proctable.Usage
	cases := []struct {
		name string
		// scans are the processes each read finds, a second apart; the first is
		// the governor's baseline.
		scans []scan
		// ends are the units that ended before each read.
		ends [][]EndedUnit
		// seen and unseen are the cores wanted of each read after the first.
		seen, unseen []float64
	}{
		{name: "a unit that lived between two reads",
			scans: []scan{{}, {}, {}}, ends: [][]EndedUnit{{}, {{a, 0.4}}, {}},
			seen: []float64{0, 0}, unseen: []float64{0.4, 0}},
		{name: "a unit some reads saw, ending between two, adds the rest alone",
			scans: []scan{{}, {tagged(a, 10, 1, 1, 0)}, {tagged(a, 10, 1, 2, 0)}, {}}, ends: [][]EndedUnit{{}, {}, {}, {{a, 2.7}}},
			seen: []float64{1, 1, 0}, unseen: []float64{0, 0, 0.7}},
		{name: "a unit seen throughout adds nothing",
			scans: []scan{{}, {tagged(a, 10, 1, 1, 0)}, {}}, ends: [][]EndedUnit{{}, {}, {{a, 1}}},
			seen: []float64{1, 0}, unseen: []float64{0, 0}},
		{name: "many short units in one second",
			scans: []scan{{}, {}, {}}, ends: [][]EndedUnit{{}, many, {}},
			seen: []float64{0, 0}, unseen: []float64{3, 0}},
		{name: "what a unit's children used is counted once, seen or not",
			scans: []scan{{}, {tagged(a, 10, 1, 1, 0), tagged(a, 11, 10, 2, 0)}, {tagged(a, 10, 1, 1, 2.5)}, {}}, ends: [][]EndedUnit{{}, {}, {}, {{a, 4}}},
			seen: []float64{3, 0.5, 0}, unseen: []float64{0, 0, 0.5}},
		{name: "every run's units, not the governor's own alone",
			scans: []scan{{}, {tagged(b, 20, 1, 1, 0)}, {}}, ends: [][]EndedUnit{{}, {{a, 0.25}}, {{b, 1.5}}},
			seen: []float64{1, 0}, unseen: []float64{0.25, 0.5}},
		{name: "what a unit used before this governor read anything is none of it",
			scans: []scan{{tagged(a, 10, 1, 4, 1)}, {}}, ends: [][]EndedUnit{{}, {{a, 5.5}}},
			seen: []float64{0}, unseen: []float64{0.5}},
		{name: "a unit that ended before this governor's first read",
			scans: []scan{{}, {}}, ends: [][]EndedUnit{{{a, 3}}, {}},
			seen: []float64{0}, unseen: []float64{0}},
		{name: "a unit the kernel lost some of takes nothing off",
			scans: []scan{{}, {tagged(a, 10, 1, 2, 0)}, {}}, ends: [][]EndedUnit{{}, {}, {{a, 0.5}, {b, 0.25}}},
			seen: []float64{2, 0}, unseen: []float64{0, 0.25}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// journaled runs a governor over the case's reads, with a unit
			// running and one waiting, and answers the entry of each read after
			// the first.
			journaled := func(ends [][]EndedUnit) []JournalEntry {
				// Arrange
				r := newGovRig(t, t.TempDir())
				r.cpu = scripted(tc.scans)
				r.host.set(4, 0)
				stays := r.running(t, UnitRecord{Unit: "stays", Width: 1, Cores: 1}, r.clock.Now().Add(-time.Minute))
				defer stays.Release()
				r.ask(t, UnitRecord{Unit: "next", Width: 1, Cores: 3})
				state := func(us []EndedUnit) {
					for _, u := range us {
						if err := r.ledger.end(u); err != nil {
							t.Fatal(err)
						}
					}
				}

				// Act
				state(ends[0])
				r.start()
				defer r.halt()
				<-r.steps
				for i := range tc.scans[1:] {
					state(ends[i+1])
					r.ticks <- time.Time{}
					<-r.steps
				}
				return decidedOf(journalOf(t, r))[1:]
			}
			got, without := journaled(tc.ends), journaled(make([][]EndedUnit, len(tc.scans)))

			// Assert
			seen, unseen := averaged(tc.seen), averaged(tc.unseen)
			if len(got) != len(seen) {
				t.Fatalf("%d reads journaled; want %d", len(got), len(seen))
			}
			for i, e := range got {
				if math.Abs(e.TestsCores-seen[i]) > 1e-9 || math.Abs(e.UnseenCores-unseen[i]) > 1e-9 || math.Abs(e.UsedCores()-seen[i]-unseen[i]) > 1e-9 {
					t.Fatalf("read %d = %v seen and %v unseen, %v used; want %v and %v", i+1, e.TestsCores, e.UnseenCores, e.UsedCores(), seen[i], unseen[i])
				}
				e.UnseenCores = 0
				if !reflect.DeepEqual(e, without[i]) {
					t.Fatalf("read %d decided\n%+v\nwith units stated ended, and without\n%+v", i+1, e, without[i])
				}
			}
		})
	}
}

func TestGovernorAdmitsAUnitWhatNoReadSawWouldHoldBack(t *testing.T) {
	// Arrange: the target is 5.6 cores, the reads see 1, the next needs 4, and
	// units no read saw used 3 more.
	r := newGovRig(t, t.TempDir())
	r.cpu = scripted([][]proctable.Usage{{}, {tagged("7/stays", 10, 1, 1, 0)}})
	stays := r.running(t, UnitRecord{Unit: "stays", Width: 1, Cores: 1}, r.clock.Now().Add(-time.Minute))
	defer stays.Release()
	r.ask(t, UnitRecord{Unit: "next", Width: 1, Cores: 4})
	r.host.set(4, 0)
	r.start()
	defer r.halt()
	<-r.steps
	if err := r.ledger.end(EndedUnit{Tag: "7/short", CPU: 3}); err != nil {
		t.Fatal(err)
	}

	// Act
	r.ticks <- time.Time{}
	d := <-r.steps

	// Assert
	if want := (Load{HostCores: 4, TestsCores: 1, Running: true}); d.UnseenCores != 3 || d.Load != want || !d.Admit {
		t.Fatalf("decision = %+v; want 3 cores unseen, a load of %+v and the unit admitted", d, want)
	}
}

func TestGovernorThatCannotReadWhatEndedSaysSoOnceAndStillAdmits(t *testing.T) {
	// Arrange: a run's ends hold a line nobody wrote.
	r := newGovRig(t, t.TempDir())
	r.ask(t, UnitRecord{Unit: "u1", Width: 1, Cores: 1})
	r.start()
	defer r.halt()
	<-r.steps
	path := filepath.Join(r.pool.Dir, ledgerRunPrefix+"1.1"+endsSuffix)
	if err := os.WriteFile(path, []byte("not json\n{\"tag\":\"7/a\",\"cpu\":2}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &governing{lastErrs: map[string]string{}, ends: endsReader{dir: r.pool.Dir, listed: true}}
	log := &govLog{}

	// Act
	unseen := (&Governor{Log: log, Unseen: (&TestsCPU{}).Unseen}).unseen(s)
	d := r.tick(1, 0)

	// Assert
	_, errs := log.lines()
	if len(errs) != 1 || !strings.Contains(errs[0], "CPU governor: cannot read all of what the units that ended used, so its journal misses what no read saw of them; no unit waits for it: ") || !strings.Contains(errs[0], `hold an unreadable line "not json`) {
		t.Fatalf("errors = %q; want the unreadable line said once", errs)
	}
	if unseen != 2 || !d.Admit {
		t.Fatalf("unseen %v, decision %+v; want the readable unit's 2 seconds, and u1 admitted", unseen, d)
	}
}

// listedEnds is a reader of dir's ends that has had its first look.
func listedEnds(t *testing.T, dir string) *endsReader {
	t.Helper()
	r := &endsReader{dir: dir}
	if got, err := r.next(); err != nil || len(got) != 0 {
		t.Fatalf("the first look = %+v, %v; want none", got, err)
	}
	return r
}

// writeEnds appends text to the ends of the run token under dir, answering
// their path.
func writeEnds(t *testing.T, dir, token, text string) string {
	t.Helper()
	path := filepath.Join(dir, ledgerRunPrefix+token+endsSuffix)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// What the governor counted of a unit is forgotten as its end is answered, so an
// end answered twice would count the whole unit again.
func TestEndsReaderAnswersNoUnitTwiceAcrossAFailure(t *testing.T) {
	const old, late = `{"tag":"7/old","cpu":100}` + "\n", `{"tag":"7/late","cpu":1}` + "\n"
	unlisted := func(t *testing.T, dir, _ string) func() {
		if err := os.Rename(dir, dir+".away"); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := os.Rename(dir+".away", dir); err != nil {
				t.Fatal(err)
			}
		}
	}
	unread := func(t *testing.T, _, path string) func() {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	cases := []struct {
		name string
		// before is whether the reader read the old end before the failure.
		before bool
		// breaks makes the next look fail, and answers what mends it.
		breaks  func(t *testing.T, dir, path string) func()
		wantErr string
	}{
		{name: "the directory not listed once", before: true, breaks: unlisted, wantErr: "list the runs' ended units: "},
		{name: "the directory not listed at the first look", breaks: unlisted, wantErr: "list the runs' ended units: "},
		{name: "a run's ends not read once", before: true, breaks: unread, wantErr: "read a run's ended units "},
		{name: "a run's ends not read at the first look", breaks: unread, wantErr: "read a run's ended units "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := filepath.Join(t.TempDir(), "pool")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := writeEnds(t, dir, "7.1", old)
			r := &endsReader{dir: dir}
			if tc.before {
				r = listedEnds(t, dir)
			}
			mend := tc.breaks(t, dir, path)

			// Act
			failed, err := r.next()
			mend()
			mended, mendedErr := r.next()
			writeEnds(t, dir, "7.1", late)
			after, afterErr := r.next()

			// Assert
			if len(failed) != 0 || err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("the failed look = %+v, %v; want %q", failed, err, tc.wantErr)
			}
			if len(mended) != 0 || mendedErr != nil {
				t.Fatalf("the look after it = %+v, %v; want the old unit answered to nobody", mended, mendedErr)
			}
			if want := []EndedUnit{{"7/late", 1}}; !slices.Equal(after, want) || afterErr != nil {
				t.Fatalf("the look after a new end = %+v, %v; want %+v", after, afterErr, want)
			}
		})
	}
}

// The ends of a run that started after the first look hold only new units, so a
// look that could not read them loses none.
func TestEndsReaderAnswersAllOfANewRunsEndsAfterItCouldNotReadThem(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	r := listedEnds(t, dir)
	path := writeEnds(t, dir, "7.1", `{"tag":"7/new","cpu":2}`+"\n")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}

	// Act
	failed, err := r.next()
	if chmodErr := os.Chmod(path, 0o644); chmodErr != nil {
		t.Fatal(chmodErr)
	}
	mended, mendedErr := r.next()

	// Assert
	if len(failed) != 0 || err == nil {
		t.Fatalf("the failed look = %+v, %v; want an error", failed, err)
	}
	if want := []EndedUnit{{"7/new", 2}}; !slices.Equal(mended, want) || mendedErr != nil {
		t.Fatalf("the look after it = %+v, %v; want %+v", mended, mendedErr, want)
	}
}

func TestEndsReader(t *testing.T) {
	const one, two = `{"tag":"7/a","cpu":1}` + "\n", `{"tag":"8/b","cpu":2}` + "\n"
	cases := []struct {
		name string
		// writes is what each run's ends gain before each call of next.
		writes []map[string]string
		want   [][]EndedUnit
		// wantErr is the last call's error, empty for none.
		wantErr string
	}{
		{name: "no run stated any", writes: []map[string]string{{}}, want: [][]EndedUnit{nil}},
		{name: "each unit of every run once", writes: []map[string]string{{"7.1": one}, {"8.1": two}, {}}, want: [][]EndedUnit{{{"7/a", 1}}, {{"8/b", 2}}, nil}},
		{name: "a line under way is left for the next call", writes: []map[string]string{{"7.1": one + two[:9]}, {"7.1": two[9:]}}, want: [][]EndedUnit{{{"7/a", 1}}, {{"8/b", 2}}}},
		{name: "a line that does not read is told beside the units that do", writes: []map[string]string{{"7.1": "{}x\n" + one}}, want: [][]EndedUnit{{{"7/a", 1}}}, wantErr: `hold an unreadable line "{}x\n"`},
		{name: "a line that does not read is told once", writes: []map[string]string{{"7.1": "{}x\n"}, {}}, want: [][]EndedUnit{nil, nil}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			r := listedEnds(t, dir)
			var err error
			for i, w := range tc.writes {
				for token, text := range w {
					writeEnds(t, dir, token, text)
				}

				// Act
				var got []EndedUnit
				got, err = r.next()

				// Assert
				if !slices.Equal(got, tc.want[i]) {
					t.Fatalf("call %d = %+v; want %+v", i+1, got, tc.want[i])
				}
			}
			if (err != nil) != (tc.wantErr != "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("last error = %v; want %q", err, tc.wantErr)
			}
		})
	}
}

func TestEndsReaderFailsOnEndsItCannotRead(t *testing.T) {
	// Arrange: a directory where a run's ends go.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ledgerRunPrefix+"7.1"+endsSuffix), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := (&endsReader{dir: dir, listed: true}).next()

	// Assert
	if len(got) != 0 || err == nil || !strings.Contains(err.Error(), "read a run's ended units ") {
		t.Fatalf("next = %+v, %v; want the read's failure", got, err)
	}
}

func TestHostEndedStatesTheUnitByItsTag(t *testing.T) {
	// Arrange
	h := seatHost(t, 2, 19, 4242, &recLog{})
	ends := listedEnds(t, h.Pool.Dir)

	// Act
	err := errors.Join(h.Ended("a", 0.5), h.Ended("b", 0))

	// Assert
	got, readErr := ends.next()
	if want := []EndedUnit{{"4242/a", 0.5}, {"4242/b", 0}}; err != nil || readErr != nil || !slices.Equal(got, want) {
		t.Fatalf("stated %+v (%v, %v); want %+v", got, err, readErr, want)
	}
}

func TestHostEndedFailsWhereItCannotState(t *testing.T) {
	cases := []struct {
		name string
		// breaks makes the statement fail.
		breaks func(t *testing.T, h Host)
		want   string
	}{
		{name: "its ends cannot be opened", breaks: func(t *testing.T, h Host) {
			if err := h.ledger.open(); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(h.Pool.Dir, ledgerRunPrefix+h.ledger.token+endsSuffix), 0o755); err != nil {
				t.Fatal(err)
			}
		}, want: "open the run's ended units: "},
		{name: "its ends cannot be written", breaks: func(t *testing.T, h Host) {
			if err := h.Ended("first", 1); err != nil {
				t.Fatal(err)
			}
			if err := h.ledger.ends.Close(); err != nil {
				t.Fatal(err)
			}
		}, want: "write the run's ended units: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := seatHost(t, 2, 19, 4242, &recLog{})
			tc.breaks(t, h)

			// Act
			err := h.Ended("a", 0.5)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Ended = %v; want %q", err, tc.want)
			}
		})
	}
}
