package merge

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/dlog"
)

func TestHoldTargetForSyncIsGrantedOnlyWithNoMergeInFlight(t *testing.T) {
	tests := []struct {
		name     string
		arrange  func(t *testing.T, h *harness)
		wantHeld bool
	}{
		{name: "an empty queue", arrange: func(*testing.T, *harness) {}, wantHeld: true},
		{name: "a merge in line", arrange: func(t *testing.T, h *harness) { enqueue(t, h) }},
		{name: "a merge running", arrange: func(t *testing.T, h *harness) { h.o.running[h.repoKey()] = &run{repo: h.repoKey()} }},
		{name: "another sync holding it", arrange: func(t *testing.T, h *harness) {
			if _, held, err := h.o.HoldTargetForSync(context.Background(), h.targetD); err != nil || !held {
				t.Fatalf("the first hold = %v, %v; want held", held, err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			tt.arrange(t, h)

			// Act.
			release, held, err := h.o.HoldTargetForSync(context.Background(), h.targetD)

			// Assert.
			if err != nil || held != tt.wantHeld || (release != nil) != tt.wantHeld {
				t.Fatalf("HoldTargetForSync = %v, %v; want held %v", held, err, tt.wantHeld)
			}
		})
	}
}

func TestAMergeWaitsOutASyncAndIsAdmittedOnItsRelease(t *testing.T) {
	// Arrange: a sync holds the target, then a merge is put in line.
	h := newHarness(t)
	release, held, err := h.o.HoldTargetForSync(context.Background(), h.targetD)
	if err != nil || !held {
		t.Fatalf("HoldTargetForSync = %v, %v", held, err)
	}
	enqueue(t, h)

	// Act.
	_, _, admittedHeld, errHeld := h.o.admitFront(context.Background(), h.repoKey())
	written := checkoutHeld(t, h, h.repoKey())
	release()
	_, _, admittedFree, errFree := h.o.admitFront(context.Background(), h.repoKey())

	// Assert.
	if !written || checkoutHeld(t, h, h.repoKey()) {
		t.Fatalf("the main checkout's lock was held under the sync %v, want it held then and free after", written)
	}
	if errHeld != nil || admittedHeld {
		t.Fatalf("admitFront under the hold = %v, %v; want nothing admitted", admittedHeld, errHeld)
	}
	if errFree != nil || !admittedFree {
		t.Fatalf("admitFront after the release = %v, %v; want the merge admitted", admittedFree, errFree)
	}
}

func TestHoldTargetForSyncOfAnUnreadableRepositoryIsItsError(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.git.commonDirErr = errors.New("not a repository")

	// Act.
	_, held, err := h.o.HoldTargetForSync(context.Background(), h.targetD)

	// Assert.
	if err == nil || held {
		t.Fatalf("HoldTargetForSync = %v, %v; want the error and nothing held", held, err)
	}
	h.o.mu.Lock()
	defer h.o.mu.Unlock()
	if len(h.o.syncing) != 0 {
		t.Fatalf("syncing = %v, want nothing marked", h.o.syncing)
	}
}

func TestAMainSyncUnderAnotherWriterOfTheMainCheckout(t *testing.T) {
	const refusedRecord = "a landing is writing the main checkout; the main sync is refused"
	tests := []struct {
		name string
		// arrange stands the writer the sync finds, with nothing in the queue.
		arrange    func(t *testing.T) *harness
		wantErr    bool
		wantRecord bool
	}{
		{name: "a lead's landing refuses it", wantRecord: true, arrange: func(t *testing.T) *harness {
			h := finishing(t)
			h.git.mu.Lock()
			h.git.commonDirs[h.targetD] = string(deployCheckKey(h))
			h.git.mu.Unlock()
			entered, release := h.hooks.hold("feature", "")
			done := finishAsync(h)
			receiveWithin(t, entered, "the landing")
			t.Cleanup(func() { close(release); receiveWithin(t, done, "the finish") })
			return h
		}},
		{name: "a landing the last daemon left running refuses it", wantRecord: true, arrange: func(t *testing.T) *harness {
			h := newHarness(t)
			writeCheckout(t, h, h.repoKey())
			return h
		}},
		{name: "a lock that cannot be opened is its error", wantErr: true, arrange: func(t *testing.T) *harness {
			h := newHarness(t)
			breakCheckoutLock(t, h, h.repoKey())
			return h
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := tt.arrange(t)

			// Act.
			release, held, err := h.o.HoldTargetForSync(context.Background(), h.targetD)

			// Assert.
			if held || release != nil || (err != nil) != tt.wantErr {
				t.Fatalf("HoldTargetForSync = %v, %v; want nothing held, failed %v", held, err, tt.wantErr)
			}
			if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: "daemon.merge.sync_hold", Message: refusedRecord}); ok != tt.wantRecord {
				t.Fatalf("records = %v, want the refusal recorded %v", h.logs.Records(), tt.wantRecord)
			}
			h.o.mu.Lock()
			defer h.o.mu.Unlock()
			if len(h.o.syncing) != 0 {
				t.Fatalf("syncing = %v, want nothing marked", h.o.syncing)
			}
		})
	}
}
