package merge

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// Records of a wait for the main checkout's lock.
const (
	opMainCheckout      = "daemon.merge.main_checkout"
	checkoutWaitsRecord = "waiting for the main checkout's other writer to end"
	checkoutTakenRecord = "the main checkout's other writer ended"
	landedUntagged      = "another writer held the main checkout, so the landed merge could not be tagged; it is drawn without a version"
)

// writeCheckout holds the lock of REPO's main checkout as another writer does.
func writeCheckout(t *testing.T, h *harness, repo mergestate.RepoKey) *recordlock.Inheritable {
	t.Helper()
	if err := makeLockDir(h.o.lockDir); err != nil {
		t.Fatal(err)
	}
	lock, err := recordlock.TryHoldInheritable(h.o.mainCheckoutLock(repo))
	if err != nil || lock == nil {
		t.Fatalf("TryHoldInheritable = %v, %v; want the lock free", lock, err)
	}
	t.Cleanup(lock.LetGo)
	return lock
}

// breakCheckoutLock has the main checkout's lock fail to open.
func breakCheckoutLock(t *testing.T, h *harness, repo mergestate.RepoKey) {
	t.Helper()
	if err := os.MkdirAll(h.o.mainCheckoutLock(repo), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestHoldMainCheckout(t *testing.T) {
	gone := errors.New("the caller's work ended")
	tests := []struct {
		name string
		// held has another writer hold the lock, and ended its caller's work end
		// before the wait; broken has the lock fail to open.
		held, ended, broken bool
		wait                time.Duration
		want                error
		wantWaited          bool
	}{
		{name: "a checkout nobody writes is held at once", wait: time.Minute},
		{name: "one being written is refused with no wait", held: true, want: errMainCheckoutHeld},
		{name: "one written for the whole wait is refused", held: true, wait: mainCheckoutWait, want: errMainCheckoutHeld, wantWaited: true},
		{name: "a wait its caller's work ended under answers why", held: true, ended: true, wait: time.Minute, want: gone, wantWaited: true},
		{name: "a lock that cannot be opened is its error", broken: true, wait: time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.outlived(mainCheckoutWait)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			if tt.held {
				writeCheckout(t, h, h.repoKey())
			}
			if tt.ended {
				cancel(gone)
			}
			if tt.broken {
				breakCheckoutLock(t, h, h.repoKey())
			}

			// Act
			lock, err := h.o.holdMainCheckout(ctx, h.repoKey(), tt.wait)

			// Assert
			if granted := !tt.held && !tt.broken; granted {
				if err != nil || lock == nil {
					t.Fatalf("holdMainCheckout = %v, %v; want the lock", lock, err)
				}
				lock.LetGo()
			} else if err == nil || lock != nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("holdMainCheckout = %v, %v; want %v", lock, err, tt.want)
			}
			if errors.Is(err, errMainCheckoutHeld) && !strings.Contains(err.Error(), h.o.mainCheckoutLock(h.repoKey())) {
				t.Fatalf("holdMainCheckout = %v, want it to name the lock", err)
			}
			record, waited := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opMainCheckout, Message: checkoutWaitsRecord})
			if waited != tt.wantWaited || (waited && (record.Context["bound"] != tt.wait.String() || record.Context["repo"] != string(h.repoKey()))) {
				t.Fatalf("record %+v (found %v), want a wait of %s recorded %v", record, waited, tt.wait, tt.wantWaited)
			}
		})
	}
}

func TestTheMainCheckoutsLockNeverPutsAVanishedStateRootBack(t *testing.T) {
	// Arrange: a state root that is gone.
	h := newHarness(t)
	root := filepath.Join(t.TempDir(), "root")
	h.o.lockDir = filepath.Join(root, "merge-locks")

	// Act
	lock, err := h.o.holdMainCheckout(context.Background(), h.repoKey(), 0)

	// Assert
	if _, statErr := os.Stat(root); lock != nil || !errors.Is(err, fs.ErrNotExist) || !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("holdMainCheckout = %v, %v and the root %v; want a not-exist error and no root", lock, err, statErr)
	}
}

func TestHoldMainCheckoutTakesItOnceItsOtherWriterEnds(t *testing.T) {
	// Arrange
	h := newHarness(t)
	other := writeCheckout(t, h, h.repoKey())
	type answer struct {
		lock *recordlock.Inheritable
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		lock, err := h.o.holdMainCheckout(context.Background(), h.repoKey(), waitBound)
		answered <- answer{lock, err}
	}()
	awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opMainCheckout, Message: checkoutWaitsRecord})

	// Act
	other.LetGo()

	// Assert
	got := receiveWithin(t, answered, "the lock")
	if got.err != nil || got.lock == nil {
		t.Fatalf("holdMainCheckout = %v, %v; want the lock", got.lock, got.err)
	}
	got.lock.LetGo()
	if record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opMainCheckout, Message: checkoutTakenRecord}); !ok || record.Context["waited_ms"] == nil {
		t.Fatalf("record %+v (found %v), want how long it waited", record, ok)
	}
}

func TestTwoSpellingsOfARepositoryShareItsCheckoutsLock(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	first, second := h.o.mainCheckoutLock("/repos/a/.git"), h.o.mainCheckoutLock("/repos/a/b/../.git")
	other := h.o.mainCheckoutLock("/repos/b/.git")

	// Assert
	if first != second || first == other {
		t.Fatalf("locks %q, %q and %q; want the first two the same and the third its own", first, second, other)
	}
}

func TestAQueuedMergeLandsOnlyUnderTheMainCheckoutsLock(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
		lands   bool
	}{
		{name: "a checkout nobody writes is landed on", arrange: func(*testing.T, *harness) {}, lands: true},
		{name: "one written for the whole wait fails the merge, landing nothing", arrange: func(t *testing.T, h *harness) {
			writeCheckout(t, h, h.repoKey())
			h.outlived(mainCheckoutWait)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			landing(h, 2)
			tt.arrange(t, h)

			// Act
			admitted(t, h)

			// Assert
			h.git.mu.Lock()
			landed := slices.Clone(h.git.fastForwards)
			h.git.mu.Unlock()
			if (len(landed) == 1) != tt.lands || len(landed) > 1 {
				t.Fatalf("fast-forwards %v, want landed %v", landed, tt.lands)
			}
			_, failed := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error"})
			if failed == tt.lands {
				t.Fatalf("records = %v, want an ERROR only for the merge that did not land", h.logs.Records())
			}
			if tt.lands {
				writeCheckout(t, h, h.repoKey())
			}
		})
	}
}

// TestAQueuedMergeThatWaitedOutAnotherLandingStartsOverOnWhatItLanded covers a
// target that moves while the merge waits for its lock: it is read under it.
func TestAQueuedMergeThatWaitedOutAnotherLandingStartsOverOnWhatItLanded(t *testing.T) {
	// Arrange
	h := newHarness(t)
	landing(h, 1)
	h.gatePasses("daemon")
	h.git.refs["HEAD"] = "old"
	other := writeCheckout(t, h, h.repoKey())
	enqueue(t, h)
	done := admitAsync(h, context.Background())
	awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opMainCheckout, Message: checkoutWaitsRecord})

	// Act: the other landing moves the target and ends.
	h.git.mu.Lock()
	h.git.refs["HEAD"] = "new"
	h.git.mu.Unlock()
	other.LetGo()

	// Assert
	if err := receiveWithin(t, done, "the merge"); err != nil {
		t.Fatalf("the merge ended on: %v", err)
	}
	h.git.mu.Lock()
	defer h.git.mu.Unlock()
	if len(h.git.merges) != 1 || h.git.merges[0].Base != "new" || len(h.git.fastForwards) != 1 {
		t.Fatalf("merge commits %+v, fast-forwards %v; want one of each on the new tip", h.git.merges, h.git.fastForwards)
	}
	noErrors(t, h)
}

func TestAQueuedMergeHoldsTheCheckoutToItsTag(t *testing.T) {
	for _, call := range []string{"fast_forward", "create_annotated_tag"} {
		t.Run(call, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			landing(h, 1)
			h.git.tagsMerged = []string{"0.4.7"}
			entered, release := h.git.hold(call)
			if err := h.request(t, withVersion(aSaidLine()), RequestedByUser); err != nil {
				t.Fatalf("Enqueue: %v", err)
			}
			done := admitAsync(h, context.Background())
			receiveWithin(t, entered, call)

			// Act
			lock, err := recordlock.TryHoldInheritable(h.o.mainCheckoutLock(h.repoKey()))
			close(release)

			// Assert
			if err != nil || lock != nil {
				t.Fatalf("TryHoldInheritable = %v, %v; want the merge to hold it", lock, err)
			}
			if err := receiveWithin(t, done, "the merge"); err != nil {
				t.Fatalf("the merge ended on: %v", err)
			}
			writeCheckout(t, h, h.repoKey())
		})
	}
}

func TestABatchHoldsTheCheckoutFromItsMoveToItsTags(t *testing.T) {
	for _, call := range batchLandingCalls {
		t.Run(call, func(t *testing.T) {
			// Arrange
			b, release, done := batchLandingHeldAt(t, call)

			// Act
			lock, err := recordlock.TryHoldInheritable(b.h.o.mainCheckoutLock(scopedKey(b.h)))
			close(release)

			// Assert
			if err != nil || lock != nil {
				t.Fatalf("TryHoldInheritable = %v, %v; want the batch's landing to hold it", lock, err)
			}
			if err := receiveWithin(t, done, "the batch's last merge"); err != nil {
				t.Fatalf("the merge ended on: %v", err)
			}
			writeCheckout(t, b.h, scopedKey(b.h))
		})
	}
}

// TestAMergeLandedWithItsBatchConcludesWhateverHoldsTheCheckout covers the
// version a merge may still have to tag once its batch landed: made under the
// checkout's lock, and never what fails a merge that landed.
func TestAMergeLandedWithItsBatchConcludesWhateverHoldsTheCheckout(t *testing.T) {
	tests := []struct {
		name string
		// tagLost is alpha's tag missing after the landing, and written another
		// writer holding the checkout from then on.
		tagLost, written bool
		// tags is how many tags are made in all, the lost one included.
		tags       int
		wantRecord bool
	}{
		{name: "one tagged waits for no other writer", written: true, tags: 2},
		{name: "one untagged is tagged", tagLost: true, tags: 3},
		{name: "one untagged under another writer has no version", tagLost: true, written: true, tags: 2, wantRecord: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the batch's deploy runs between its landing and alpha's end.
			b := batching(t, "alpha", "beta")
			b.chooses(t, "alpha beta")
			b.h.outlived(mainCheckoutWait)
			var once sync.Once
			b.h.hooks.onRun = func([]string) {
				once.Do(func() {
					if tt.tagLost {
						b.git.cmu.Lock()
						delete(b.git.tags, "0.4.8")
						b.git.cmu.Unlock()
					}
					if tt.written {
						writeCheckout(t, b.h, scopedKey(b.h))
					}
				})
			}

			// Act
			b.settle(t)

			// Assert
			record, found := b.h.recordFor(dlog.LevelError, "daemon.merge.version")
			if found != tt.wantRecord {
				t.Fatalf("ERROR record %+v (found %v), want one: %v", record, found, tt.wantRecord)
			}
			if found && (record.Message != landedUntagged || record.Context[dlog.KeyWorkspaceID] != "ws-alpha" || !strings.Contains(record.Context["error"].(string), b.h.o.mainCheckoutLock(scopedKey(b.h)))) {
				t.Fatalf("record %+v, want alpha's missing version naming the lock", record)
			}
			if _, failed := b.h.recordFor(dlog.LevelError, "daemon.merge.fault"); failed || len(b.line()) != 0 || len(b.git.createdTags) != tt.tags {
				t.Fatalf("failed %v with %v left in line and tags %v; want both merges concluded with %d tags made", failed, b.line(), b.git.createdTags, tt.tags)
			}
		})
	}
}

func TestAMergeResumedAtItsCommitWaitsForTheCheckoutsLock(t *testing.T) {
	// Arrange
	h := newHarness(t)
	interruptedAt(t, h, atCommit)
	h.git.refs["HEAD"] = resumeTip
	h.git.refs["feature"] = gatedHead
	writeCheckout(t, h, h.repoKey())
	h.outlived(mainCheckoutWait)

	// Act
	resume(t, h)

	// Assert
	if facts := h.footer.last(); facts.State != StateFailed || !strings.Contains(facts.Detail, h.o.mainCheckoutLock(h.repoKey())) {
		t.Fatalf("facts = %+v, want a failure naming the lock", facts)
	}
	if len(h.git.fastForwards) != 0 {
		t.Fatalf("fast-forwards = %v, want none", h.git.fastForwards)
	}
}

// TestAMergeResumedAfterItsFastForwardHasLandedWhateverHoldsTheCheckout keeps a
// lock that never came free from failing a merge its target already carries.
func TestAMergeResumedAfterItsFastForwardHasLandedWhateverHoldsTheCheckout(t *testing.T) {
	// Arrange
	h := newHarness(t)
	interruptedAt(t, h, atCommit)
	h.db.mu.Lock()
	h.db.queues[h.repoKey()][0].Source.Version = aSaidLine()
	h.db.mu.Unlock()
	h.git.refs["HEAD"] = mergeSHA
	h.git.tagsMerged = []string{"0.4.7"}
	writeCheckout(t, h, h.repoKey())
	h.outlived(mainCheckoutWait)

	// Act
	resume(t, h)

	// Assert
	if facts := h.footer.last(); facts.State != StateMerged || len(h.git.createdTags) != 0 {
		t.Fatalf("facts = %+v with tags %v, want it landed and untagged", facts, h.git.createdTags)
	}
	record, found := h.recordFor(dlog.LevelError, "daemon.merge.version")
	if !found || record.Message != landedUntagged || record.Context["commit"] != mergeSHA || !strings.Contains(record.Context["error"].(string), h.o.mainCheckoutLock(h.repoKey())) {
		t.Fatalf("record %+v (found %v), want the missing version naming the commit and the lock", record, found)
	}
}

func TestHoldCheckout(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness)
		want    error
		held    bool
	}{
		{name: "a checkout nobody writes is held until its release", arrange: func(*testing.T, *harness) {}, held: true},
		{name: "one written for the whole wait is refused", want: errMainCheckoutHeld, arrange: func(t *testing.T, h *harness) {
			writeCheckout(t, h, h.repoKey())
			h.outlived(mainCheckoutWait)
		}},
		{name: "a directory in no repository is its error", arrange: func(_ *testing.T, h *harness) {
			h.git.commonDirErr = errors.New("not a repository")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(t, h)

			// Act
			release, err := h.o.HoldCheckout(context.Background(), h.targetD)

			// Assert
			if !tt.held {
				if err == nil || release != nil || (tt.want != nil && !errors.Is(err, tt.want)) {
					t.Fatalf("HoldCheckout = %v, want nothing held and %v", err, tt.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("HoldCheckout: %v", err)
			}
			if lock, err := recordlock.TryHoldInheritable(h.o.mainCheckoutLock(h.repoKey())); err != nil || lock != nil {
				t.Fatalf("TryHoldInheritable = %v, %v; want it held", lock, err)
			}
			release()
			writeCheckout(t, h, h.repoKey())
		})
	}
}

// TestALeadsWaitForTheCheckoutIsCutByWhatTakesItsFinish covers a landing not
// begun: nothing of it is carried whole, so nothing waits for its lock.
func TestALeadsWaitForTheCheckoutIsCutByWhatTakesItsFinish(t *testing.T) {
	tests := []struct {
		name string
		take func(h *harness) <-chan error
	}{
		{name: "the daemon's exit", take: drainAsync},
		{name: "its workspace's transfer", take: suspendAsync},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := finishing(t)
			writeCheckout(t, h, deployCheckKey(h))
			done := finishAsync(h)
			awaitLogged(t, h, dlog.RecordQuery{Level: "info", Operation: opMainCheckout, Message: checkoutWaitsRecord})

			// Act
			taken := tt.take(h)

			// Assert
			if err := receiveWithin(t, taken, "what takes the finish"); err != nil {
				t.Fatal(err)
			}
			receiveWithin(t, done, "the finish request's end")
			if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationLanding || f.GateRounds != 0 || len(h.hooks.ran()) != 0 {
				t.Fatalf("finish %+v after %d landings, want it at its landing with nothing run", f, len(h.hooks.ran()))
			}
			noErrors(t, h)
		})
	}
}

func TestALeadsLandingWhoseWaitForTheCheckoutRunsOutIsSentBackNamingTheLock(t *testing.T) {
	// Arrange
	h := finishing(t)
	writeCheckout(t, h, deployCheckKey(h))
	h.outlived(mainCheckoutWait)

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if err != nil {
		t.Fatalf("FinishRemediation: %v", err)
	}
	if f := finishOf(t, h); f == nil || f.Step != deploystate.RemediationFixing || len(h.hooks.ran()) != 0 {
		t.Fatalf("finish %+v after %d landings, want it sent back with nothing run", f, len(h.hooks.ran()))
	}
	record, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "error", Operation: opRemediationFinish, Message: stepFailedRecord})
	if !ok || record.Context[dlog.KeyWorkspaceID] != "ws-fixer" || !strings.Contains(record.Context["error"].(string), h.o.mainCheckoutLock(deployCheckKey(h))) {
		t.Fatalf("record %+v (found %v), want the ERROR naming the finish and the lock", record, ok)
	}
}
