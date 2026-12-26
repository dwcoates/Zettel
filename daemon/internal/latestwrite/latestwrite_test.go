package latestwrite

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"zettel/daemon/internal/inflight"
)

// written is one write the Writer made.
type written struct {
	key   string
	value int
}

// recorder is a write that records each write and, while its gate is set,
// waits on the gate before returning; started is told each write begun, and
// fail answers its error, a failed write being recorded in failures instead.
type recorder struct {
	mu       sync.Mutex
	writes   []written
	gate     chan struct{}
	started  chan string
	fail     func(written) error
	failures []written
}

func (r *recorder) write(key string, value int) error {
	if r.started != nil {
		r.started <- key
	}
	if r.gate != nil {
		<-r.gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		if err := r.fail(written{key, value}); err != nil {
			r.failures = append(r.failures, written{key, value})
			return err
		}
	}
	r.writes = append(r.writes, written{key, value})
	return nil
}

// errWrite is a failed write's error.
var errWrite = errors.New("the store refused the write")

// failing fails every write of VALUES.
func failing(values ...int) func(written) error {
	return func(w written) error {
		if slices.Contains(values, w.value) {
			return errWrite
		}
		return nil
	}
}

func (r *recorder) got() []written {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]written(nil), r.writes...)
}

// later is the merge that keeps the larger value, as a forward-only instant.
func later(held, next int) int { return max(held, next) }

func TestSubmitWritesTheValueOffTheCaller(t *testing.T) {
	// Arrange
	r := &recorder{started: make(chan string, 1)}
	w := New(r.write, later)

	// Act
	w.Submit("ws-1", 5)
	<-r.started
	w.Close()

	// Assert
	if got, want := r.got(), []written{{"ws-1", 5}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}

func TestSubmitReturnsWhileAWriteIsStillRunning(t *testing.T) {
	// Arrange: the first write is held mid-way.
	r := &recorder{gate: make(chan struct{}), started: make(chan string, 2)}
	w := New(r.write, later)
	w.Submit("ws-1", 1)
	<-r.started

	// Act: a second change is submitted while the first write waits.
	w.Submit("ws-2", 2)

	// Assert: the submit returned with the write still held; releasing it
	// writes both.
	if got := r.got(); len(got) != 0 {
		t.Fatalf("writes = %v, want none finished while the first is held", got)
	}
	close(r.gate)
	w.Close()
	if got, want := r.got(), []written{{"ws-1", 1}, {"ws-2", 2}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}

func TestAKeySubmittedAgainBeforeItsWriteIsWrittenOnceMerged(t *testing.T) {
	// Arrange: a write is held, so what follows waits as one batch.
	r := &recorder{gate: make(chan struct{}), started: make(chan string, 4)}
	w := New(r.write, later)
	w.Submit("ws-0", 0)
	<-r.started

	// Act
	w.Submit("ws-1", 7)
	w.Submit("ws-1", 3)
	w.Submit("ws-1", 9)
	close(r.gate)
	w.Close()

	// Assert
	if got, want := r.got(), []written{{"ws-0", 0}, {"ws-1", 9}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %v, want ws-1 written once with the merged value", got)
	}
}

func TestHeldKeysAreWrittenInTheOrderFirstSubmitted(t *testing.T) {
	// Arrange
	r := &recorder{gate: make(chan struct{}), started: make(chan string, 4)}
	w := New(r.write, later)
	w.Submit("ws-0", 0)
	<-r.started

	// Act
	w.Submit("ws-b", 1)
	w.Submit("ws-a", 2)
	w.Submit("ws-b", 3)
	close(r.gate)
	w.Close()

	// Assert
	if got, want := r.got(), []written{{"ws-0", 0}, {"ws-b", 3}, {"ws-a", 2}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}

func TestCloseWritesEverythingHeldBeforeItReturns(t *testing.T) {
	// Arrange: a write is held, and two more changes wait behind it.
	r := &recorder{gate: make(chan struct{}), started: make(chan string, 3)}
	w := New(r.write, later)
	w.Submit("ws-1", 1)
	<-r.started
	w.Submit("ws-2", 2)
	w.Submit("ws-3", 3)
	closed := make(chan struct{})

	// Act
	go func() {
		w.Close()
		close(closed)
	}()
	close(r.gate)
	<-closed

	// Assert
	if got, want := r.got(), []written{{"ws-1", 1}, {"ws-2", 2}, {"ws-3", 3}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %v, want every held change written by Close", got)
	}
}

func TestASubmitAfterCloseWritesOnItsCaller(t *testing.T) {
	// Arrange
	r := &recorder{}
	w := New(r.write, later)
	w.Close()

	// Act
	w.Submit("ws-1", 4)

	// Assert: written before Submit returned.
	if got, want := r.got(), []written{{"ws-1", 4}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}

func TestASecondCloseReturns(t *testing.T) {
	// Arrange
	r := &recorder{}
	w := New(r.write, later)
	w.Submit("ws-1", 1)
	w.Close()

	// Act
	w.Close()

	// Assert
	if got, want := r.got(), []written{{"ws-1", 1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}

func TestAHeldValueIsItsWorkspacesWorkInFlight(t *testing.T) {
	// Arrange: ws-busy's write is held mid-way, and ws-held waits behind it,
	// submitted twice.
	r := &recorder{gate: make(chan struct{}), started: make(chan string, 2)}
	w := New(r.write, later)
	busy, waiting := inflight.ForWorkspace("ws-busy"), inflight.ForWorkspace("ws-held")

	// Act
	w.Submit("ws-busy", 1)
	<-r.started
	w.Submit("ws-held", 2)
	w.Submit("ws-held", 3)

	// Assert: each counts once while its write has not returned, and neither
	// once every write has.
	if b, h := busy.InFlight(), waiting.InFlight(); b != 1 || h != 1 {
		t.Fatalf("in flight = %d being written and %d held, want 1 and 1", b, h)
	}
	close(r.gate)
	w.Close()
	if b, h := busy.InFlight(), waiting.InFlight(); b != 0 || h != 0 {
		t.Fatalf("in flight after every write = %d and %d, want 0 and 0", b, h)
	}
}

func TestFlushOfAKeyWithNothingUnwrittenReturns(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(w *Writer[string, int])
	}{
		{name: "nothing submitted", arrange: func(*Writer[string, int]) {}},
		{name: "its value written", arrange: func(w *Writer[string, int]) { w.Submit("ws-1", 1); w.Close() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := New((&recorder{}).write, later)
			defer w.Close()
			tt.arrange(w)

			// Act
			err := w.Flush(context.Background(), "ws-1")

			// Assert
			if err != nil {
				t.Fatalf("Flush = %v, want nil", err)
			}
		})
	}
}

func TestFlushReturnsOnceTheKeysValuesAreWritten(t *testing.T) {
	tests := []struct {
		name   string
		submit []written
		want   []written
	}{
		{name: "a value being written", want: []written{{"ws-1", 1}}},
		{name: "a value held behind its own write", submit: []written{{"ws-1", 2}}, want: []written{{"ws-1", 1}, {"ws-1", 2}}},
		{name: "a value merged into the one held", submit: []written{{"ws-1", 2}, {"ws-1", 3}}, want: []written{{"ws-1", 1}, {"ws-1", 3}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: ws-1's first write is held mid-way.
			r := &recorder{gate: make(chan struct{}), started: make(chan string, 4)}
			w := New(r.write, later)
			defer w.Close()
			w.Submit("ws-1", 1)
			<-r.started
			for _, v := range tt.submit {
				w.Submit(v.key, v.value)
			}
			type answer struct {
				err    error
				writes []written
			}
			flushed := make(chan answer, 1)

			// Act
			go func() {
				err := w.Flush(context.Background(), "ws-1")
				flushed <- answer{err: err, writes: r.got()}
			}()
			close(r.gate)

			// Assert: read as Flush returned.
			if got := <-flushed; got.err != nil || !reflect.DeepEqual(got.writes, tt.want) {
				t.Fatalf("Flush = %v with writes %v, want %v written", got.err, got.writes, tt.want)
			}
		})
	}
}

func TestFlushWaitsForNoOtherKey(t *testing.T) {
	// Arrange: ws-busy's write is held mid-way, and ws-1 has nothing unwritten.
	r := &recorder{gate: make(chan struct{}), started: make(chan string, 1)}
	w := New(r.write, later)
	w.Submit("ws-busy", 1)
	<-r.started

	// Act
	err := w.Flush(context.Background(), "ws-1")

	// Assert: it returned with the other write still held.
	if err != nil || len(r.got()) != 0 {
		t.Fatalf("Flush = %v with writes %v, want nil while ws-busy's write is held", err, r.got())
	}
	close(r.gate)
	w.Close()
}

func TestAFlushWhoseContextEndsKeepsTheValue(t *testing.T) {
	// Arrange
	r := &recorder{gate: make(chan struct{}), started: make(chan string, 1)}
	w := New(r.write, later)
	w.Submit("ws-1", 1)
	<-r.started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := w.Flush(ctx, "ws-1")

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Flush = %v, want its context's end", err)
	}
	close(r.gate)
	w.Close()
	if got, want := r.got(), []written{{"ws-1", 1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %v, want %v written all the same", got, want)
	}
}

// TestAFlushWaitsForTheValueHeldBehindTheOneBeingWritten: the write under way
// ends, and the later value's has only begun.
func TestAFlushWaitsForTheValueHeldBehindTheOneBeingWritten(t *testing.T) {
	// Arrange: ws-1's first write is held mid-way, and a later value waits.
	r := &recorder{gate: make(chan struct{}), started: make(chan string, 2)}
	w := New(r.write, later)
	w.Submit("ws-1", 1)
	<-r.started
	w.Submit("ws-1", 2)
	w.mu.Lock()
	last := w.lastWrite("ws-1")
	w.mu.Unlock()

	// Act: the first write returns, and the second begins.
	r.gate <- struct{}{}
	<-r.started

	// Assert
	select {
	case <-last.written:
		t.Fatal("the write a Flush waits for ended with the first value's, want the later one's")
	default:
	}
	close(r.gate)
	w.Close()
	<-last.written
	if last.err != nil {
		t.Fatalf("the later write = %v, want nil", last.err)
	}
}

func TestAFlushAnswersTheFailureOfItsWrite(t *testing.T) {
	// Arrange: the write is held mid-way, and fails.
	r := &recorder{gate: make(chan struct{}), started: make(chan string, 1), fail: failing(1)}
	w := New(r.write, later)
	defer w.Close()
	w.Submit("ws-1", 1)
	<-r.started
	w.mu.Lock()
	last := w.lastWrite("ws-1")
	w.mu.Unlock()

	// Act
	close(r.gate)
	<-last.written

	// Assert
	if !errors.Is(last.err, errWrite) {
		t.Fatalf("the write's outcome = %v, want its failure", last.err)
	}
}

func TestAFlushWritesAgainAValueWhoseWriteFailed(t *testing.T) {
	tests := []struct {
		name string
		// failures is how many writes fail before one is made.
		failures int
		wantErr  error
		want     []written
	}{
		{name: "the store writes again", failures: 1, want: []written{{"ws-1", 1}}},
		{name: "the store still fails", failures: 2, wantErr: errWrite},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: ws-1's write failed; ws-2's began only after it ended.
			remaining := tt.failures
			r := &recorder{started: make(chan string, 3), fail: func(v written) error {
				if v.key == "ws-1" && remaining > 0 {
					remaining--
					return errWrite
				}
				return nil
			}}
			w := New(r.write, later)
			defer w.Close()
			w.Submit("ws-1", 1)
			<-r.started
			w.Submit("ws-2", 0)
			<-r.started

			// Act
			err := w.Flush(context.Background(), "ws-1")

			// Assert
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Flush = %v, want %v", err, tt.wantErr)
			}
			got := slices.DeleteFunc(r.got(), func(v written) bool { return v.key != "ws-1" })
			if !slices.Equal(got, tt.want) {
				t.Fatalf("writes of ws-1 = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestAFailedValueIsMergedUnderALaterOne: the value the store missed is kept,
// whether the later one came before or after its write failed.
func TestAFailedValueIsMergedUnderALaterOne(t *testing.T) {
	tests := []struct {
		name string
		// submittedFirst has the later value held before the write fails.
		submittedFirst bool
	}{
		{name: "submitted while the failing write ran", submittedFirst: true},
		{name: "submitted after the write failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: ws-1's write of 5, held mid-way, will fail.
			r := &recorder{gate: make(chan struct{}), started: make(chan string, 2), fail: failing(5)}
			sum := func(held, next int) int { return held*10 + next }
			w := New(r.write, sum)
			w.Submit("ws-1", 5)
			<-r.started
			w.mu.Lock()
			failed := w.lastWrite("ws-1")
			w.mu.Unlock()

			// Act
			if tt.submittedFirst {
				w.Submit("ws-1", 3)
			}
			close(r.gate)
			<-failed.written
			if !tt.submittedFirst {
				w.Submit("ws-1", 3)
			}
			w.Close()

			// Assert: the failed value first, the later one over it.
			if got, want := r.got(), []written{{"ws-1", 53}}; !slices.Equal(got, want) {
				t.Fatalf("writes = %v, want %v", got, want)
			}
		})
	}
}

func TestAFlushOfAClosedWriterAnswersTheFailureThatStands(t *testing.T) {
	// Arrange: ws-1's write failed, and the Writer closed.
	r := &recorder{fail: failing(1)}
	w := New(r.write, later)
	w.Submit("ws-1", 1)
	w.Close()

	// Act
	err := w.Flush(context.Background(), "ws-1")

	// Assert: Close tried once more, and nothing has since.
	if !errors.Is(err, errWrite) || len(r.failures) != 2 {
		t.Fatalf("Flush = %v after %d failed writes, want the failure after Close's second try", err, len(r.failures))
	}
}

func TestCloseWritesOnceMoreAValueWhoseWriteFailed(t *testing.T) {
	// Arrange: ws-1's write fails once, and ws-2's begins only after it ended.
	failed := false
	r := &recorder{started: make(chan string, 3), fail: func(v written) error {
		if v.key == "ws-1" && !failed {
			failed = true
			return errWrite
		}
		return nil
	}}
	w := New(r.write, later)
	w.Submit("ws-1", 1)
	<-r.started
	w.Submit("ws-2", 2)
	<-r.started

	// Act
	w.Close()

	// Assert
	if got, want := r.got(), []written{{"ws-2", 2}, {"ws-1", 1}}; !slices.Equal(got, want) {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}

func TestAFlushAnswersTheLastSubmitAfterClose(t *testing.T) {
	tests := []struct {
		name    string
		submit  []int
		wantErr error
	}{
		{name: "one that failed", submit: []int{1}, wantErr: errWrite},
		{name: "one written after another failed", submit: []int{1, 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := New((&recorder{fail: failing(1)}).write, later)
			w.Close()
			for _, v := range tt.submit {
				w.Submit("ws-1", v)
			}

			// Act
			err := w.Flush(context.Background(), "ws-1")

			// Assert
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Flush = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestAForgottenValueIsNotWrittenAgain(t *testing.T) {
	// Arrange: ws-1's write failed; ws-2's began only after it ended.
	r := &recorder{started: make(chan string, 2), fail: failing(1)}
	w := New(r.write, later)
	w.Submit("ws-1", 1)
	<-r.started
	w.Submit("ws-2", 2)
	<-r.started

	// Act
	w.Forget("ws-1")
	err := w.Flush(context.Background(), "ws-1")
	w.Close()

	// Assert
	if err != nil || len(r.failures) != 1 {
		t.Fatalf("Flush = %v after %d failed writes, want nil and the first alone", err, len(r.failures))
	}
}

// batches is a write of many keys at once that records each it was given, and
// waits on its gate before returning; started is told each write begun, and
// fail names the keys it could not write.
type batches struct {
	gate    chan struct{}
	started chan struct{}
	fail    []string

	mu   sync.Mutex
	seen []map[string]int
}

func newBatches(fail ...string) *batches {
	return &batches{gate: make(chan struct{}), started: make(chan struct{}, 8), fail: fail}
}

func (b *batches) write(values map[string]int) map[string]error {
	b.started <- struct{}{}
	<-b.gate
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen = append(b.seen, maps.Clone(values))
	failed := make(map[string]error)
	for _, key := range b.fail {
		if _, given := values[key]; given {
			failed[key] = errWrite
		}
	}
	return failed
}

func TestValuesSubmittedTogetherAreWrittenInOneWrite(t *testing.T) {
	// Arrange
	b := newBatches()
	close(b.gate)
	w := NewTogether(b.write, later)

	// Act
	w.SubmitAll(map[string]int{"ws-1": 1, "ws-2": 2, "ws-3": 3})
	w.Close()

	// Assert
	if want := []map[string]int{{"ws-1": 1, "ws-2": 2, "ws-3": 3}}; !reflect.DeepEqual(b.seen, want) {
		t.Fatalf("writes = %v, want %v", b.seen, want)
	}
}

func TestEverythingHeldBehindAWriteIsTheNextOne(t *testing.T) {
	// Arrange: a write is held mid-way.
	b := newBatches()
	w := NewTogether(b.write, later)
	w.Submit("ws-busy", 1)
	<-b.started

	// Act: two keys are submitted behind it, one of them twice.
	w.Submit("ws-1", 1)
	w.Submit("ws-2", 2)
	w.Submit("ws-1", 3)
	close(b.gate)
	w.Close()

	// Assert
	if want := []map[string]int{{"ws-busy": 1}, {"ws-1": 3, "ws-2": 2}}; !reflect.DeepEqual(b.seen, want) {
		t.Fatalf("writes = %v, want %v", b.seen, want)
	}
}

func TestAFailureInAWriteOfManyIsItsOwnKeysAlone(t *testing.T) {
	// Arrange: the store refuses ws-bad's value in every write.
	b := newBatches("ws-bad")
	close(b.gate)
	w := NewTogether(b.write, later)
	w.SubmitAll(map[string]int{"ws-1": 1, "ws-bad": 2})

	// Act
	good := w.Flush(context.Background(), "ws-1")
	bad := w.Flush(context.Background(), "ws-bad")
	w.Close()

	// Assert: only the refused one is owed, and written once more by Close.
	if good != nil || !errors.Is(bad, errWrite) {
		t.Fatalf("Flush of the written key = %v and of the refused one = %v, want nil and the refusal", good, bad)
	}
	if last := b.seen[len(b.seen)-1]; !reflect.DeepEqual(last, map[string]int{"ws-bad": 2}) {
		t.Fatalf("the last write = %v, want the refused key's alone", last)
	}
}

func TestASubmitOfManyAfterCloseWritesThemInOneWrite(t *testing.T) {
	// Arrange
	b := newBatches("ws-bad")
	close(b.gate)
	w := NewTogether(b.write, later)
	w.Close()

	// Act
	w.SubmitAll(map[string]int{"ws-1": 1, "ws-bad": 2})

	// Assert: written on the caller, the refused one's failure standing.
	if want := []map[string]int{{"ws-1": 1, "ws-bad": 2}}; !reflect.DeepEqual(b.seen, want) {
		t.Fatalf("writes = %v, want %v", b.seen, want)
	}
	if err := w.Flush(context.Background(), "ws-1"); err != nil {
		t.Fatalf("Flush of the written key = %v, want nil", err)
	}
	if err := w.Flush(context.Background(), "ws-bad"); !errors.Is(err, errWrite) {
		t.Fatalf("Flush of the refused key = %v, want the refusal", err)
	}
}

func TestASubmitOfNothingWritesNothing(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("closed %t", closed), func(t *testing.T) {
			// Arrange
			b := newBatches()
			close(b.gate)
			w := NewTogether(b.write, later)
			if closed {
				w.Close()
			}

			// Act
			w.SubmitAll(nil)
			w.Close()

			// Assert
			if len(b.seen) != 0 {
				t.Fatalf("writes = %v, want none", b.seen)
			}
		})
	}
}

func TestValuesSubmittedTogetherToAWriterOfOneAreWrittenApart(t *testing.T) {
	// Arrange
	r := &recorder{}
	w := New(r.write, later)

	// Act
	w.SubmitAll(map[string]int{"ws-1": 1, "ws-2": 2})
	w.Close()

	// Assert
	got := r.got()
	slices.SortFunc(got, func(a, b written) int { return strings.Compare(a.key, b.key) })
	if want := []written{{"ws-1", 1}, {"ws-2", 2}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("writes = %v, want %v", got, want)
	}
}
