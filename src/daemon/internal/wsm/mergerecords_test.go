package wsm

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"zettel/daemon/internal/mergerecord"
	"zettel/shared/dlog"
)

func TestAMergeRecordsHistoryReadsBackAsAppended(t *testing.T) {
	// Arrange
	db, ctx := openStoreAt(t, filepath.Join(t.TempDir(), "state.sqlite"), dlog.NewTestLogger()), context.Background()
	held := true
	want := mergerecord.History{
		{Seq: 1, AtMS: 10, Member: &mergerecord.Member{Workspace: "w", Dir: "/w", Name: "w", QueuedMS: 10}},
		{Seq: 2, AtMS: 10, Step: mergerecord.StepWaiting},
		{Seq: 3, AtMS: 20, Held: &held},
	}
	for _, event := range want {
		if err := db.AppendMergeRecordEvent(ctx, "m", event); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	got, err := db.MergeRecordHistory(ctx, "m")

	// Assert
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestASecondWriterOfOneNumberIsRefused(t *testing.T) {
	// Arrange
	db, ctx := openStoreAt(t, filepath.Join(t.TempDir(), "state.sqlite"), dlog.NewTestLogger()), context.Background()
	if err := db.AppendMergeRecordEvent(ctx, "m", mergerecord.Event{Seq: 1, AtMS: 1, Step: mergerecord.StepWaiting}); err != nil {
		t.Fatal(err)
	}

	// Act
	err := db.AppendMergeRecordEvent(ctx, "m", mergerecord.Event{Seq: 1, AtMS: 2, Step: mergerecord.StepRebasing})

	// Assert
	if err == nil {
		t.Fatal("the second append was taken")
	}
}

func TestOnlyARecordThatHasNotEndedIsLive(t *testing.T) {
	// Arrange
	db, ctx := openStoreAt(t, filepath.Join(t.TempDir(), "state.sqlite"), dlog.NewTestLogger()), context.Background()
	for _, append := range []struct {
		id    string
		event mergerecord.Event
	}{
		{"over", mergerecord.Event{Seq: 1, AtMS: 1, Step: mergerecord.StepWaiting}},
		{"over", mergerecord.Event{Seq: 2, AtMS: 2, End: mergerecord.ResultMerged}},
		{"standing", mergerecord.Event{Seq: 1, AtMS: 1, Step: mergerecord.StepWaiting}},
	} {
		if err := db.AppendMergeRecordEvent(ctx, append.id, append.event); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	got, err := db.LiveMergeRecords(ctx)

	// Assert
	if err != nil || !reflect.DeepEqual(got, []string{"standing"}) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestAnEventThatNamesNoRecordOrNumberIsRefused(t *testing.T) {
	cases := []struct {
		name string
		id   string
		seq  uint64
	}{
		{"no record", "", 1},
		{"no number", "m", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Arrange
			db, ctx := openStoreAt(t, filepath.Join(t.TempDir(), "state.sqlite"), dlog.NewTestLogger()), context.Background()

			// Act
			err := db.AppendMergeRecordEvent(ctx, c.id, mergerecord.Event{Seq: c.seq, AtMS: 1, Step: mergerecord.StepWaiting})

			// Assert
			if err == nil {
				t.Fatal("taken")
			}
		})
	}
}
