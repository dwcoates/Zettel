package revealpace

import (
	"context"
	"errors"
	"math"
	"reflect"
	"sync"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/displaystate"
)

// fakeStore is the durable record, in memory, with injectable failures. The
// tests read puts once the pacer is closed, and taken while it writes.
type fakeStore struct {
	windows []displaystate.RevealSpeedWindow
	readErr error
	putErr  error
	// busy, when set, holds every write until it is closed, and started is
	// told of each write begun.
	busy    chan struct{}
	started chan struct{}

	mu   sync.Mutex
	puts []displaystate.RevealSpeedWindow
}

// taken is how many windows the store took.
func (f *fakeStore) taken() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.puts)
}

func (f *fakeStore) PutRevealSpeedWindow(_ context.Context, w displaystate.RevealSpeedWindow) error {
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.busy != nil {
		<-f.busy
	}
	if f.putErr != nil {
		return f.putErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts = append(f.puts, w)
	return nil
}

func (f *fakeStore) RevealSpeedWindows(context.Context) ([]displaystate.RevealSpeedWindow, error) {
	return f.windows, f.readErr
}

var (
	prose    = Key{Model: "claude-opus-5", Kind: displaystate.RevealKindProse}
	thinking = Key{Model: "claude-opus-5", Kind: displaystate.RevealKindThinking}
)

// ramp answers n speeds 1, 2, ..., n, so the p-th percentile of a window of
// them is the value at index n*p/100, plus one.
func ramp(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = float64(i + 1)
	}
	return out
}

func load(t *testing.T, store *fakeStore) (*Pacer, *dlog.TestLogger) {
	t.Helper()
	log := dlog.NewTestLogger()
	p, err := Load(context.Background(), store, log)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	t.Cleanup(p.Close)
	return p, log
}

func observeAll(p *Pacer, key Key, speeds []float64) {
	for _, s := range speeds {
		p.Observe(key, s)
	}
}

func hasRecord(log *dlog.TestLogger, level, operation string) (dlog.Record, bool) {
	return dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: level, Operation: operation})
}

func TestDefaultBoundsPerKind(t *testing.T) {
	cases := []struct {
		name string
		kind displaystate.RevealKind
		want Bounds
	}{
		{name: "thinking", kind: displaystate.RevealKindThinking, want: Bounds{MinCharsPerSecond: 45, MaxCharsPerSecond: 55}},
		{name: "prose", kind: displaystate.RevealKindProse, want: Bounds{MinCharsPerSecond: 49, MaxCharsPerSecond: 90}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := DefaultBounds(tc.kind)

			// Assert
			if got != tc.want {
				t.Fatalf("DefaultBounds(%s) = %+v, want %+v", tc.kind, got, tc.want)
			}
		})
	}
}

func TestDefaultBoundsPanicsOnAnUnknownKind(t *testing.T) {
	// Assert
	defer func() {
		if recover() == nil {
			t.Fatal("DefaultBounds accepted an unknown kind")
		}
	}()

	// Act
	DefaultBounds("tool")
}

func TestBoundsIsTheKindsDefaultUntilEnoughBlocks(t *testing.T) {
	// Arrange
	p, _ := load(t, &fakeStore{})
	observeAll(p, prose, ramp(MinBlocks-1))

	// Act
	got := p.Bounds(prose)

	// Assert
	if want := DefaultBounds(displaystate.RevealKindProse); got != want {
		t.Fatalf("Bounds with %d blocks = %+v, want the default %+v", MinBlocks-1, got, want)
	}
}

func TestBoundsAreTheWindowsPercentilesOnceEnoughBlocks(t *testing.T) {
	// Arrange: 1..40 shuffled into arrival order, so the percentiles come
	// from the sorted speeds and not from the order they arrived in.
	p, _ := load(t, &fakeStore{})
	speeds := ramp(40)
	for i, j := 0, len(speeds)-1; i < j; i, j = i+1, j-1 {
		speeds[i], speeds[j] = speeds[j], speeds[i]
	}
	observeAll(p, prose, speeds)

	// Act
	got := p.Bounds(prose)

	// Assert: index 40*25/100 = 10 holds 11, index 40*38/100 = 15 holds 16.
	if want := (Bounds{MinCharsPerSecond: 11, MaxCharsPerSecond: 16}); got != want {
		t.Fatalf("Bounds = %+v, want %+v", got, want)
	}
}

func TestBoundsRoundToWholeCharsPerSecond(t *testing.T) {
	// Arrange: every block arrived at 44.6 chars/sec.
	p, _ := load(t, &fakeStore{})
	for range MinBlocks {
		p.Observe(prose, 44.6)
	}

	// Act
	got := p.Bounds(prose)

	// Assert
	if want := (Bounds{MinCharsPerSecond: 45, MaxCharsPerSecond: 45}); got != want {
		t.Fatalf("Bounds = %+v, want %+v", got, want)
	}
}

func TestBoundsAreNeverBelowOneCharPerSecond(t *testing.T) {
	// Arrange: every block arrived at a crawl.
	p, _ := load(t, &fakeStore{})
	for range MinBlocks {
		p.Observe(prose, 0.2)
	}

	// Act
	got := p.Bounds(prose)

	// Assert
	if want := (Bounds{MinCharsPerSecond: 1, MaxCharsPerSecond: 1}); got != want {
		t.Fatalf("Bounds = %+v, want %+v", got, want)
	}
}

func TestObserveDropsTheOldestSpeedOnceFull(t *testing.T) {
	// Arrange: a full window of slow blocks, then a full window of fast ones.
	p, _ := load(t, &fakeStore{})
	for range WindowSize {
		p.Observe(prose, 10)
	}
	for range WindowSize {
		p.Observe(prose, 100)
	}

	// Act
	got := p.Bounds(prose)

	// Assert
	if want := (Bounds{MinCharsPerSecond: 100, MaxCharsPerSecond: 100}); got != want {
		t.Fatalf("Bounds = %+v, want only the newest window %+v", got, want)
	}
}

func TestObservePanicsOnASpeedThatIsNotPositiveAndFinite(t *testing.T) {
	cases := []struct {
		name  string
		speed float64
	}{
		{name: "zero", speed: 0},
		{name: "negative", speed: -3},
		{name: "infinite", speed: math.Inf(1)},
		{name: "NaN", speed: math.NaN()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p, _ := load(t, &fakeStore{})

			// Assert
			defer func() {
				if recover() == nil {
					t.Fatalf("Observe accepted %v", tc.speed)
				}
				if got := p.Bounds(prose); got != DefaultBounds(displaystate.RevealKindProse) {
					t.Fatalf("a refused speed changed the window: Bounds = %+v", got)
				}
			}()

			// Act
			p.Observe(prose, tc.speed)
		})
	}
}

func TestWindowsAreKeptPerModelAndKind(t *testing.T) {
	// Arrange
	p, _ := load(t, &fakeStore{})
	for range MinBlocks {
		p.Observe(prose, 130)
	}

	// Act
	gotThinking := p.Bounds(thinking)
	gotOtherModel := p.Bounds(Key{Model: "claude-haiku-4-5", Kind: displaystate.RevealKindProse})

	// Assert
	if want := DefaultBounds(displaystate.RevealKindThinking); gotThinking != want {
		t.Fatalf("thinking Bounds = %+v, want its own default %+v", gotThinking, want)
	}
	if want := DefaultBounds(displaystate.RevealKindProse); gotOtherModel != want {
		t.Fatalf("another model's Bounds = %+v, want its own default %+v", gotOtherModel, want)
	}
}

func TestKindBoundsPoolsEveryModelOfTheKind(t *testing.T) {
	// Arrange: two models, neither with enough blocks alone, enough together,
	// and a thinking window that must stay out of the prose pool.
	p, _ := load(t, &fakeStore{})
	for range MinBlocks / 2 {
		p.Observe(prose, 60)
		p.Observe(Key{Model: "claude-haiku-4-5", Kind: displaystate.RevealKindProse}, 60)
	}
	for range MinBlocks {
		p.Observe(thinking, 7)
	}

	// Act
	got := p.KindBounds(displaystate.RevealKindProse)

	// Assert
	if want := (Bounds{MinCharsPerSecond: 60, MaxCharsPerSecond: 60}); got != want {
		t.Fatalf("KindBounds = %+v, want the pooled prose %+v", got, want)
	}
}

func TestKindBoundsIsTheKindsDefaultUntilEnoughBlocks(t *testing.T) {
	// Arrange
	p, _ := load(t, &fakeStore{})
	observeAll(p, prose, ramp(MinBlocks-1))

	// Act
	got := p.KindBounds(displaystate.RevealKindProse)

	// Assert
	if want := DefaultBounds(displaystate.RevealKindProse); got != want {
		t.Fatalf("KindBounds = %+v, want the default %+v", got, want)
	}
}

func TestLoadResumesTheStoredWindows(t *testing.T) {
	// Arrange
	store := &fakeStore{windows: []displaystate.RevealSpeedWindow{{Model: prose.Model, Kind: prose.Kind, CharsPerSecond: ramp(40)}}}

	// Act
	p, log := load(t, store)

	// Assert
	if want := (Bounds{MinCharsPerSecond: 11, MaxCharsPerSecond: 16}); p.Bounds(prose) != want {
		t.Fatalf("Bounds after load = %+v, want %+v", p.Bounds(prose), want)
	}
	if _, ok := hasRecord(log, "info", "daemon.revealpace.loaded"); !ok {
		t.Fatalf("no INFO load record: %v", log.Records())
	}
}

func TestLoadKeepsOnlyTheNewestSpeedsOfAnOversizedWindow(t *testing.T) {
	// Arrange: an older build's longer window, slow first and fast last.
	speeds := append(make([]float64, 0, 2*WindowSize), make([]float64, WindowSize)...)
	for i := range speeds {
		speeds[i] = 10
	}
	for range WindowSize {
		speeds = append(speeds, 100)
	}
	store := &fakeStore{windows: []displaystate.RevealSpeedWindow{{Model: prose.Model, Kind: prose.Kind, CharsPerSecond: speeds}}}

	// Act
	p, _ := load(t, store)

	// Assert
	if want := (Bounds{MinCharsPerSecond: 100, MaxCharsPerSecond: 100}); p.Bounds(prose) != want {
		t.Fatalf("Bounds = %+v, want only the newest %d speeds %+v", p.Bounds(prose), WindowSize, want)
	}
}

func TestLoadFailsWhenTheStoreCannotBeRead(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	store := &fakeStore{readErr: errors.New("disk gone")}

	// Act
	p, err := Load(context.Background(), store, log)

	// Assert
	if err == nil || p != nil {
		t.Fatalf("Load = (%v, %v), want a failure and no pacer", p, err)
	}
	r, ok := hasRecord(log, "error", "daemon.revealpace.load")
	if !ok || r.Context["error"] != "disk gone" {
		t.Fatalf("no ERROR load record carrying the cause: %v", log.Records())
	}
}

// noFailure fails the test when a write fails.
func noFailure(t *testing.T) func(error) {
	return func(err error) { t.Errorf("the window's write failed: %v", err) }
}

func TestPersistWritesTheKeysWindowOldestFirst(t *testing.T) {
	// Arrange
	store := &fakeStore{}
	p, _ := load(t, store)
	p.Observe(prose, 10)
	p.Observe(prose, 20)

	// Act
	p.Persist("ws-1", prose, noFailure(t))
	p.Close()

	// Assert
	want := []displaystate.RevealSpeedWindow{{Model: prose.Model, Kind: prose.Kind, CharsPerSecond: []float64{10, 20}}}
	if !reflect.DeepEqual(store.puts, want) {
		t.Fatalf("puts = %+v, want %+v", store.puts, want)
	}
}

func TestPersistReturnsWhileTheStoreIsBusy(t *testing.T) {
	// Arrange
	store := &fakeStore{busy: make(chan struct{})}
	p, _ := load(t, store)
	p.Observe(prose, 10)

	// Act: it returns, though the store answers only once released.
	p.Persist("ws-1", prose, noFailure(t))
	putsBefore := store.taken()
	close(store.busy)
	p.Close()

	// Assert
	if putsBefore != 0 || store.taken() != 1 {
		t.Fatalf("puts = %d while the store was busy and %d after, want 0 and 1", putsBefore, store.taken())
	}
}

func TestAWindowOwedTwiceIsWrittenOnceWithItsNewestSpeed(t *testing.T) {
	// Arrange: the store is busy with another workspace's window.
	store := &fakeStore{busy: make(chan struct{}), started: make(chan struct{}, 8)}
	p, _ := load(t, store)
	p.Observe(thinking, 5)
	p.Persist("ws-2", thinking, noFailure(t))
	<-store.started

	// Act
	p.Observe(prose, 10)
	p.Persist("ws-1", prose, noFailure(t))
	p.Observe(prose, 20)
	p.Persist("ws-1", prose, noFailure(t))
	close(store.busy)
	p.Close()

	// Assert
	want := []displaystate.RevealSpeedWindow{
		{Model: thinking.Model, Kind: thinking.Kind, CharsPerSecond: []float64{5}},
		{Model: prose.Model, Kind: prose.Kind, CharsPerSecond: []float64{10, 20}},
	}
	if !reflect.DeepEqual(store.puts, want) {
		t.Fatalf("puts = %+v, want %+v", store.puts, want)
	}
}

func TestTwoWindowsOwedByOneWorkspaceAreBothWritten(t *testing.T) {
	// Arrange
	held := []owedWrite{{key: prose}}

	// Act
	got := mergeOwed(held, []owedWrite{{key: thinking}, {key: prose}})

	// Assert
	if len(got) != 2 || got[0].key != prose || got[1].key != thinking {
		t.Fatalf("owed = %+v, want prose then thinking", got)
	}
}

func TestPersistTellsAndLogsAStoreFailure(t *testing.T) {
	// Arrange
	store := &fakeStore{putErr: errors.New("disk full")}
	p, log := load(t, store)
	p.Observe(prose, 10)
	var told error

	// Act
	p.Persist("ws-1", prose, func(err error) { told = err })
	p.Close()

	// Assert
	if !errors.Is(told, store.putErr) {
		t.Fatalf("told %v, want the store's failure", told)
	}
	r, ok := hasRecord(log, "error", "daemon.revealpace.persist")
	if !ok || r.Context["error"] != "disk full" || r.Context["model"] != prose.Model || r.Context["kind"] != string(prose.Kind) {
		t.Fatalf("no ERROR persist record carrying the key and cause: %v", log.Records())
	}
}
