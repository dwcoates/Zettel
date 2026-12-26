// restart_test.go — SUBJECT 12: what survives a restart, and what must not.
//
// The database survives; the process's memory does not, and the token registry
// lives in memory ON PURPOSE. That split is the contract: a caller that comes
// back after a store restart re-opens, and gets a page it can trust.
package integration

import (
	"syscall"
	"testing"
	"zettel/shim-store/internal/testclose"

	storev1 "zettel/proto/store/v1"
)

// TestPagesAndCursorsSurviveASigtermRestart.
func TestPagesAndCursorsSurviveASigtermRestart(t *testing.T) {
	// Arrange.
	store := startStore(t, storeOptions{})
	ctx, cancel := callContext(t)
	defer cancel()
	cli := store.client()
	sidecar := fileProducer(cli)
	shim := streamProducer(cli)
	cursor := cursorState("16777232:424242", "/transcripts/live.jsonl", 65536, []byte("tail"))
	sidecar.writeWithCursor(ctx, t, cursor,
		sidecar.agentEntry("w-restart-1", "u-restart-1", frameLine(agentID("main"), responseFrame("main", "act-1", "L1"))),
	)
	shim.write(ctx, t,
		shim.agentEntry("w-restart-2", "u-restart-2", frameLine(agentID("main"), responseFrame("main", "act-2", "L2"))),
	)

	// Act: a real SIGTERM mid-session, then a new process on the same database.
	store.signal(syscall.SIGTERM)
	if err := store.awaitExit(); err != nil {
		t.Fatalf("SIGTERM was not an orderly exit: %v", err)
	}
	store.restart()

	// Assert.
	after, cancelAfter := callContext(t)
	defer cancelAfter()
	revived := store.client()

	page := openSession(after, t, revived, "main", nil)
	assertTexts(t, "the book after a restart", pageTexts(page.GetPage()), []string{"L2", "L1"})

	got := sidecarCursors(after, t, revived, nil)
	if len(got) != 1 || got[0].GetOffset() != cursor.GetOffset() {
		t.Fatalf("the cursor did not survive the restart: %v", got)
	}
	store.assertNoErrorRecords()
}

// TestReopeningAfterARestartRecoversTheTail: the whole point of tokens dying
// is that the recovery is the ordinary re-open, and it works.
func TestReopeningAfterARestartRecoversTheTail(t *testing.T) {
	// Arrange.
	store := startStore(t, storeOptions{})
	ctx, cancel := callContext(t)
	defer cancel()
	shim := streamProducer(store.client())
	shim.write(ctx, t,
		shim.agentEntry("w-reopen-1", "u-reopen-1", frameLine(agentID("main"), responseFrame("main", "act-1", "L1"))),
	)
	before := openSession(ctx, t, store.client(), "main", nil)
	highWater := &storev1.StoreItemPointer{Value: pagePointers(before.GetPage())[0]}

	// Act.
	store.restart()
	after, cancelAfter := callContext(t)
	defer cancelAfter()
	revived := store.client()
	reopened := openSession(after, t, revived, "main", highWater)
	stream := watchStream(after, t, revived, reopened.GetWatch())
	defer testclose.OrFail(t, stream)

	revivedShim := streamProducer(revived)
	revivedShim.write(after, t,
		revivedShim.agentEntry("w-reopen-2", "u-reopen-2", frameLine(agentID("main"), responseFrame("main", "act-2", "L2"))),
	)

	// Assert: nothing already held is repainted, and the tail resumes.
	assertTexts(t, "the catch-up page after a restart", pageTexts(reopened.GetPage()), nil)
	// AN EMPTY CATCH-UP PAGE IS `floor`, NOT `more`. The caller asked for what
	// it does not have yet and there is nothing, so the boundary says the walk
	// is over: the caller is current, and nothing older is owed below its mark.
	// `more` would hand it a continuation pointer to a page that can only ever
	// come back empty, which is a repaint loop dressed as pagination.
	assertPageFloor(t, reopened.GetPage())
	assertTexts(t, "the tail after a restart", receivedTexts(receiveLines(t, stream, 1)), []string{"L2"})
	store.assertNoErrorRecords()
}

// TestAWatchIsResumedByItsWriteMarkAcrossARestart: a pointer catch-up carries
// only what was first written after it, so a line updated or retired while no
// watch stood reaches the caller through the mark alone.
func TestAWatchIsResumedByItsWriteMarkAcrossARestart(t *testing.T) {
	tests := []struct {
		name string
		// live is written while the first watch stands, so the mark resumed by
		// is that frame's own; none leaves the open's.
		live []string
	}{
		{name: "by the open's own mark"},
		{name: "by the mark of the last frame served", live: []string{"L3"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange: an old line, a notification taken for a prompt, and a
			// newer line, all held by the caller.
			store := startStore(t, storeOptions{})
			ctx, cancel := callContext(t)
			defer cancel()
			cli := store.client()
			shim := streamProducer(cli)
			shim.write(ctx, t,
				shim.agentEntry("w-mark-1", "u-mark-1", frameLine(agentID("main"), responseFrame("main", "act-1", "L1"))),
			)
			sidecar := fileProducer(cli)
			sidecar.writeWithCursor(ctx, t, cursorState("12:34", "/t/a.jsonl", 100, nil),
				sidecar.agentEntry("w-notify", "prompt:u-notify",
					promptLine(agentID("main"), promptFact("u-notify", "main", "<task-notification>"))))
			shim.write(ctx, t,
				shim.agentEntry("w-mark-2", "u-mark-2", frameLine(agentID("main"), responseFrame("main", "act-2", "L2"))),
			)
			opened := openSession(ctx, t, cli, "main", nil)
			mark := opened.GetWrittenThrough()
			stream := watchStream(ctx, t, cli, opened.GetWatch())
			defer testclose.OrFail(t, stream)
			for _, text := range test.live {
				shim.write(ctx, t,
					shim.agentEntry("w-mark-"+text, "u-mark-"+text, frameLine(agentID("main"), responseFrame("main", "act-"+text, text))),
				)
				assertTexts(t, "the live tail", receivedTexts(receiveLines(t, stream, 1)), []string{text})
				mark = stream.Msg().GetWrittenThrough()
			}
			store.restart()
			after, cancelAfter := callContext(t)
			defer cancelAfter()
			revived := store.client()
			revivedShim := streamProducer(revived)
			revivedShim.write(after, t,
				revivedShim.agentEntry("w-mark-1b", "u-mark-1", frameLine(agentID("main"), responseFrame("main", "act-1", "L1 settled"))),
			)
			writeHealBatch(after, t, fileProducer(revived), 200, "prompt:u-notify")

			// Act.
			resumed := openSessionWith(after, t, revived, &storev1.OpenAgentSessionRequest{
				Agent:   agentID("main"),
				Opening: &storev1.OpenAgentSessionRequest_WrittenThrough{WrittenThrough: mark},
			})
			tail := watchStream(after, t, revived, resumed.GetWatch())
			defer testclose.OrFail(t, tail)
			got := receiveLines(t, tail, 2)

			// Assert: the page is empty, and the watch carries both in the
			// book's own order, the last of them stating how far it has come.
			assertTexts(t, "the resumed page", pageTexts(resumed.GetPage()), nil)
			assertTexts(t, "the resumed tail", receivedTexts(got), []string{"L1 settled", "prompt:<task-notification>"})
			if got[0].retired || !got[1].retired {
				t.Errorf("retired = %v, %v; want the notification alone retired", got[0].retired, got[1].retired)
			}
			if tail.Msg().GetWrittenThrough().GetValue() == "" {
				t.Error("the last line of the replay states no write mark")
			}
			store.assertNoErrorRecords()
		})
	}
}
