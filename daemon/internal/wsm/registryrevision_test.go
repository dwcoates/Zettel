package wsm

import (
	"context"
	"errors"
	"testing"
	"time"
)

// peerOf opens another daemon's handle on S's file.
func peerOf(t *testing.T, s *store) *store {
	t.Helper()
	handle, err := Open(context.Background(), s.path, WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("Open the peer handle: %v", err)
	}
	t.Cleanup(func() { handle.Close() })
	return handle.(*store)
}

func registryStamp(t *testing.T, s *store) RegistryStamp {
	t.Helper()
	stamp, err := s.RegistryStamp(context.Background())
	if err != nil {
		t.Fatalf("RegistryStamp: %v", err)
	}
	return stamp
}

func TestTheRegistrysStampMovesByWhoWroteWhat(t *testing.T) {
	high := Priority(1)
	registry := func(t *testing.T, s *store, ws WorkspaceID) {
		if err := s.SetPriority(context.Background(), ws, &high); err != nil {
			t.Fatalf("SetPriority: %v", err)
		}
	}
	elsewhere := func(t *testing.T, s *store, _ WorkspaceID) {
		if err := s.PutFeedTextScale(context.Background(), 1.5); err != nil {
			t.Fatalf("PutFeedTextScale: %v", err)
		}
	}
	tests := []struct {
		name         string
		write        func(t *testing.T, s *store, ws WorkspaceID)
		byPeer       bool
		wantRevision bool
		wantOthers   bool
	}{
		{name: "this handle's registry write", write: registry, wantRevision: true},
		{name: "another handle's registry write", write: registry, byPeer: true, wantRevision: true, wantOthers: true},
		{name: "this handle's write elsewhere", write: elsewhere},
		{name: "another handle's write elsewhere", write: elsewhere, byPeer: true, wantOthers: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := fileStore(t)
			peer := peerOf(t, s)
			ws := testLinkedWorkspace(t, s)
			before := registryStamp(t, s)
			writer := s
			if tt.byPeer {
				writer = peer
			}

			// Act
			tt.write(t, writer, ws.ID)

			// Assert
			after := registryStamp(t, s)
			if moved := after.Revision != before.Revision; moved != tt.wantRevision {
				t.Errorf("revision %d -> %d, want it moved: %v", before.Revision, after.Revision, tt.wantRevision)
			}
			if moved := after.Others != before.Others; moved != tt.wantOthers {
				t.Errorf("the others' mark %+v -> %+v, want it moved: %v", before.Others, after.Others, tt.wantOthers)
			}
		})
	}
}

// TestEveryFieldOfAWorkspaceMovesTheRevision goes over the columns the table
// has, whatever they are, so one added later is covered with nothing added.
func TestEveryFieldOfAWorkspaceMovesTheRevision(t *testing.T) {
	s, _ := fileStore(t)
	ws := testLinkedWorkspace(t, s)
	columns, err := columnsOf(context.Background(), s.db(), "workspaces")
	if err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("the workspaces table answered no column")
	}
	for _, column := range columns {
		t.Run(column, func(t *testing.T) {
			// Arrange
			before := registryStamp(t, s).Revision

			// Act
			corrupt(t, s, `UPDATE workspaces SET "`+column+`" = "`+column+`" WHERE id = ?`, ws.ID)

			// Assert
			if after := registryStamp(t, s).Revision; after <= before {
				t.Fatalf("revision %d -> %d across a write of %s, want it moved on", before, after, column)
			}
		})
	}
}

func TestARowsWholeLifeMovesTheRevision(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	steps := []struct{ name, statement string }{
		{name: "insert", statement: `INSERT INTO tasks (id, title, done, created_at) VALUES ('t', 'a task', 0, 1)`},
		{name: "update", statement: `UPDATE tasks SET done = 1 WHERE id = 't'`},
		{name: "delete", statement: `DELETE FROM tasks WHERE id = 't'`},
	}
	for _, step := range steps {
		before := registryStamp(t, s).Revision

		// Act
		corrupt(t, s, step.statement)

		// Assert
		if after := registryStamp(t, s).Revision; after != before+1 {
			t.Errorf("%s: revision %d -> %d, want one move", step.name, before, after)
		}
	}
}

// TestABatchWriteMovesTheRevision: the registry reads each batch's mediator, so
// another daemon's choice of a batch must reach this one's roster.
func TestABatchWriteMovesTheRevision(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	peer := peerOf(t, s)
	before := registryStamp(t, s)

	// Act
	if _, err := peer.UpdateQueueBatching(context.Background(), "/repo/.git", time.Unix(1, 0), func(b *QueueBatching) error {
		b.Enabled = true
		return nil
	}); err != nil {
		t.Fatalf("UpdateQueueBatching: %v", err)
	}

	// Assert
	if after := registryStamp(t, s); after.Revision <= before.Revision {
		t.Fatalf("revision %d -> %d across another daemon's batch write, want it moved on", before.Revision, after.Revision)
	}
}

func TestARolledBackWriteLeavesTheRevision(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	before := registryStamp(t, s).Revision
	tx, err := s.db().BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO tasks (id, title, done, created_at) VALUES ('t', 'a task', 0, 1)`); err != nil {
		t.Fatalf("insert: %v", err)
	}

	// Act
	if err := tx.Rollback(); err != nil {
		t.Fatalf("roll back: %v", err)
	}

	// Assert
	if after := registryStamp(t, s).Revision; after != before {
		t.Fatalf("revision %d -> %d across a rolled back write, want it unmoved", before, after)
	}
}

// TestAPromotionMovesTheOthersMark: the promoted connection counts its peers'
// commits from its own start, so its number may equal the old connection's
// though a peer committed between.
func TestAPromotionMovesTheOthersMark(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	handle, err := OpenJoining(context.Background(), s.path, WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("OpenJoining: %v", err)
	}
	t.Cleanup(func() { handle.Close() })
	joining := handle.(*store)
	before := registryStamp(t, joining)

	// Act
	if err := joining.Promote(context.Background()); err != nil {
		t.Fatalf("Promote: %v", err)
	}

	// Assert
	if after := registryStamp(t, joining); after.Others == before.Others {
		t.Fatalf("the others' mark stayed %+v across a promotion, want another", before.Others)
	}
}

func TestAnArrangementCarriesTheRevisionItWasReadAt(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	testLinkedWorkspace(t, s)

	// Act
	arrangement, err := s.ReadArrangement(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("ReadArrangement: %v", err)
	}
	if want := registryStamp(t, s).Revision; arrangement.Revision != want || want == 0 {
		t.Fatalf("arrangement revision = %d, want the file's %d, past zero", arrangement.Revision, want)
	}
}

func TestTheReadsOfOneReadSeeOneState(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	peer := peerOf(t, s)
	ctx := context.Background()
	var before, during Arrangement
	var tasks []Task

	// Act: another daemon commits between two reads of the one.
	err := s.InOneRead(ctx, func(ctx context.Context) (err error) {
		if before, err = s.ReadArrangement(ctx); err != nil {
			return err
		}
		if _, err := peer.CreateTask(context.Background(), "a task"); err != nil {
			return err
		}
		if tasks, err = s.Tasks(ctx); err != nil {
			return err
		}
		during, err = s.ReadArrangement(ctx)
		return err
	})

	// Assert
	if err != nil {
		t.Fatalf("InOneRead: %v", err)
	}
	if len(tasks) != 0 || during.Revision != before.Revision {
		t.Fatalf("the read saw %d tasks at revision %d, want none at the %d it began at", len(tasks), during.Revision, before.Revision)
	}
	if after, err := s.Tasks(ctx); err != nil || len(after) != 1 {
		t.Fatalf("Tasks after it = (%v, %v), want the task", after, err)
	}
}

func TestInOneReadAnswersWhatFailed(t *testing.T) {
	errInside := errors.New("scripted failure")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		want    error
		wantRan bool
		// wantRecords counts its own records: a read inside it made its own.
		wantRecords int
	}{
		{name: "a read inside it", ctx: context.Background(), want: errInside, wantRan: true},
		{name: "its own start", ctx: cancelled, want: context.Canceled, wantRecords: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			ran := false

			// Act
			err := s.InOneRead(tt.ctx, func(context.Context) error { ran = true; return errInside })

			// Assert
			if !errors.Is(err, tt.want) || ran != tt.wantRan {
				t.Fatalf("InOneRead = %v (its reads ran: %v), want %v (%v)", err, ran, tt.want, tt.wantRan)
			}
			records := 0
			for _, r := range log.Records() {
				if r.Operation == "daemon.wsm.in_one_read" {
					records++
				}
			}
			if records != tt.wantRecords {
				t.Fatalf("it wrote %d records of its own, want %d: %v", records, tt.wantRecords, log.Records())
			}
		})
	}
}

func TestAMissingRevisionFailsEveryReadOfIt(t *testing.T) {
	reads := []struct {
		name string
		read func(s *store) error
		op   string
	}{
		{name: "the stamp", op: "daemon.wsm.registry_stamp", read: func(s *store) error {
			_, err := s.RegistryStamp(context.Background())
			return err
		}},
		{name: "the arrangement", op: "daemon.wsm.read_arrangement", read: func(s *store) error {
			_, err := s.ReadArrangement(context.Background())
			return err
		}},
	}
	for _, tt := range reads {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := fileStore(t)
			corrupt(t, s, `DELETE FROM registry_revision`)

			// Act
			err := tt.read(s)

			// Assert
			if err == nil {
				t.Fatal("the read answered a file that holds no revision")
			}
			recorded := false
			for _, r := range log.Records() {
				recorded = recorded || r.Operation == tt.op && r.Level == "error"
			}
			if !recorded {
				t.Fatalf("no error record of %s", tt.op)
			}
		})
	}
}

func TestACancelledStampReadIsItsCallersEnd(t *testing.T) {
	// Arrange
	s, _ := fileStore(t)
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()

	// Act
	_, err := s.RegistryStamp(ctx)

	// Assert
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RegistryStamp = %v, want the context's end", err)
	}
}
