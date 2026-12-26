package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sharedlogging "zettel/logging"
	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/convert"
	"zettel/shim-claude-sidecar/internal/discover"
)

// active_test.go — ONLY FILES THAT BELONG TO AN ACTIVE WORKSPACE ARE WATCHED.
//
// A workspace is active while its shim holds the workspace lock; the harness
// holds a REAL flock for a session it activates (support_test.go), and releasing
// it is what a shim's death looks like.

// tick looks at everything once and reads every watched file, for a subject that
// is not about what made either happen (loop_test.go is).
func (h *harness) tick() {
	h.lookEverywhere()
	h.readAll()
}

// closedWorkspace records session as a workspace's conversation whose shim is
// NOT running: the identity record is there, the lock is not held.
func (h *harness) closedWorkspace(t *testing.T, session string) string {
	t.Helper()
	key := workspaceKeyOf(session)
	h.writeAgentID(t, key, session)
	return key
}

// subagentTranscript writes a subagent transcript and its required meta under
// session's directory, and returns the transcript's resolved path.
func (h *harness) subagentTranscript(t *testing.T, session, agent string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(h.rootA, "projects", "proj", session, "subagents")
	h.write(t, filepath.Join(dir, "agent-"+agent+".meta.json"),
		`{"agentType":"general-purpose","description":"probe","toolUseId":"toolu_`+agent+`","spawnDepth":1}`)
	path := filepath.Join(dir, "agent-"+agent+".jsonl")
	h.write(t, path, strings.Join(lines, "\n")+"\n")
	return normalized(path)
}

func TestAnInactiveWorkspacesFileIsNotPolled(t *testing.T) {
	// Arrange.
	store := &fakeStore{}
	h := newHarness(t, store)
	h.closedWorkspace(t, "sess-closed")
	path := h.inactiveTranscript(t, "sess-closed", promptLine, assistantLine)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act.
	h.tick()

	// Assert.
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("a closed workspace's transcript is watched")
	}
	if polls := len(h.ops(t, "tailer-poll")); polls != 0 {
		t.Fatalf("the tick polled %d file(s), want none", polls)
	}
}

func TestAnExternalSessionsFileIsNotWatched(t *testing.T) {
	// Arrange: a session no shim ever wrote a record for.
	store := &fakeStore{}
	h := newHarness(t, store)
	path := h.inactiveTranscript(t, "sess-external", promptLine, assistantLine)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act.
	h.tick()

	// Assert.
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("a session run outside Zettel is watched")
	}
}

func TestAGatedOutFileIsKeptDormant(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.inactiveTranscript(t, "sess-external", promptLine)

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert.
	if _, dormant := h.sc.dormant[path]; !dormant {
		t.Fatalf("the gated-out transcript is not dormant; dormant=%v", h.sc.dormant)
	}
}

func TestAGatedOutFileIsStatedOnceAtDebug(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.inactiveTranscript(t, "sess-external", promptLine)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act: a second full scan offers the same file again.
	h.sc.rescan()

	// Assert.
	dormant := h.requireOnce(t, "watch-dormant", "debug")
	if got := ctxString(t, dormant, "vendor_session_id"); got != "sess-external" {
		t.Errorf("the record's vendor_session_id = %q, want the session it left unread", got)
	}
}

func TestADormantFileThatVanishedIsForgottenOnActivation(t *testing.T) {
	// Arrange: a closed workspace's transcript goes dormant, then is deleted
	// before the workspace's shim starts.
	h := newHarness(t, &fakeStore{})
	key := h.closedWorkspace(t, "sess-vanished")
	path := h.inactiveTranscript(t, "sess-vanished", promptLine)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the dormant transcript: %v", err)
	}

	// Act.
	h.hold(t, key)
	h.tick()

	// Assert.
	if _, dormant := h.sc.dormant[path]; dormant {
		t.Fatal("the vanished transcript is still dormant, so the next admission offers it again")
	}
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("the vanished transcript is watched")
	}
}

func TestAVanishedFileIsStatedOnceAtDebugAndNeverWarned(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	key := h.closedWorkspace(t, "sess-vanished")
	path := h.inactiveTranscript(t, "sess-vanished", promptLine)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the dormant transcript: %v", err)
	}

	// Act: the workspace activates, ends and activates again, and each
	// activation admits the dormant set.
	h.hold(t, key)
	h.tick()
	h.release(t, key)
	h.tick()
	h.hold(t, key)
	h.tick()

	// Assert.
	record := h.requireOnce(t, "watch-vanished", "debug")
	if record.Context["path"] != path {
		t.Fatalf("the vanished record names %v, want %s", record.Context["path"], path)
	}
	h.requireNone(t, "watch", "warn")
}

func TestAnUnreadableIdentityThatIsNotAVanishedFileStillWarns(t *testing.T) {
	// Arrange: the transcript exists, but its directory can no longer be
	// searched, so its identity fails for a reason other than its absence.
	h := newHarness(t, &fakeStore{})
	key := h.closedWorkspace(t, "sess-unreadable")
	path := h.inactiveTranscript(t, "sess-unreadable", promptLine)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatalf("revoking search on %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	// Act.
	h.hold(t, key)
	h.tick()

	// Assert.
	record := h.requireOnce(t, "watch", "warn")
	if !strings.Contains(record.Message, "permission denied") {
		t.Fatalf("the warning = %q, want it to name the permission failure", record.Message)
	}
	h.requireNone(t, "watch-vanished", "")
	if _, dormant := h.sc.dormant[path]; !dormant {
		t.Fatal("an unreadable file was forgotten; it must stay dormant to be retried")
	}
}

func TestActivationCatchesUpFromTheCursor(t *testing.T) {
	// Arrange: two turns the store already holds a cursor past, written while the
	// workspace was closed.
	h := newHarness(t, &fakeStore{})
	key := h.closedWorkspace(t, "sess-reopened")
	turn := promptLine + "\n" + assistantLine + "\n"
	path := h.inactiveTranscript(t, "sess-reopened", promptLine, assistantLine, promptLine, assistantLine)
	h.store.cursors = []*storev1.CursorState{{FileId: identityOf(t, path), Path: path, Offset: int64(2 * len(turn)), Conversion: currentConversion()}}
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act: the workspace's shim starts.
	h.hold(t, key)
	h.lookEverywhere()

	// Assert: the position came from the store (rewound to the last turn start
	// below it, as every restored cursor is), never from zero.
	w, watched := h.sc.watchers[path]
	if !watched {
		t.Fatal("the reopened workspace's transcript is not watched")
	}
	if got := w.tailer.Offset(); got != int64(len(turn)) {
		t.Fatalf("resumed offset = %d, want %d (the last turn start below the store's cursor)", got, int64(len(turn)))
	}
}

func TestActivationIsStatedOnceAtInfo(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	key := h.closedWorkspace(t, "sess-reopened")
	h.inactiveTranscript(t, "sess-reopened", promptLine)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	before := len(h.opsAt(t, "watched-set", "info"))

	// Act.
	h.hold(t, key)
	h.tick()
	h.tick()

	// Assert.
	if got := len(h.opsAt(t, "watched-set", "info")) - before; got != 1 {
		t.Fatalf("the activation was stated %d time(s) at info, want once", got)
	}
}

func TestASubagentTranscriptOfAnActiveSessionIsWatched(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.transcript(t, "sess-live", promptLine)
	path := h.subagentTranscript(t, "sess-live", "a1", promptLine)

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("a live session's subagent transcript is not watched")
	}
}

func TestASubagentTranscriptWithoutItsMetaIsNotWatchedOrRead(t *testing.T) {
	// Arrange: a live session's subagent transcript whose meta.json has not
	// been written yet.
	h := newHarness(t, &fakeStore{})
	h.transcript(t, "sess-live", promptLine)
	dir := filepath.Join(h.rootA, "projects", "proj", "sess-live", "subagents")
	path := filepath.Join(dir, "agent-a1.jsonl")
	h.write(t, path, promptLine+"\n")
	path = normalized(path)

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert: held, never tailed, so no cursor of its own either.
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("a subagent transcript with no meta is watched")
	}
	if _, cursor := h.sc.cursors[path]; cursor {
		t.Fatal("a subagent transcript with no meta was given a cursor")
	}
}

func TestASubagentTranscriptOfAClosedSessionIsNotWatched(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.closedWorkspace(t, "sess-closed")
	path := h.subagentTranscript(t, "sess-closed", "a1", promptLine)

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert.
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("a closed session's subagent transcript is watched")
	}
}

func TestASpoolClaimedByAnActiveSessionIsWatched(t *testing.T) {
	// Arrange: the harness's session-1 is live.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "hello\n")
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert.
	if _, watched := h.sc.watchers[spool]; !watched {
		t.Fatal("a live session's shell spool is not watched")
	}
}

func TestASpoolClaimedByAClosedSessionIsNotWatched(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.closedWorkspace(t, "sess-closed")
	spool := h.spoolFile(t, "b2", "hello\n")
	h.sc.TaskSpawned("b2", "call-2", "", "", false, "/workspace", "workspace-id", "sess-closed", noLaunch)

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert.
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("a closed session's shell spool is watched")
	}
}

// endedWorkspace arranges a live session's transcript, read to its end, whose
// shim then goes away.
func endedWorkspace(t *testing.T, h *harness) string {
	t.Helper()
	key := h.activate(t, "sess-ending")
	path := h.transcript(t, "sess-ending", promptLine, assistantLine)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.tick()
	h.release(t, key)
	return path
}

func TestAnEndedWorkspacesTranscriptDrainsWithinTheSilenceWindow(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := endedWorkspace(t, h)

	// Act: the shim is gone, but the transcript grew inside the agent-silence
	// window, and a vendor process that outlived its shim may still write.
	h.advance(h.sc.tracker.Windows().AgentSilence / 2)
	h.tick()

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("an ended workspace's transcript was dropped inside its drain window")
	}
}

func TestAnEndedWorkspacesTranscriptIsDroppedOnceSilent(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := endedWorkspace(t, h)

	// Act.
	h.advance(h.sc.tracker.Windows().AgentSilence + time.Minute)
	h.tick()

	// Assert.
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("an ended workspace's transcript is still watched past its drain window")
	}
	if _, dormant := h.sc.dormant[path]; !dormant {
		t.Fatal("the dropped transcript was not kept dormant for the next activation")
	}
}

func TestAnEndedWorkspaceIsRetiredOnceDrained(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	endedWorkspace(t, h)

	// Act: the transcript drains, and a full scan since the end has found
	// every file the conversation could own.
	h.advance(h.sc.tracker.Windows().AgentSilence + time.Minute)
	h.sc.rescan()
	h.tick()

	// Assert.
	if _, draining := h.sc.draining["sess-ending"]; draining {
		t.Fatalf("a drained workspace is still draining; draining=%v", h.sc.draining)
	}
}

// TestAnUnreadableIdentityRecordEndsNoConversation: an unreadable record says
// nothing about whether its shim is alive, and the lock is still held.
func TestAnUnreadableIdentityRecordEndsNoConversation(t *testing.T) {
	tests := []struct {
		name string
		// refused is what cannot be read, below the workspace's directory of
		// records, and stated the operation that says so.
		refused, stated string
	}{
		{name: "its directory", refused: ".", stated: "identity-refresh"},
		{name: "its file", refused: "agent-id.json", stated: "identity-record"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			key := h.activate(t, "sess-live")
			path := h.transcript(t, "sess-live", promptLine)
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}
			h.tick()
			refused := filepath.Join(h.state, "shim", key, tt.refused)
			if err := os.Chmod(refused, 0); err != nil {
				t.Fatalf("revoking access to %s: %v", refused, err)
			}
			t.Cleanup(func() { _ = os.Chmod(refused, 0o755) })

			// Act: a tick looks at what moved, and the rescan reads every record.
			h.tick()
			h.advance(missClearInterval)
			h.sc.rescan()

			// Assert.
			h.requireOnce(t, tt.stated, "warn")
			if _, active := h.sc.active["sess-live"]; !active || len(h.sc.draining) != 0 {
				t.Fatalf("active=%v draining=%v, want the live conversation active and none draining", h.sc.active, h.sc.draining)
			}
			if _, watched := h.sc.watchers[path]; !watched {
				t.Fatal("the live conversation's transcript is no longer watched")
			}
		})
	}
}

// endedBeforeDiscovery activates a workspace, runs a cycle and a tick while it
// has written nothing, then releases its lock.
func endedBeforeDiscovery(t *testing.T, h *harness) {
	t.Helper()
	key := h.activate(t, "sess-fast")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.tick()
	h.release(t, key)
}

func TestAnEndedWorkspaceWithNoWatchedFileStaysDrainingUntilAFullScan(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	endedBeforeDiscovery(t, h)

	// Act: ticks observe the end, but no full scan has run since.
	h.tick()
	h.tick()

	// Assert.
	if _, draining := h.sc.draining["sess-fast"]; !draining {
		t.Fatalf("an ended workspace no full scan has covered was retired; draining=%v", h.sc.draining)
	}
}

func TestAnEndedWorkspaceWithNoFileIsRetiredAfterAFullScan(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	endedBeforeDiscovery(t, h)
	h.tick()

	// Act.
	h.sc.rescan()
	h.tick()

	// Assert.
	if _, draining := h.sc.draining["sess-fast"]; draining {
		t.Fatalf("an ended workspace a full scan found no file for is still draining; draining=%v", h.sc.draining)
	}
}

// TestARescanRetiresWhatHasDrained: between two rescans nothing may happen that
// would ask whether an ended conversation is owed anything.
func TestARescanRetiresWhatHasDrained(t *testing.T) {
	// Arrange: the session ends, and its transcript has been silent past its
	// window when the rescan comes.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-ending", promptLine, assistantLine)
	h.begin(t)
	h.release(t, workspaceKeyOf("sess-ending"))
	h.report(t, h.lockPath("sess-ending"))
	h.settle(t)
	h.advance(h.sc.tracker.Windows().AgentSilence + time.Minute)

	// Act: the rescan alone.
	h.sc.rescan()

	// Assert.
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("the drained transcript is still watched")
	}
	if _, draining := h.sc.draining["sess-ending"]; draining {
		t.Fatal("the drained conversation was not retired by the rescan that covered it")
	}
}

func TestATranscriptDiscoveredOnTheTickItsWorkspaceEndedIsWatched(t *testing.T) {
	// Arrange: the session wrote its transcript and ended before any discovery
	// pass found it (a fast turn, then the idle sweep's stand-down).
	// The project directory predates the session, so the change probe is
	// already stating it.
	h := newHarness(t, &fakeStore{})
	if err := os.MkdirAll(filepath.Join(h.rootA, "projects", "proj"), 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	key := h.activate(t, "sess-fast")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.tick()
	path := h.inactiveTranscript(t, "sess-fast", promptLine, assistantLine)
	h.release(t, key)

	// Act: one tick observes the end, then discovers the transcript.
	h.tick()

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("a transcript its ended workspace wrote before discovery found it was gated out unread")
	}
}

func TestATranscriptOnlyTheFullScanFindsIsWatched(t *testing.T) {
	// Arrange: the change probe has already observed the end, so only the
	// full scan's enumeration can find the transcript.
	h := newHarness(t, &fakeStore{})
	endedBeforeDiscovery(t, h)
	h.refreshActive()
	path := h.inactiveTranscript(t, "sess-fast", promptLine, assistantLine)

	// Act.
	h.sc.rescan()

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("the full scan gated out a transcript of a workspace still draining")
	}
}

func TestAnEndedWorkspacesUnreadBytesKeepItWatched(t *testing.T) {
	// Arrange: bytes land after the last read and are never polled.
	h := newHarness(t, &fakeStore{})
	path := endedWorkspace(t, h)
	h.write(t, path, promptLine+"\n"+assistantLine+"\n"+assistantLine+"\n")
	h.advance(h.sc.tracker.Windows().AgentSilence + time.Minute)
	if err := os.Chtimes(path, h.clock.Add(-2*h.sc.tracker.Windows().AgentSilence), h.clock.Add(-2*h.sc.tracker.Windows().AgentSilence)); err != nil {
		t.Fatalf("aging %s: %v", path, err)
	}

	// Act: only the active-set half of the tick, so nothing reads the bytes.
	h.refreshActive()

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("an ended workspace's transcript with unread bytes was dropped")
	}
}

func TestAnEndedWorkspacesOpenRunKeepsItsSpoolWatched(t *testing.T) {
	// Arrange: a shell run the LOST policy still holds open.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "still running\n")
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.tick()
	h.release(t, workspaceKeyOf("session-1"))

	// Act.
	h.advance(h.sc.tracker.Windows().AgentSilence + time.Minute)
	h.tick()

	// Assert.
	if _, watched := h.sc.watchers[spool]; !watched {
		t.Fatal("an open run's spool was dropped before the LOST policy concluded it")
	}
}

// drainingWithADrainedSpool arranges an ended workspace that stays draining,
// its transcript still inside the silence window, whose finished shell spool
// has been read, dropped as drained and left dormant.
func drainingWithADrainedSpool(t *testing.T, h *harness) (spool string) {
	t.Helper()
	key := h.activate(t, "sess-ending")
	h.transcript(t, "sess-ending", promptLine, assistantLine)
	spool = h.spoolFile(t, "b1", "done\n")
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "sess-ending", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.tick()
	h.sc.settleRun(spool)
	h.release(t, key)
	h.tick()
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("arrange: the finished spool was not dropped")
	}
	if _, draining := h.sc.draining["sess-ending"]; !draining {
		t.Fatal("arrange: the workspace is not draining")
	}
	return spool
}

func TestADrainedFileIsNotReadAgainWhileItsWorkspaceDrains(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := drainingWithADrainedSpool(t, h)

	// Act: another workspace starting offers the dormant files again, and the
	// full scan offers every discovered one.
	h.activate(t, "sess-other")
	h.tick()
	h.sc.rescan()

	// Assert: it was claimed once, when it was first read.
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("a drained spool is watched again though it owes nothing")
	}
	h.requireOnce(t, "spool-claim", "info")
}

func TestADrainedFileThatOwesAgainIsReadWhileItsWorkspaceDrains(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, h *harness, spool string)
	}{
		{
			name: "it grew past where it was dropped",
			change: func(t *testing.T, h *harness, spool string) {
				h.write(t, spool, "done\nand more\n")
			},
		},
		{
			name: "another file stands under its name",
			change: func(t *testing.T, h *harness, spool string) {
				h.write(t, spool+".new", "x\n")
				if err := os.Rename(spool+".new", spool); err != nil {
					t.Fatalf("replacing the spool: %v", err)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			spool := drainingWithADrainedSpool(t, h)
			tc.change(t, h, spool)

			// Act: the full scan offers it again.
			h.sc.rescan()

			// Assert.
			if _, watched := h.sc.watchers[spool]; !watched {
				t.Fatal("a drained spool that owes bytes again was left unread")
			}
		})
	}
}

func TestADrainedFileThatVanishedIsForgottenWhileItsWorkspaceDrains(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := drainingWithADrainedSpool(t, h)
	if err := os.Remove(spool); err != nil {
		t.Fatalf("removing the spool: %v", err)
	}

	// Act.
	h.activate(t, "sess-other")
	h.tick()

	// Assert.
	if _, dormant := h.sc.dormant[spool]; dormant {
		t.Fatal("the vanished spool is still dormant, so every admission examines it")
	}
}

func TestADrainedFileIsReadAgainOnceItsWorkspaceReopens(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := drainingWithADrainedSpool(t, h)

	// Act.
	h.activate(t, "sess-ending")
	h.tick()

	// Assert.
	if _, watched := h.sc.watchers[spool]; !watched {
		t.Fatal("the reopened workspace's spool is not watched")
	}
}

func TestADroppedFileIsStatedAtDebug(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	endedWorkspace(t, h)

	// Act.
	h.advance(h.sc.tracker.Windows().AgentSilence + time.Minute)
	h.tick()

	// Assert.
	h.requireOnce(t, "watch-drop", "debug")
}

func TestAReopenedWorkspaceIsReadAgainFromItsCursor(t *testing.T) {
	// Arrange: a workspace that ended, drained, and was dropped.
	h := newHarness(t, &fakeStore{})
	path := endedWorkspace(t, h)
	committed := h.sc.watchers[path].tailer.Offset()
	h.advance(h.sc.tracker.Windows().AgentSilence + time.Minute)
	h.tick()
	h.store.cursors = []*storev1.CursorState{{FileId: identityOf(t, path), Path: path, Offset: committed, Conversion: currentConversion()}}

	// Act: the workspace is opened again.
	h.activate(t, "sess-ending")
	h.tick()

	// Assert.
	w, watched := h.sc.watchers[path]
	if !watched {
		t.Fatal("the reopened workspace's transcript is not watched again")
	}
	if got := w.tailer.Offset(); got != committed {
		t.Fatalf("the re-watched transcript resumed at %d, want the committed %d", got, committed)
	}
}

func TestAnUnprobeableLockIsTreatedAsActive(t *testing.T) {
	// Arrange: a closed workspace whose lock cannot be asked about.
	h := newHarness(t, &fakeStore{})
	h.closedWorkspace(t, "sess-unknown")
	path := h.inactiveTranscript(t, "sess-unknown", promptLine)
	h.sc.lockHeld = failingProbe(errors.New("probe refused"))

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("a workspace whose lock could not be probed was read as closed")
	}
}

func TestAnUnprobeableLockIsWarnedOnce(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.sc.lockHeld = failingProbe(errors.New("probe refused"))
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act.
	h.tick()
	h.tick()

	// Assert.
	h.requireOnce(t, "workspace-lock-probe", "warn")
}

// failingProbe answers every lock path with err.
func failingProbe(err error) liveProbe {
	return func(paths []string) (map[string]bool, map[string]error) {
		errs := map[string]error{}
		for _, path := range paths {
			errs[path] = err
		}
		return map[string]bool{}, errs
	}
}

// corpus writes `total` transcripts of which the first `active` belong to live
// workspaces, and answers the harness after its first cycle has run.
func corpus(tb testing.TB, total, active int, level sharedlogging.Level) *harness {
	tb.Helper()
	h := newHarnessAtLevel(tb, &fakeStore{}, level)
	for i := 0; i < total; i++ {
		session := fmt.Sprintf("sess-%04d", i)
		if i < active {
			h.transcript(tb, session, promptLine, assistantLine)
			continue
		}
		h.inactiveTranscript(tb, session, promptLine, assistantLine)
	}
	if err := h.sc.beginCycle(); err != nil {
		tb.Fatalf("beginCycle: %v", err)
	}
	h.readAll()
	return h
}

// TestThePollWalksOnlyActiveFiles is the cost claim, counted rather than timed:
// the active workspaces' files are read and nothing else, however large the
// corpus beside them is.
func TestThePollWalksOnlyActiveFiles(t *testing.T) {
	// Arrange: 200 transcripts, 5 of them live.
	h := corpus(t, 200, 5, sharedlogging.LevelDebug)

	// Act.
	h.tick()

	// Assert: the set is stated once every file of it was read to its end, and
	// an unchanged set is stated once.
	passes := h.ops(t, "poll-pass")
	if len(passes) != 1 || !strings.Contains(passes[0].Message, "5 file(s) are read") {
		t.Fatalf("pass records = %v, want one naming the 5 live files", passes)
	}
	for i := 0; i < 5; i++ {
		if !strings.Contains(passes[0].Message, fmt.Sprintf("sess-%04d", i)) {
			t.Fatalf("the pass record %q does not name live transcript sess-%04d", passes[0].Message, i)
		}
	}
}

// BenchmarkPollTick measures one look and one read of everything over a
// synthetic corpus. The cost tracks the ACTIVE file count and not the corpus size: compare
// total=2000/active=20 with total=20/active=20 (about equal) and with
// total=2000/active=2000 (the pre-ruling shape, where every file was watched).
func BenchmarkPollTick(b *testing.B) {
	for _, shape := range []struct{ total, active int }{
		{20, 20},
		{2000, 20},
		{2000, 2000},
	} {
		b.Run(fmt.Sprintf("total=%d/active=%d", shape.total, shape.active), func(b *testing.B) {
			h := corpus(b, shape.total, shape.active, sharedlogging.LevelInfo)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				h.tick()
			}
		})
	}
}

func TestAHealingDormantTranscriptIsNeverDropped(t *testing.T) {
	// Arrange: a resumed heal has read the whole file, which now ends before
	// where the older conversion stopped, and the file has been silent far
	// past every drain window.
	h := newHarness(t, &fakeStore{})
	h.closedWorkspace(t, "sess-closed")
	path := h.inactiveTranscript(t, "sess-closed", healNotificationLine)
	size := fileSizeOf(t, path)
	h.store.cursors = []*storev1.CursorState{{
		FileId: identityOf(t, path), Path: path, Offset: size,
		Conversion: &storev1.CursorConversion{Version: convert.ConversionVersion, State: &storev1.CursorConversion_Healing{
			Healing: &storev1.CursorConversionHealing{Through: size + 1000},
		}},
	}}
	h.advance(24 * time.Hour)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act.
	h.tick()

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("a transcript was dropped with its re-derivation still owed")
	}
}

// TestAPassWhoseSetChangedIsRecordedAgain pins the other half: a workspace that
// goes live changes the set a pass walks, and that pass is stated.
func TestAPassWhoseSetChangedIsRecordedAgain(t *testing.T) {
	// Arrange: 5 live transcripts, already walked once.
	h := corpus(t, 5, 5, sharedlogging.LevelDebug)
	h.transcript(t, "sess-late", promptLine, assistantLine)

	// Act.
	h.tick()

	// Assert.
	passes := h.ops(t, "poll-pass")
	if len(passes) != 2 || !strings.Contains(passes[1].Message, "6 file(s) are read") ||
		!strings.Contains(passes[1].Message, "sess-late") {
		t.Fatalf("pass records = %v, want a second naming the 6 files with sess-late", passes)
	}
}

// drainedSpoolBesideAnOpenRun arranges the state a drained file used to be
// admitted and dropped in for as long as it lasted: session-1 has ended, its
// shell b2 has finished and its spool was read and dropped, and its shell b1 is
// still tracked, which keeps the conversation draining. It answers b2's spool.
func drainedSpoolBesideAnOpenRun(t *testing.T, h *harness) string {
	t.Helper()
	h.spoolFile(t, "b1", "still running\n")
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	spool := h.spoolFile(t, "b2", "done\nEXIT=0\n")
	h.sc.TaskSpawned("b2", "call-2", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.tick()
	h.release(t, workspaceKeyOf("session-1"))
	h.tick()
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("the finished shell's spool was not dropped, so this arrangement proves nothing")
	}
	if _, draining := h.sc.draining["session-1"]; !draining {
		t.Fatal("the conversation is not draining, so this arrangement proves nothing")
	}
	return spool
}

// claimsOf counts the claims stated for one spool.
func (h *harness) claimsOf(t *testing.T, path string) int {
	t.Helper()
	claims := 0
	for _, record := range h.ops(t, "spool-claim") {
		if ctxString(t, record, "path") == path {
			claims++
		}
	}
	return claims
}

// readTo fails unless path is watched and read to offset want.
func (h *harness) readTo(t *testing.T, path string, want int64) {
	t.Helper()
	w, watched := h.sc.watchers[path]
	if !watched {
		t.Fatalf("%s is not watched", path)
	}
	if got := w.tailer.Offset(); got != want {
		t.Fatalf("read to offset %d, want %d", got, want)
	}
}

func TestADrainedFileOfADrainingConversationIsNotAdmittedAgain(t *testing.T) {
	const rounds = 5
	tests := []struct {
		name  string
		event func(t *testing.T, h *harness, round int)
	}{
		{name: "by an identity record moving", event: func(t *testing.T, h *harness, round int) {
			h.closedWorkspace(t, fmt.Sprintf("sess-closed-%d", round))
			h.tick()
		}},
		{name: "by another session starting", event: func(t *testing.T, h *harness, round int) {
			h.activate(t, fmt.Sprintf("sess-other-%d", round))
			h.tick()
		}},
		{name: "by a rescan", event: func(t *testing.T, h *harness, _ int) {
			h.sc.rescan()
			h.tick()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			spool := drainedSpoolBesideAnOpenRun(t, h)

			// Act.
			for round := range rounds {
				tt.event(t, h, round)
			}

			// Assert: the one claim is the first read's.
			if claims := h.claimsOf(t, spool); claims != 1 {
				t.Fatalf("the drained spool was claimed %d time(s) over %d event(s), want once", claims, rounds)
			}
		})
	}
}

func TestADrainedFileThatGrewIsReadAgain(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := drainedSpoolBesideAnOpenRun(t, h)
	h.write(t, spool, "done\nEXIT=0\nand one more line\n")

	// Act.
	h.sc.rescan()
	h.tick()

	// Assert.
	if got, want := h.sc.cursors[identityOf(t, spool)].GetOffset(), fileSizeOf(t, spool); got != want {
		t.Fatalf("bytes written after the drop were read to offset %d, want %d", got, want)
	}
}

func TestADrainedFileThatWasTruncatedIsReadAgainFromItsStart(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := drainedSpoolBesideAnOpenRun(t, h)
	h.write(t, spool, "new\n")

	// Act.
	h.sc.rescan()
	h.tick()

	// Assert.
	if got, want := h.sc.cursors[identityOf(t, spool)].GetOffset(), fileSizeOf(t, spool); got != want {
		t.Fatalf("the truncated spool's cursor is at %d, want its new end %d", got, want)
	}
}

func TestADrainedFileThatWasReplacedAtTheSameSizeIsReadAgain(t *testing.T) {
	// Arrange: another file of the same size takes the name, while the old one
	// still exists, so the two cannot share an inode.
	h := newHarness(t, &fakeStore{})
	spool := drainedSpoolBesideAnOpenRun(t, h)
	if err := os.Rename(spool, filepath.Join(h.base, "moved-aside")); err != nil {
		t.Fatalf("moving the drained spool aside: %v", err)
	}
	h.write(t, spool, "DONE\nEXIT=0\n")

	// Act.
	h.sc.rescan()
	h.tick()

	// Assert.
	if got, want := h.sc.cursors[identityOf(t, spool)].GetOffset(), fileSizeOf(t, spool); got != want {
		t.Fatalf("the replacement was read to offset %d, want %d", got, want)
	}
}

func TestAWatchedFileOfAnEndedWorkspaceThatShrankIsNotDroppedUnread(t *testing.T) {
	// Arrange: the transcript is cut short after its last read and has been
	// silent past its window, so only its unread new content keeps it.
	h := newHarness(t, &fakeStore{})
	path := endedWorkspace(t, h)
	h.write(t, path, promptLine+"\n")
	h.advance(2 * h.sc.tracker.Windows().AgentSilence)

	// Act: only the active-set half of the tick, so nothing reads the file.
	h.refreshActive()

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("a truncated file was dropped before its new content was read")
	}
}

func TestAWatchedFileOfAnEndedWorkspaceThatWasReplacedIsNotDroppedUnread(t *testing.T) {
	// Arrange: another file of the same size takes the name after the last read.
	h := newHarness(t, &fakeStore{})
	path := endedWorkspace(t, h)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	if err := os.Rename(path, filepath.Join(h.base, "moved-aside")); err != nil {
		t.Fatalf("moving the transcript aside: %v", err)
	}
	h.write(t, path, string(content))
	h.advance(2 * h.sc.tracker.Windows().AgentSilence)

	// Act: only the active-set half of the tick, so nothing reads the file.
	h.refreshActive()

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("a replaced file was dropped before it was read")
	}
}

// unreadableDrainedSpool is a drained spool nothing can be learned about: its
// directory may no longer be searched. It answers the spool's target.
func unreadableDrainedSpool(t *testing.T, h *harness) discover.Target {
	t.Helper()
	spool := drainedSpoolBesideAnOpenRun(t, h)
	target := h.sc.dormant[spool]
	dir := filepath.Dir(spool)
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatalf("revoking search on %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	return target
}

func TestADrainedFileWhoseSizeCannotBeReadIsOffered(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	target := unreadableDrainedSpool(t, h)

	// Act.
	offered := h.sc.admits(target)

	// Assert.
	if !offered {
		t.Fatal("a drained file nothing could be learned about was read as owed nothing")
	}
}

func TestADrainedFileWhoseSizeCannotBeReadIsWarnedOnce(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	target := unreadableDrainedSpool(t, h)

	// Act.
	h.sc.admits(target)
	h.sc.admits(target)

	// Assert.
	record := h.requireOnce(t, "watch-admit", "warn")
	if got := ctxString(t, record, "path"); got != target.Path {
		t.Fatalf("the warning names %s, want %s", got, target.Path)
	}
	if !strings.Contains(record.Message, "permission denied") {
		t.Fatalf("the warning = %q, want it to name the permission failure", record.Message)
	}
}

func TestADrainedFileWhoseDirectoryIsAFileNowIsForgottenAsGone(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := drainedSpoolBesideAnOpenRun(t, h)
	target := h.sc.dormant[spool]
	fileInPlaceOf(t, filepath.Dir(spool))

	// Act.
	h.sc.admits(target)

	// Assert.
	h.requireNone(t, "watch-admit", "warn")
	if at, dropped := h.sc.draining["session-1"].drained[spool]; dropped {
		t.Fatalf("the drop is still on record as %+v, want it forgotten with the file", at)
	}
}

func TestAWatchedFileWhoseDirectoryIsAFileNowIsOwedNothing(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", promptLine)
	h.begin(t)
	fileInPlaceOf(t, filepath.Dir(path))

	// Act.
	at, drained := h.sc.drained(path, h.sc.watchers[path], h.sc.now())

	// Assert.
	if at != nil || !drained {
		t.Fatalf("drained = %+v, %t, want a gone file dropped with no standing", at, drained)
	}
	h.requireNone(t, "watch-drop", "warn")
}

func TestADrainedFileReadableAgainAndUnchangedStaysDropped(t *testing.T) {
	// Arrange: the drop is still on record after a check that failed.
	h := newHarness(t, &fakeStore{})
	target := unreadableDrainedSpool(t, h)
	h.sc.admits(target)
	if err := os.Chmod(filepath.Dir(target.Path), 0o755); err != nil {
		t.Fatalf("restoring search: %v", err)
	}

	// Act.
	offered := h.sc.admits(target)

	// Assert.
	if offered {
		t.Fatal("an unchanged drained file was offered again once it could be read about")
	}
}

func TestADrainedFileIsWatchedOnceItsConversationIsActiveAgain(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := drainedSpoolBesideAnOpenRun(t, h)

	// Act.
	h.hold(t, workspaceKeyOf("session-1"))
	h.tick()

	// Assert.
	h.readTo(t, spool, fileSizeOf(t, spool))
}

func TestADrainedFileThatVanishedAndCameBackIsReadLikeANewOne(t *testing.T) {
	// Arrange: a full scan sees the drained spool gone.
	h := newHarness(t, &fakeStore{})
	spool := drainedSpoolBesideAnOpenRun(t, h)
	aside := filepath.Join(h.base, "moved-aside")
	if err := os.Rename(spool, aside); err != nil {
		t.Fatalf("moving the drained spool aside: %v", err)
	}
	h.sc.rescan()
	if err := os.Rename(aside, spool); err != nil {
		t.Fatalf("moving the drained spool back: %v", err)
	}

	// Act.
	h.sc.rescan()

	// Assert.
	if claims := h.claimsOf(t, spool); claims != 2 {
		t.Fatalf("the spool was claimed %d time(s), want again once it came back", claims)
	}
}

func TestADrainedFileIsReadAgainWhenTheStoreLostItsRows(t *testing.T) {
	// Arrange: a full scan has run since the session ended, as it always has
	// in steady state, and the store comes back holding no cursor.
	h := newHarness(t, &fakeStore{})
	spool := drainedSpoolBesideAnOpenRun(t, h)
	h.sc.rescan()
	h.sc.suspend("test", errors.New("the store went away"))

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.tick()

	// Assert.
	if got, want := h.sc.cursors[identityOf(t, spool)].GetOffset(), fileSizeOf(t, spool); got != want {
		t.Fatalf("the drained spool was read to offset %d into the empty store, want %d", got, want)
	}
}

func TestAFileFirstFoundWhileOthersHaveDrainedIsRead(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	drainedSpoolBesideAnOpenRun(t, h)
	late := h.spoolFile(t, "b3", "late output\n")
	h.sc.TaskSpawned("b3", "call-3", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)

	// Act.
	h.sc.rescan()
	h.tick()

	// Assert.
	h.readTo(t, late, fileSizeOf(t, late))
}

func TestADrainingConversationOutlivesAStoreOutage(t *testing.T) {
	// Arrange: a full scan has run since the session ended, and one of its
	// shells is still tracked when the store goes away.
	h := newHarness(t, &fakeStore{})
	drainedSpoolBesideAnOpenRun(t, h)
	h.sc.rescan()
	open := normalized(filepath.Join(h.spool, "claude-501", "proj", "runtime-sess", "tasks", "b1.output"))
	h.sc.suspend("test", errors.New("the store went away"))

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.tick()

	// Assert.
	if _, watched := h.sc.watchers[open]; !watched {
		t.Fatal("the open run's spool was not watched again, so nothing can conclude the run")
	}
}

func TestADrainedFileThatGrewBeforeItsConversationRetiredIsReadAgain(t *testing.T) {
	// Arrange: a full scan has run since the end, the drained spool grows, and
	// then the last open run finishes, before any other scan.
	h := newHarness(t, &fakeStore{})
	spool := drainedSpoolBesideAnOpenRun(t, h)
	h.sc.rescan()
	h.write(t, spool, "done\nEXIT=0\nand one more line\n")
	h.spoolFile(t, "b1", "still running\nEXIT=0\n")
	h.tick()
	h.tick()

	// Act.
	h.sc.rescan()
	h.tick()

	// Assert.
	if got, want := h.sc.cursors[identityOf(t, spool)].GetOffset(), fileSizeOf(t, spool); got != want {
		t.Fatalf("the grown spool was read to offset %d, want %d", got, want)
	}
}

func TestARefusedLostTerminalIsNotMintedAgain(t *testing.T) {
	// Arrange: the one open run goes silent, the store refuses its LOST
	// terminal, and its spool is dropped at its end.
	store := &fakeStore{}
	h := newHarness(t, store)
	spool := h.spoolFile(t, "b1", "still running\n")
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.tick()
	h.release(t, workspaceKeyOf("session-1"))
	h.tick()
	h.advance(48 * time.Hour)
	store.writeFail, store.writeInvalidField = "refused", "entries.upsert_key"
	h.sc.sweep()
	h.requireOnce(t, "producer-defect", "error")
	h.tick()
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("the refused run's spool was not dropped, so this arrangement proves nothing")
	}

	// Act: a rescan offers every file again, a tick polls whatever it watched,
	// and the silence window passes again.
	h.sc.rescan()
	h.tick()
	h.advance(48 * time.Hour)
	h.sc.sweep()

	// Assert: the store refused that terminal once and is not asked again.
	h.requireOnce(t, "producer-defect", "error")
}

func TestAnUnreadableDrainedFileKeepsItsConversationForOneScanOnly(t *testing.T) {
	// Arrange: a full scan has run since the end, and the last open run ends
	// while nothing can be learned about the drained spool beside it.
	h := newHarness(t, &fakeStore{})
	spool := drainedSpoolBesideAnOpenRun(t, h)
	h.sc.rescan()
	h.spoolFile(t, "b1", "still running\nEXIT=0\n")
	h.readAll()
	dir := filepath.Dir(spool)
	for path := range h.sc.watchers {
		if filepath.Dir(path) == dir {
			// Dropped by hand: once the directory cannot be searched, no drain
			// test could drop it.
			h.sc.drop(path, h.sc.watchers[path])
		}
	}
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatalf("revoking search on %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	h.sc.retireDrained()
	if _, draining := h.sc.draining["session-1"]; !draining {
		t.Fatal("the conversation was retired without one more scan for the file")
	}

	// Act: that scan completes.
	h.sc.fullScans++
	h.sc.retireDrained()

	// Assert.
	if _, draining := h.sc.draining["session-1"]; draining {
		t.Fatal("an unreadable file keeps its ended conversation draining for good")
	}
}

func TestAParkedFileThatShrankIsDropped(t *testing.T) {
	// Arrange: the store refused the transcript's bytes, so it is never polled
	// again, and it is then cut short and goes silent.
	h := newHarness(t, &fakeStore{})
	path := endedWorkspace(t, h)
	h.sc.parked[path] = true
	h.write(t, path, promptLine+"\n")
	h.advance(2 * h.sc.tracker.Windows().AgentSilence)

	// Act.
	h.tick()

	// Assert.
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("a parked file no poll will ever read is still watched")
	}
}

func TestAParkedFileDroppedShortOfItsCursorIsNotAdmittedAgain(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := endedWorkspace(t, h)
	h.sc.parked[path] = true
	h.write(t, path, promptLine+"\n")
	h.advance(2 * h.sc.tracker.Windows().AgentSilence)
	h.tick()

	// Act.
	h.sc.rescan()

	// Assert.
	if _, watched := h.sc.watchers[path]; watched {
		t.Fatal("an untouched parked file was admitted again")
	}
}

func TestNewFailure(t *testing.T) {
	tests := []struct {
		name   string
		stated map[string]string
		want   bool
	}{
		{name: "a path's first failure is new", stated: map[string]string{}, want: true},
		{name: "the same failure again is not", stated: map[string]string{"/a": "refused"}, want: false},
		{name: "another failure of the path is new", stated: map[string]string{"/a": "timed out"}, want: true},
		{name: "another path's failure does not count", stated: map[string]string{"/b": "refused"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := newFailure(tt.stated, "/a", "refused")

			// Assert.
			if got != tt.want {
				t.Fatalf("newFailure = %t, want %t", got, tt.want)
			}
			if tt.stated["/a"] != "refused" {
				t.Fatalf("the failure was not remembered: %v", tt.stated)
			}
		})
	}
}

// droppedLostSpool is a draining conversation's shell that was concluded LOST and
// whose spool, read to its end, was then dropped as drained.
func droppedLostSpool(t *testing.T, store *fakeStore) (*harness, string) {
	t.Helper()
	h := newHarness(t, store)
	spool := h.spoolFile(t, "b1", "partial work\n")
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.begin(t)
	h.readAll()
	h.advance(24 * time.Hour)
	h.sc.sweep()
	if got := lostTerminalsFor(store.writes, "call-1"); got != 1 {
		t.Fatalf("precondition: LOST terminals = %d, want one: %s", got, h.logText())
	}
	h.release(t, workspaceKeyOf("session-1"))
	h.tick()
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("precondition: the LOST shell's spool was not dropped")
	}
	return h, spool
}

func TestALostShellNotifiedAfterItsSpoolWasDroppedEndsAsNotified(t *testing.T) {
	// Arrange.
	store := &fakeStore{}
	h, spool := droppedLostSpool(t, store)

	// Act.
	h.sc.ShellConcluded("b1", "completed", 1700)
	h.sc.rescan()
	h.readAll()
	h.sc.sweep()

	// Assert.
	got := terminalsFor(store.writes, "call-1")
	if len(got) != 2 || got[1].GetCompleted().GetOutput().GetText().GetStdout() != "partial work\n" {
		t.Fatalf("terminals = %v, want the LOST one and then the notification's, with the output: %s", got, h.logText())
	}
	h.sc.refreshActive(h.sc.now())
	h.sc.applyActive(h.sc.now(), false, false)
	if _, watched := h.sc.watchers[spool]; watched {
		t.Error("the spool is still watched though its run's end is written")
	}
}

func TestASpoolIsNotDroppedWhileTheEndOfItsRunIsOwed(t *testing.T) {
	// Arrange: the end was stated and its terminal is not written yet.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "done\nEXIT=0\n")
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.begin(t)
	h.readAll()
	w := h.sc.watchers[spool]
	h.sc.notified["b1"] = statedEnd{status: "completed", atMs: 1700}

	// Act.
	_, whileOwed := h.sc.drained(spool, w, h.sc.now())
	h.sc.notified["b1"] = statedEnd{status: "completed", atMs: 1700, refused: true}
	_, onceRefused := h.sc.drained(spool, w, h.sc.now())

	// Assert.
	if whileOwed || !onceRefused {
		t.Fatalf("drained = %t while the end is owed and %t once the store refused it, want false and true", whileOwed, onceRefused)
	}
}
