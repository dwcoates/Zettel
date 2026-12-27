package main

// books_test.go: whose page a record lands on. Two files, two accounts and two
// planes are read by one process, and each unit is written in the one book of
// the agent it belongs to.

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	storev1 "zettel/proto/store/v1"
)

const (
	bookSession  = "5e55104e-0004-4000-8000-000000000004"
	otherSession = "5e55104e-0005-4000-8000-000000000005"
)

// unitsIn answers the units written in a book, each once, in order.
func unitsIn(entries []*storev1.StoreEntry, book string) []string {
	var out []string
	for _, line := range mockLinesForBook(entries, book) {
		if id := mockActivityOf(line).GetActivityId().GetValue(); id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func TestTranscriptsReadInTurnKeepTheirUnitsAndCursorsApart(t *testing.T) {
	// Arrange: two sessions whose responses differ in nothing but their ids.
	h := newHarness(t, &fakeStore{})
	type transcript struct {
		session, path string
		lines         []vendorRecord
		units         []string
	}
	var files []transcript
	for _, session := range []string{bookSession, otherSession} {
		message, call := "msg_"+session, "toolu_"+session
		captured := h.capturedRecords(t, session)
		files = append(files, transcript{
			session: session,
			lines: []vendorRecord{
				captured[capturedThinkingLine].message(t, map[string]any{"id": message}),
				captured[capturedBashLine].message(t, map[string]any{"id": message}).block(t, "tool_use", map[string]any{"id": call}),
			},
			units: []string{message + ":0", call},
		})
	}
	for i, file := range files {
		files[i].path = h.transcript(t, file.session, file.lines[0].line(t))
	}

	// Act: a line of each on every poll.
	h.begin(t)
	for _, file := range files {
		h.growRecords(t, file.path, file.lines[1])
	}
	h.readAll()

	// Assert.
	for _, file := range files {
		if got := unitsIn(h.store.entries(), file.session); !slices.Equal(got, file.units) {
			t.Errorf("book %s holds %v, want its own units %v", file.session, got, file.units)
		}
		cursors := h.store.cursorsFor(file.path)
		if len(cursors) != 2 {
			t.Fatalf("%s's cursor advanced %d times, want once a poll", file.path, len(cursors))
		}
		if last := cursors[1]; last.GetFileId() != identityOf(t, file.path) || last.GetOffset() != fileSizeOf(t, file.path) {
			t.Errorf("%s's cursor = %v, want its own identity at its own end", file.path, last)
		}
	}
}

func TestEveryConfiguredRootIsRead(t *testing.T) {
	// Arrange: a second account, with a transcript of its own.
	h := newHarness(t, &fakeStore{})
	second := filepath.Join(h.base, "config-b")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatalf("creating the second root: %v", err)
	}
	h.moreRoots = append(h.moreRoots, second)
	h.restart(t)
	h.transcript(t, bookSession, h.capturedRecords(t, bookSession)[capturedThinkingLine].line(t))
	h.activate(t, otherSession)
	h.write(t, filepath.Join(second, "projects", "proj", otherSession+".jsonl"),
		h.capturedRecords(t, otherSession)[capturedThinkingLine].line(t)+"\n")

	// Act.
	h.begin(t)

	// Assert.
	for _, session := range []string{bookSession, otherSession} {
		if got := unitsIn(h.store.entries(), session); !slices.Equal(got, []string{capturedThinking1}) {
			t.Errorf("book %s holds %v, want the unit under its root", session, got)
		}
	}
}

// writeSidechain writes the recorded subagent's transcript and meta under a
// session, and answers the transcript's path.
func (h *harness) writeSidechain(t *testing.T, session string) string {
	t.Helper()
	path := h.subagentTranscript(t, session, corpusSubagentFile, linesOf(t, corpusRecords(t, "sidechain/agent-"+corpusSubagentFile+".jsonl")...)...)
	h.write(t, filepath.Join(filepath.Dir(path), "agent-"+corpusSubagentFile+".meta.json"),
		corpusText(t, "sidechain/agent-"+corpusSubagentFile+".meta.json"))
	return path
}

// bookKeysFrom answers the rows one file wrote in a book, each once, sorted.
func bookKeysFrom(store *fakeStore, path, book string) []string {
	var out []string
	for _, batch := range store.accepted() {
		if batch.GetCursorAdvance().GetPath() != path {
			continue
		}
		for _, entry := range batch.GetEntries() {
			if entry.GetAgentUpdate().GetServeableFrame().GetPageAgentId().GetValue() == book {
				out = append(out, entry.GetUpsertKey())
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// A subagent has one book, named by the call that spawned it, however it is
// read. Its stream ends with the turn that spawned it, unless it was spawned in
// the background, when it is its own top level.
func TestASubagentsUnitsAreOneBookUnderItsTopLevel(t *testing.T) {
	recorded := "sidechain/agent-" + corpusSubagentFile + ".jsonl"
	tests := []struct {
		name      string
		launched  bool
		spool     bool
		sidechain bool
		topLevel  string
	}{
		{name: "in the foreground, from its sidechain", sidechain: true, topLevel: bookSession},
		{name: "in the background, from its spool", launched: true, spool: true, topLevel: corpusSubagentCall},
		{name: "in the background, from its spool and its sidechain", launched: true, spool: true, sidechain: true, topLevel: corpusSubagentCall},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			spool := h.spoolPath(corpusAsyncTask)
			lines := []vendorRecord{h.capturedRecords(t, bookSession)[capturedPromptLine]}
			if tc.launched {
				lines = append(lines, h.agentLaunch(t, bookSession, corpusAsyncTask, corpusSubagentCall, spool)...)
			}
			h.transcript(t, bookSession, linesOf(t, lines...)...)
			h.begin(t)
			var files []string
			if tc.spool {
				h.write(t, spool, corpusText(t, recorded))
				files = append(files, spool)
			}
			if tc.sidechain {
				files = append(files, h.writeSidechain(t, bookSession))
			}

			// Act.
			h.rescanAndRead()

			// Assert: every file wrote the whole book, and the same one.
			book := bookKeysFrom(h.store, files[0], corpusSubagentCall)
			if len(book) == 0 {
				t.Fatalf("%s wrote nothing in the subagent's book %s", files[0], corpusSubagentCall)
			}
			for _, file := range files[1:] {
				if got := bookKeysFrom(h.store, file, corpusSubagentCall); !slices.Equal(got, book) {
					t.Errorf("%s wrote the rows %v, want the ones %s wrote, %v", file, got, files[0], book)
				}
			}

			// Assert: every row of it states the same top level.
			for _, entry := range h.store.entries() {
				update := entry.GetAgentUpdate()
				if update.GetServeableFrame().GetPageAgentId().GetValue() != corpusSubagentCall {
					continue
				}
				if got := update.GetTopLevel().GetValue(); got != tc.topLevel {
					t.Errorf("%s names top level %q, want %q", entry.GetUpsertKey(), got, tc.topLevel)
				}
			}

			// Assert: the vendor's own names for the agent are locators, never ids.
			for _, locator := range []string{corpusAsyncTask, corpusSubagentFile} {
				if lines := mockLinesForBook(h.store.entries(), locator); len(lines) != 0 {
					t.Errorf("%d lines landed in a book named by the vendor's locator %s", len(lines), locator)
				}
				if rows := entriesKeyed(h.store.entries(), "activity:"+locator); len(rows) != 0 {
					t.Errorf("a unit is keyed by the vendor's locator %s", locator)
				}
			}
		})
	}
}

// A fork's transcript opens with a copy of its parent's conversation. Writing a
// copied message in the fork's book would ask the store to move the parent's
// row, and the refusal would lose the fork's own work beside it.
func TestAForksBookHoldsItsOwnWorkAndNoneItQuotes(t *testing.T) {
	// Arrange: a message the fork copied from its parent, then one of its own.
	const (
		locator = "af0f0f0f0f0f0f0f0"
		fork    = "toolu_fork_0001"
		quoted  = "msg_quoted_from_the_parent"
		own     = "msg_the_forks_own"
	)
	h := newHarness(t, &fakeStore{})
	h.transcript(t, bookSession, h.capturedRecords(t, bookSession)[capturedPromptLine].line(t))
	said := func(uuid, message, agentType string) vendorRecord {
		return h.capturedRecords(t, bookSession)[capturedThinkingLine].
			with(map[string]any{"uuid": uuid, "isSidechain": true, "agentId": locator, "attributionAgent": agentType}).
			message(t, map[string]any{"id": message})
	}
	commission := h.capturedRecords(t, bookSession)[capturedPromptLine].
		with(map[string]any{"uuid": "commission-uuid", "isSidechain": true, "agentId": locator})
	path := h.subagentTranscript(t, bookSession, locator,
		linesOf(t, commission, said("quoted-uuid", quoted, "general-purpose"), said("own-uuid", own, "fork"))...)
	h.write(t, filepath.Join(filepath.Dir(path), "agent-"+locator+".meta.json"),
		`{"agentType":"fork","isFork":true,"description":"a fork","toolUseId":"`+fork+`","spawnDepth":1,"parentAgentId":"aparent","model":"inherit"}`)

	// Act, and Assert the same of the next process, which reads the turn again.
	for _, process := range []string{"first", "next"} {
		h.begin(t)
		if got := unitsIn(h.store.entries(), fork); !slices.Equal(got, []string{own + ":0"}) {
			t.Errorf("%s process: the fork's book holds %v, want only its own unit", process, got)
		}
		if rows := entriesKeyed(h.store.entries(), "activity:"+quoted+":0"); len(rows) != 0 {
			t.Errorf("%s process: the quoted message was written as a row: %v", process, rows)
		}
		if !slices.Contains(h.store.shapeKinds(), "vendor_specific/assistant/quoted_context") {
			t.Errorf("%s process: the shapes %v do not say the message was quoted", process, h.store.shapeKinds())
		}
		h.requireNone(t, "producer-defect", "")
		h.restart(t)
		h.store.writes, h.store.shapes = nil, nil
	}
}
