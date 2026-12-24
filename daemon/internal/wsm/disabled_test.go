package wsm

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestSetDisabledIsReadBackWithItsFirstInstant(t *testing.T) {
	first, again := time.Unix(100, 0), time.Unix(200, 0)
	tests := []struct {
		name string
		act  func(s *store, id WorkspaceID) error
		want *time.Time
	}{
		{name: "never disabled", act: func(*store, WorkspaceID) error { return nil }},
		{name: "disabled", want: &first, act: func(s *store, id WorkspaceID) error {
			return s.SetDisabled(context.Background(), id, true, first)
		}},
		{name: "disabled twice keeps the first instant", want: &first, act: func(s *store, id WorkspaceID) error {
			return errors.Join(s.SetDisabled(context.Background(), id, true, first), s.SetDisabled(context.Background(), id, true, again))
		}},
		{name: "enabled again", act: func(s *store, id WorkspaceID) error {
			return errors.Join(s.SetDisabled(context.Background(), id, true, first), s.SetDisabled(context.Background(), id, false, again))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws := testWorkspaceNamed(t, s, "one")

			// Act
			err := tt.act(s, ws.ID)

			// Assert
			got, readErr := s.Workspace(context.Background(), ws.ID)
			if err != nil || readErr != nil {
				t.Fatalf("SetDisabled: %v; read: %v", err, readErr)
			}
			if got.Disabled() != (tt.want != nil) || (tt.want != nil && !got.DisabledAt.Equal(*tt.want)) {
				t.Fatalf("DisabledAt = %v, want %v", got.DisabledAt, tt.want)
			}
		})
	}
}

func TestSetDisabledRefusesAnUnknownWorkspace(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	err := s.SetDisabled(context.Background(), "nope", true, time.Unix(100, 0))

	// Assert
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestSetDisabledMovesTheMergeSlotsWithIt(t *testing.T) {
	tests := []struct {
		name        string
		enableAgain bool
		wantFirst   MergeSlot
		wantSecond  MergeSlot
	}{
		{name: "a disabled front waits and the merge behind it heads", wantFirst: MergeSlotWaiting, wantSecond: MergeSlotHead},
		{name: "an enabled front heads again", enableAgain: true, wantFirst: MergeSlotHead, wantSecond: MergeSlotWaiting},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			first, second, third := threeInLine(t, s, repo)

			// Act
			err := s.SetDisabled(context.Background(), first, true, instant)
			if tt.enableAgain {
				err = errors.Join(err, s.SetDisabled(context.Background(), first, false, instant))
			}

			// Assert
			if err != nil {
				t.Fatalf("SetDisabled: %v", err)
			}
			if got := queueOrder(t, s, repo); !slices.Equal(got, []WorkspaceID{first, second, third}) {
				t.Fatalf("queue = %v, want every merge at its place", got)
			}
			one, two := entryOfQueue(t, s, repo, first), entryOfQueue(t, s, repo, second)
			if one.Disabled == tt.enableAgain || one.Slot != tt.wantFirst || two.Disabled || two.Slot != tt.wantSecond {
				t.Fatalf("first = disabled %v, %s; second = disabled %v, %s; want %s and %s", one.Disabled, one.Slot, two.Disabled, two.Slot, tt.wantFirst, tt.wantSecond)
			}
		})
	}
}

func TestMergeSlotsOfPassesADisabledMergeOver(t *testing.T) {
	tests := []struct {
		name string
		rows []slotRow
		want []MergeSlot
	}{
		{
			name: "a waiting one never heads",
			rows: []slotRow{{state: MergeQueued, disabled: true}, {state: MergeQueued}},
			want: []MergeSlot{MergeSlotWaiting, MergeSlotHead},
		},
		{
			name: "an admitted one is still the head",
			rows: []slotRow{{state: MergeAdmitted, disabled: true}, {state: MergeQueued}},
			want: []MergeSlot{MergeSlotHead, MergeSlotWaiting},
		},
		{
			name: "one fixing tests gives the slot to the next",
			rows: []slotRow{{state: MergeRemediating, aside: MergeAsideTests, disabled: true}, {state: MergeRemediating, aside: MergeAsideTests}},
			want: []MergeSlot{MergeSlotAwaitingFixingTests, MergeSlotFixingTests},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := mergeSlotsOf(tt.rows)

			// Assert
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("mergeSlotsOf = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestSkipped(t *testing.T) {
	tests := []struct {
		name  string
		entry MergeQueueEntry
		want  bool
	}{
		{name: "waiting", entry: MergeQueueEntry{State: MergeQueued}},
		{name: "at its cold gate", entry: MergeQueueEntry{State: MergeQueued, ColdGated: true}, want: true},
		{name: "disabled and waiting", entry: MergeQueueEntry{State: MergeQueued, Disabled: true}, want: true},
		{name: "disabled and being worked on", entry: MergeQueueEntry{State: MergeAdmitted, Disabled: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.entry.Skipped()

			// Assert
			if got != tt.want {
				t.Fatalf("Skipped = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRequeueAdmittedMergeMarksOnlyAMergeAtItsColdGate(t *testing.T) {
	for _, coldGated := range []bool{true, false} {
		t.Run(fmt.Sprintf("cold gated %v", coldGated), func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			repo := RepoKey(t.TempDir())
			first, _, _ := threeInLine(t, s, repo)
			if err := s.AdmitMerge(context.Background(), repo, first); err != nil {
				t.Fatalf("AdmitMerge: %v", err)
			}

			// Act
			err := s.RequeueAdmittedMerge(context.Background(), repo, first, "", NewLeaseID(), coldGated)

			// Assert
			if entry := entryOfQueue(t, s, repo, first); err != nil || entry.State != MergeQueued || entry.ColdGated != coldGated {
				t.Fatalf("entry = %s, cold gated %v, err %v; want waiting, marked %v", entry.State, entry.ColdGated, err, coldGated)
			}
		})
	}
}
