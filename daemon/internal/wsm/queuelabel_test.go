package wsm

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

var labelledAt = time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)

// queueLabelOf reads workspace ID's label.
func queueLabelOf(t *testing.T, db DB, id WorkspaceID) *QueueLabel {
	t.Helper()
	ws, err := db.Workspace(context.Background(), id)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	return ws.QueueLabel
}

// sameLabel reports whether A and B are one label.
func sameLabel(a, b *QueueLabel) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Word == b.Word && a.Since.Equal(b.Since)
}

func TestSetQueueLabelRecordsTheLastLabelGiven(t *testing.T) {
	tested, fixing := &QueueLabel{Word: "testing", Since: labelledAt}, &QueueLabel{Word: "fixing tests", Since: labelledAt.Add(time.Minute)}
	tests := []struct {
		name   string
		writes []*QueueLabel
		want   *QueueLabel
	}{
		{name: "a workspace never given one holds none"},
		{name: "a label is recorded with its instant", writes: []*QueueLabel{tested}, want: tested},
		{name: "a new label replaces it", writes: []*QueueLabel{tested, fixing}, want: fixing},
		{name: "a cleared label is gone", writes: []*QueueLabel{tested, nil}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws := testWorkspace(t, s)

			// Act
			for _, label := range tt.writes {
				if err := s.SetQueueLabel(context.Background(), ws.ID, label); err != nil {
					t.Fatalf("SetQueueLabel(%+v): %v", label, err)
				}
			}

			// Assert
			if got := queueLabelOf(t, s, ws.ID); !sameLabel(got, tt.want) {
				t.Fatalf("label = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestSetQueueLabelRefuses(t *testing.T) {
	tests := []struct {
		name   string
		absent bool
		label  *QueueLabel
		want   error
	}{
		{name: "an unknown workspace", absent: true, label: &QueueLabel{Word: "testing", Since: labelledAt}, want: ErrNotFound},
		{name: "a label with no word", label: &QueueLabel{Since: labelledAt}, want: ErrIncompleteQueueLabel},
		{name: "a label with no instant", label: &QueueLabel{Word: "testing"}, want: ErrIncompleteQueueLabel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			id := testWorkspace(t, s).ID
			if tt.absent {
				id = "absent"
			}

			// Act
			err := s.SetQueueLabel(context.Background(), id, tt.label)

			// Assert
			if !errors.Is(err, tt.want) {
				t.Fatalf("SetQueueLabel = %v, want %v", err, tt.want)
			}
			if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Operation: "daemon.wsm.set_queue_label"}); !ok {
				t.Fatalf("the refusal was not recorded: %v", log.Records())
			}
		})
	}
}

func TestAQueueLabelOnAReadOnlyHandleIsWrittenAtThePromotion(t *testing.T) {
	// Arrange: a joining successor's handle, asked for two labels.
	ctx := context.Background()
	ro, id, log := readOnlyWithWorkspace(t)
	want := &QueueLabel{Word: "fixing tests", Since: labelledAt}
	for _, label := range []*QueueLabel{{Word: "testing", Since: labelledAt}, want} {
		if err := ro.SetQueueLabel(ctx, id, label); err != nil {
			t.Fatalf("SetQueueLabel on a read-only handle = %v, want it held", err)
		}
	}

	// Act
	if err := ro.Promote(ctx); err != nil {
		t.Fatalf("Promote: %v", err)
	}

	// Assert
	if got := queueLabelOf(t, ro, id); !sameLabel(got, want) {
		t.Fatalf("label after the promotion = %+v, want the latest held %+v", got, want)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error"}); ok {
		t.Fatalf("a held label recorded an error: %v", log.Records())
	}
}

func TestAHalfWrittenQueueLabelDoesNotDecode(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if err := s.setWorkspaceColumns(context.Background(), "test", ws.ID, dlog.Context{}, workspaceColumn{name: "queue_label", value: "testing"}); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := s.Workspace(context.Background(), ws.ID)

	// Assert
	var decode *DecodeError
	if !errors.As(err, &decode) || decode.Field != "queue_label" {
		t.Fatalf("Workspace = %v, want the label refused", err)
	}
}
