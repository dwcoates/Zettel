package main

// replay_test.go: what is read AGAIN. A refused batch, a restart, a line half
// written when a poll ended, and a boundary held for its summary all put the
// same bytes before the converter twice, and the store must end as if they had
// been read once.

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/convert"
)

const replaySession = "5e55104e-0002-4000-8000-000000000002"

func TestARefusedBatchIsOfferedAgainUnchanged(t *testing.T) {
	tests := []struct {
		name    string
		recover func(t *testing.T, h *harness)
	}{
		{name: "by the cycle that recovers", recover: func(t *testing.T, h *harness) {
			h.advance(recoverBackoffMax)
			h.sc.attemptDue()
			h.readAll()
		}},
		{name: "by the sidecar's successor", recover: func(t *testing.T, h *harness) {
			h.restart(t)
			h.begin(t)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a store that refuses the captured session's one batch.
			store := &fakeStore{writeFail: "the store refused this batch"}
			h := newHarness(t, store)
			h.transcript(t, replaySession, linesOf(t, h.capturedRecords(t, replaySession)...)...)
			beginOrFail(t, h)
			h.readAll()
			if len(store.writes) != 1 || len(store.writes[0].GetEntries()) == 0 {
				t.Fatalf("batches offered = %d, want the one refused batch of entries", len(store.writes))
			}
			store.writeFail = ""

			// Act.
			tc.recover(t, h)

			// Assert: entry for entry and write id for write id.
			if len(store.accepted()) != 1 {
				t.Fatalf("batches accepted = %d, want the refused one offered again", len(store.accepted()))
			}
			if !proto.Equal(store.accepted()[0], store.writes[0]) {
				t.Errorf("the batch offered again differs from the refused one:\nrefused %v\nagain   %v", store.writes[0], store.accepted()[0])
			}
		})
	}
}

// A restart re-reads the turn it cut from that turn's own prompt, so the
// result's join to its call is warm again, and every row it re-reads goes out
// under the write id it first had.
func TestARestartReplaysTheTurnItCutFromItsPrompt(t *testing.T) {
	// Arrange: the turn is cut between a Bash call and that call's result. The
	// call is the capture's second, because its first launched a background run,
	// whose receipt settles nothing.
	h := newHarness(t, &fakeStore{})
	captured := h.capturedRecords(t, replaySession)
	// The capture's prompt was sent through the SDK, which this plane withholds;
	// one typed in a terminal is a row, so the replay of the row is visible.
	captured[capturedPromptLine] = captured[capturedPromptLine].with(map[string]any{"entrypoint": "cli"})
	path := h.transcript(t, replaySession, linesOf(t, captured[:capturedBash2Line+1]...)...)
	h.begin(t)
	turn := h.store.entries()
	turn = turn[promptEntry(t, turn):]

	// Act.
	h.growRecords(t, path, captured[capturedBash2Line+1:capturedResult2Line+1]...)
	h.restart(t)
	h.store.writes = nil
	h.begin(t)

	// Assert.
	replayed := h.store.entries()
	if len(replayed) <= len(turn) {
		t.Fatalf("the restart wrote %d entries, want the turn's %d and its result; it wrote %v", len(replayed), len(turn), upsertKeys(replayed))
	}
	for i, first := range turn {
		if again := replayed[i]; again.GetUpsertKey() != first.GetUpsertKey() || again.GetWriteId() != first.GetWriteId() {
			t.Errorf("replayed entry %d is %s under %s, want the turn's %s under %s", i,
				again.GetUpsertKey(), again.GetWriteId(), first.GetUpsertKey(), first.GetWriteId())
		}
	}
	calls := entriesKeyed(replayed, "activity:"+capturedBash2)
	if len(calls) != 2 {
		t.Fatalf("the cut call was written %d times after the restart, want its start and its result: %v", len(calls), upsertKeys(replayed))
	}
	if settled := mockActivityOf(calls[len(calls)-1].GetAgentUpdate().GetServeableFrame()); settled.GetBash() == nil {
		t.Errorf("the settled call lost its Bash item: %v", settled)
	}
}

// promptEntry is the index of the entries' one user prompt.
func promptEntry(t *testing.T, entries []*storev1.StoreEntry) int {
	t.Helper()
	at := slices.IndexFunc(entries, func(e *storev1.StoreEntry) bool {
		return e.GetAgentUpdate().GetServeableFrame().GetAgentItem().GetAgentPrompt() != nil
	})
	if at < 0 {
		t.Fatalf("no user prompt was written: %v", upsertKeys(entries))
	}
	return at
}

func TestResidueReadAgainAfterARestartIsTheSameResidue(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.transcript(t, replaySession, linesOf(t, h.capturedRecords(t, replaySession)...)...)
	h.begin(t)
	firstRows := upsertKeys(h.store.entries())
	firstShapes := h.store.shapeHashes()
	firstResidue := h.residueWriteIDs(t)

	// Act.
	h.restart(t)
	h.store.writes, h.store.shapes = nil, nil
	h.begin(t)

	// Assert.
	againResidue := h.residueWriteIDs(t)
	if len(againResidue) == 0 || len(h.store.shapeHashes()) == 0 {
		t.Fatal("the restart re-read no residue, so this proves nothing")
	}
	for id := range againResidue {
		if !firstResidue[id] {
			t.Errorf("the re-read residue was minted a new write id %s", id)
		}
	}
	for _, hash := range h.store.shapeHashes() {
		if !slices.Contains(firstShapes, hash) {
			t.Errorf("the re-read residue has a new shape %s, want one of %v", hash, firstShapes)
		}
	}
	for _, key := range upsertKeys(h.store.entries()) {
		if !slices.Contains(firstRows, key) {
			t.Errorf("the re-read wrote a new row %s", key)
		}
	}
}

// residueWriteIDs answers the write id of every residue record in the log.
func (h *harness) residueWriteIDs(t *testing.T) map[string]bool {
	t.Helper()
	ids := map[string]bool{}
	for _, r := range h.ops(t, "residue") {
		ids[ctxString(t, r, "write_id")] = true
	}
	return ids
}

// shapeHashes answers the identity of every shape observation sent, in order.
func (f *fakeStore) shapeHashes() []string {
	var out []string
	for _, shapes := range f.shapes {
		for _, shape := range shapes {
			out = append(out, shape.GetShapeHash())
		}
	}
	return out
}

func TestALineWrittenInThreePartsIsConvertedOnceAndWhole(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	line := h.capturedRecords(t, replaySession)[capturedThinkingLine].line(t) + "\n"
	third := len(line) / 3
	path := h.transcript(t, replaySession)
	h.write(t, path, line[:third])

	// Act + Assert: a part is read and nothing is made of it.
	h.begin(t)
	h.grow(t, path, line[third:2*third])
	h.readAll()
	if cursors := h.store.cursorsFor(path); len(cursors) != 2 || cursors[1].GetOffset() != int64(2*third) {
		t.Fatalf("cursors after two parts = %v, want one at the end of each", cursors)
	}
	if keys := upsertKeys(h.store.entries()); len(keys) != 0 {
		t.Fatalf("part of a line was converted: %v", keys)
	}

	// Act + Assert: the last part completes it.
	h.grow(t, path, line[2*third:])
	h.readAll()
	if got := entriesKeyed(h.store.entries(), "activity:"+capturedThinking1); len(got) != 1 {
		t.Errorf("the whole line was converted %d times, want once: %v", len(got), upsertKeys(h.store.entries()))
	}
	if kinds := h.store.shapeKinds(); slices.Contains(kinds, "unparsed") {
		t.Errorf("part of a line was withheld as unparsed: %v", kinds)
	}
}

func TestACarryTheStoreHoldsIsJoinedToTheRestOfItsLine(t *testing.T) {
	// Arrange: the predecessor stopped with half a line read.
	h := newHarness(t, &fakeStore{})
	line := h.capturedRecords(t, replaySession)[capturedThinkingLine].line(t)
	path := h.transcript(t, replaySession, line)
	half := line[:len(line)/2]
	h.store.cursors = []*storev1.CursorState{{
		FileId: identityOf(t, path), Path: path, Offset: int64(len(half)), Carry: []byte(half), Conversion: currentConversion(),
	}}

	// Act.
	h.begin(t)

	// Assert.
	if got := entriesKeyed(h.store.entries(), "activity:"+capturedThinking1); len(got) != 1 {
		t.Errorf("the line was converted %d times, want once: %v", len(got), upsertKeys(h.store.entries()))
	}
	if kinds := h.store.shapeKinds(); slices.Contains(kinds, "unparsed") {
		t.Errorf("the carry was not joined to the bytes read: %v", kinds)
	}
}

// A keep-alive's prompt says what its reply is, and the reply names the prompt
// only through its parents. A restart between the two must not lose that: the
// cursor states where the keep-alive's lines are, and the next process is told
// of the ones it resumes past.
func TestAKeepalivesReplyReadAfterARestartIsNotStored(t *testing.T) {
	const (
		prompt    = "f5f5f5f5-0000-4000-8000-000000000001"
		requestID = "f5f5f5f5-0000-4000-8000-0000000000aa"
	)
	tests := []struct {
		name string
		// interleaved is the turn written between the keep-alive and its reply.
		interleaved func(t *testing.T, captured []vendorRecord) []vendorRecord
		// stored is every call the store holds in the end.
		stored []string
		// resumesPast says the next process starts after the keep-alive's prompt,
		// so it has only the cursor's word for it.
		resumesPast bool
	}{
		{
			name:        "with nothing between them",
			interleaved: func(*testing.T, []vendorRecord) []vendorRecord { return nil },
		},
		{
			name: "with a real prompt between them, whose own work is stored",
			interleaved: func(t *testing.T, captured []vendorRecord) []vendorRecord {
				return chainedRecords(
					captured[capturedPromptLine].block(t, "text", map[string]any{"text": "the real question"}).
						with(map[string]any{"uuid": prompt, "promptId": requestID}),
					captured[capturedThinking2Line], captured[capturedBash2Line])
			},
			stored: []string{capturedBash2}, resumesPast: true,
		},
		{
			name: "with a task's notification between them",
			interleaved: func(t *testing.T, captured []vendorRecord) []vendorRecord {
				return []vendorRecord{captured[capturedPromptLine].
					block(t, "text", map[string]any{"text": "<task-notification>a background task finished</task-notification>"}).
					with(map[string]any{
						"uuid": prompt, "promptId": requestID, "parentUuid": captured[capturedPromptLine]["uuid"],
						"origin": map[string]any{"kind": "task-notification"},
					})}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			captured := h.capturedRecords(t, replaySession)
			keepalive := captured[capturedPromptLine].block(t, "text", map[string]any{"text": convert.KeepaliveMarker + "cache ping"})
			turn := chainedRecords(keepalive, captured[capturedThinkingLine], captured[capturedBashLine])
			between := tc.interleaved(t, captured)
			path := h.transcript(t, replaySession, linesOf(t, append(turn[:1:1], between...)...)...)
			h.begin(t)

			// Act.
			h.restart(t)
			h.growRecords(t, path, turn[1:]...)
			h.begin(t)

			// Assert.
			at := h.store.cursorsFor(path)
			last := at[len(at)-1]
			if last.GetOffset() != fileSizeOf(t, path) {
				t.Fatalf("the reply was not read: the cursor stands at %d of %d", last.GetOffset(), fileSizeOf(t, path))
			}
			starts := lineStarts(t, path)
			if got, want := statedLines(t, last), slices.Concat(starts[:1], starts[1+len(between):]); !slices.Equal(got, want) {
				t.Errorf("the cursor states keep-alive lines at %v, want the prompt's and the reply's %v", got, want)
			}
			if tc.resumesPast {
				if seed := h.requireOnce(t, "keepalive-seed", "debug"); !strings.Contains(seed.Message, "classified the 1 stated keep-alive line(s)") {
					t.Errorf("the next process was primed by %q, want the line the cursor stated", seed.Message)
				}
			}
			var calls []string
			for _, line := range mockPageLinesOf(h.store.entries()) {
				if activity := mockActivityOf(line); activity.GetBash() != nil && !slices.Contains(calls, activity.GetActivityId().GetValue()) {
					calls = append(calls, activity.GetActivityId().GetValue())
				}
			}
			if !slices.Equal(calls, tc.stored) {
				t.Errorf("calls stored = %v, want %v", calls, tc.stored)
			}
			if between == nil && len(h.store.entries()) != 0 {
				t.Errorf("the keep-alive's turn stored %v, want nothing", upsertKeys(h.store.entries()))
			}
		})
	}
}

// lineStarts is where each line of a file begins.
func lineStarts(t *testing.T, path string) []int64 {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var starts []int64
	var offset int64
	for line := range bytes.Lines(text) {
		starts = append(starts, offset)
		offset += int64(len(line))
	}
	return starts
}

// compactedTranscript writes a transcript that ends at a compaction's boundary,
// and answers its path, the boundary's offset, and its uuid.
func compactedTranscript(t *testing.T, h *harness) (path string, offset int64, uuid string) {
	t.Helper()
	before := h.capturedRecords(t, replaySession)[capturedThinkingLine].line(t)
	boundary := corpusRecords(t, "transcript-lines/system-compact_boundary.jsonl")[0].in(replaySession, h.workspace)
	uuid, ok := boundary["uuid"].(string)
	if !ok {
		t.Fatalf("the recorded boundary carries no uuid: %v", boundary)
	}
	return h.transcript(t, replaySession, before, boundary.line(t)), int64(len(before) + 1), uuid
}

// contextCuts answers every context cut written, in order.
func contextCuts(entries []*storev1.StoreEntry) []*conversationv1.ContextCut {
	var out []*conversationv1.ContextCut
	for _, line := range mockPageLinesOf(entries) {
		if cut := mockFrameOf(line).GetUpdate().GetContextCut(); cut != nil {
			out = append(out, cut)
		}
	}
	return out
}

func TestABoundaryHeldAtARestartIsConvertedOnceWithItsSummary(t *testing.T) {
	// Arrange: the predecessor stopped with the boundary in hand.
	const summary = "Previously: the reader was stopped with a boundary in hand."
	h := newHarness(t, &fakeStore{})
	path, boundary, uuid := compactedTranscript(t, h)
	h.begin(t)
	held := h.store.cursorsFor(path)
	if len(held) != 1 || held[0].GetOffset() != boundary {
		t.Fatalf("cursors before the restart = %v, want the one parked at the boundary (%d)", held, boundary)
	}

	// Act.
	h.restart(t)
	h.growRecords(t, path, compactSummary(replaySession, h.workspace, uuid, summary))
	h.begin(t)

	// Assert.
	cuts := contextCuts(h.store.entries())
	if len(cuts) != 1 {
		t.Fatalf("context cuts written = %v, want one", cuts)
	}
	if got := cuts[0].GetCompacted().GetSummary().GetMarkdown(); got != summary {
		t.Errorf("the cut's summary = %q, want the one written after the restart", got)
	}
}

// compactSummary is the vendor's own record of a compaction's summary.
func compactSummary(session, cwd, boundary, summary string) vendorRecord {
	return vendorRecord{
		"type": "user", "isCompactSummary": true, "isSidechain": false, "parentUuid": boundary,
		"uuid": "f1f1f1f1-f1f1-4f1f-8f1f-f1f1f1f1abcd", "timestamp": "2026-08-29T12:00:00.000Z",
		"message":  map[string]any{"role": "user", "content": summary},
		"userType": "external", "entrypoint": "sdk-cli", "cwd": cwd, "sessionId": session, "version": "2.1.215",
	}
}

func TestABoundaryNoSummaryFollowsIsHeldOnceAndThenConverted(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path, boundary, _ := compactedTranscript(t, h)
	h.begin(t)

	// Act: the redelivery, with nothing appended.
	h.readAll()

	// Assert: what was written.
	cuts := contextCuts(h.store.entries())
	if len(cuts) != 1 || cuts[0].GetCompacted().GetSummary().GetMarkdown() != convert.NoSummaryWritten {
		t.Fatalf("context cuts written = %v, want one compaction with the stated placeholder", cuts)
	}
	cursors := h.store.cursorsFor(path)
	if got := cursors[len(cursors)-1].GetOffset(); got != fileSizeOf(t, path) {
		t.Errorf("the cursor stands at %d, want past the converted boundary (%d)", got, fileSizeOf(t, path))
	}

	// Assert: what was said of it, which is an ordinary compaction's story.
	if got := ctxInt(t, requireOnceIn(t, h.records(t), "tailer-hold", ""), "offset"); int64(got) != boundary {
		t.Errorf("the hold rewound to %d, want the boundary (%d)", got, boundary)
	}
	h.requireNone(t, "hold-exhausted", "")
	h.requireNone(t, "hold", "warn")
	if got := h.ops(t, "hold"); len(got) != 2 {
		t.Errorf("the hold was stated %d times, want its deferral and its expiry: %v", len(got), got)
	}
	requireMessageOnce(t, h.records(t), "hold", "", "no summary followed")
}

func TestAPromptSentAgainReplacesTheRowItAlreadyHas(t *testing.T) {
	// Arrange: the first sending is read, and its row is on record.
	const edited = "what would this look like on the gns page, edited"
	h := newHarness(t, &fakeStore{})
	records := corpusRecords(t, "transcript-lines/user-prompt-resend.jsonl")
	for i, record := range records {
		records[i] = record.in(replaySession, h.workspace)
	}
	records[5] = records[5].with(map[string]any{"message": map[string]any{"role": "user", "content": edited}})
	path := h.transcript(t, replaySession, linesOf(t, records[:4]...)...)
	h.begin(t)
	pending := h.store.entries()
	row := pending[promptEntry(t, pending)].GetUpsertKey()

	// Act: its edited re-send arrives on a later poll.
	h.growRecords(t, path, records[4:]...)
	h.readAll()

	// Assert.
	var said []string
	for _, entry := range h.store.entries() {
		prompt := entry.GetAgentUpdate().GetServeableFrame().GetAgentItem().GetAgentPrompt()
		if prompt == nil {
			continue
		}
		if entry.GetUpsertKey() != row {
			t.Errorf("a prompt was written at row %s beside the pending row %s", entry.GetUpsertKey(), row)
		}
		said = append(said, prompt.GetSaid().GetContent().GetBlocks()[0].GetText().GetText())
	}
	if len(said) < 2 || said[len(said)-1] != edited {
		t.Errorf("the row's words over time = %q, want it to end on the re-sent ones", said)
	}
}

// A rename changes where a file is and nothing it holds: the reader goes on
// from where it stood, and the store keeps one cursor for the file. Its joins
// are new, though, so a transcript it had read from the start is read again from
// the prompt of the turn it stood in, whose rows go out under the same write ids.
func TestARenamedFileIsReadOnFromWhereItStood(t *testing.T) {
	tests := []struct {
		name string
		// open writes the file, claimed, and answers its path and its next one.
		open func(t *testing.T, h *harness) (from, to string)
		more func(t *testing.T, h *harness) string
		// from is where the reader of the new path starts, given where the old
		// one stood.
		from func(t *testing.T, h *harness, stood int64) int64
	}{
		{
			name: "a transcript moved to another project directory",
			open: func(t *testing.T, h *harness) (string, string) {
				from := h.transcript(t, replaySession, linesOf(t, h.capturedRecords(t, replaySession)[:9]...)...)
				return from, normalized(h.rootA) + "/projects/moved/" + replaySession + ".jsonl"
			},
			more: func(t *testing.T, h *harness) string {
				return h.capturedRecords(t, replaySession)[9].line(t) + "\n"
			},
			from: func(t *testing.T, h *harness, _ int64) int64 {
				before := linesOf(t, h.capturedRecords(t, replaySession)[:capturedPromptLine]...)
				return int64(len(strings.Join(before, "\n") + "\n"))
			},
		},
		{
			name: "a spool moved to another session's directory",
			open: func(t *testing.T, h *harness) (string, string) {
				from := h.spoolFile(t, "b1moved", "output before the move\n")
				h.sc.TaskSpawned("b1moved", "toolu_moved_run", "", from, false, "/workspace", "workspace-id", "session-1", noLaunch)
				return from, normalized(h.spool) + "/claude-501/proj/other-sess/tasks/b1moved.output"
			},
			more: func(*testing.T, *harness) string { return "output after the move\n" },
			from: func(_ *testing.T, _ *harness, stood int64) int64 { return stood },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			from, to := tc.open(t, h)
			h.begin(t)
			stood := h.store.cursorsFor(from)
			if len(stood) == 0 {
				t.Fatalf("nothing of %s was read before the move", from)
			}
			identity := identityOf(t, from)

			// Act.
			h.rename(t, from, to)
			h.grow(t, to, tc.more(t, h))
			h.advance(time.Second)
			h.sc.rescan()

			// Assert.
			if w := h.sc.watchers[to]; w == nil {
				t.Fatalf("%s is not watched after the move; the log held %v", to, operationLevels(h.records(t)))
			} else if got, want := w.tailer.Offset(), tc.from(t, h, stood[len(stood)-1].GetOffset()); got != want {
				t.Errorf("the moved file is read from %d, want from %d", got, want)
			}

			// Act.
			h.readAll()

			// Assert: the advances after the move are the same file's, at its new
			// path, ending at its new length.
			moved := h.store.cursorsFor(to)
			if len(moved) == 0 {
				t.Fatalf("no cursor names %s after the move; the log held %v", to, operationLevels(h.records(t)))
			}
			for _, cursor := range moved {
				if cursor.GetFileId() != identity {
					t.Errorf("the moved file's cursor is keyed %q, want its own identity %q", cursor.GetFileId(), identity)
				}
			}
			if got := moved[len(moved)-1].GetOffset(); got != fileSizeOf(t, to) {
				t.Errorf("the moved file's cursor stands at %d of %d", got, fileSizeOf(t, to))
			}
			if again := h.store.cursorsFor(from); len(again) != len(stood) {
				t.Errorf("a cursor still advanced at the old path: %v", again[len(stood):])
			}
		})
	}
}
