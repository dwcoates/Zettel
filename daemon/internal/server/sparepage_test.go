package server

import (
	"context"
	"errors"
	"testing"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
)

func TestASparePageIsAdmittedOnlyWhileMemoryIsNotShort(t *testing.T) {
	tests := []struct {
		name      string
		level     int
		wantShort int32
	}{
		{name: "normal", level: 1},
		{name: "warning", level: 2, wantShort: 2},
		{name: "critical", level: 4, wantShort: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.HostMemory.level = tt.level

			// Act
			resp, err := h.Client.AdmitSparePage(context.Background(), connect.NewRequest(&zettelv1.AdmitSparePageRequest{}))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if (resp.Msg.GetAdmitted() != nil) != (tt.wantShort == 0) || resp.Msg.GetMemoryShort().GetPressureLevel() != tt.wantShort {
				t.Fatalf("answer = %v, want short %d", resp.Msg, tt.wantShort)
			}
		})
	}
}

func TestAnUnreadableMemoryPressureFailsTheSparePagesAdmission(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	h := newHarness(t, func(deps *Deps) { deps.Log = &fakeSurfaces{global: log, workspace: dlog.NewTestLogger()} })
	h.HostMemory.err = errors.New("sysctl refused")

	// Act
	_, err := h.Client.AdmitSparePage(context.Background(), connect.NewRequest(&zettelv1.AdmitSparePageRequest{}))

	// Assert
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("err = %v, want Internal", err)
	}
	if _, logged := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "AdmitSparePage"}); !logged {
		t.Fatalf("records = %+v, want the failed read at ERROR", log.Records())
	}
}

func TestASparePagesStreamIsCountedApartWhileItStands(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), openBound)
	defer cancel()
	stream, err := h.Client.WatchPage(ctx, connect.NewRequest(&zettelv1.WatchPageRequest{
		Page: "spare-1", Document: &zettelv1.WatchPageRequest_SparePage{SparePage: &zettelv1.SparePageDocument{}},
	}))
	if err != nil {
		t.Fatalf("open the spare page's stream: %v", err)
	}
	if !stream.Receive() || stream.Msg().GetAttached() == nil {
		t.Fatalf("the spare page's stream did not attach: %v", stream.Err())
	}
	if spares, held := h.HeldPages.Spares(), h.HeldPages.Snapshot(); spares != 1 || len(held) != 0 {
		t.Fatalf("spares = %d, held pages = %v; want one spare and no page held", spares, held)
	}

	// Act: the stream's end, whose handler lets go of the spare first.
	h.Server.(*server).EndPageStreams()
	if _, err := pageFramesToEnd(stream); err != nil {
		t.Fatalf("read the spare page's stream to its end: %v", err)
	}

	// Assert
	if spares := h.HeldPages.Spares(); spares != 0 {
		t.Fatalf("spares = %d once the stream ended, want none", spares)
	}
}
