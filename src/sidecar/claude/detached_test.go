package main

// detached_test.go: a background run from the transcript line that launched it
// to the one terminal that ends it. The launch and the stop are the vendor's
// recorded lines, so what claims a spool and what ends a run is read here the
// way the running program reads it.

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/stale"
)

const detachedSession = "5e55104e-0003-4000-8000-000000000003"

// launchedShell is a sidecar that has read a background shell's launch, and the
// path of the spool that launch names, which does not exist yet.
func launchedShell(t *testing.T) (h *harness, transcript, spool string) {
	t.Helper()
	h = newHarness(t, &fakeStore{})
	transcript, spool = h.backgroundShell(t, detachedSession, capturedTask1, capturedBash1)
	h.begin(t)
	return h, transcript, spool
}

// spoolSays writes a claimed spool's first bytes and reads them.
func (h *harness) spoolSays(t *testing.T, spool, text string) {
	t.Helper()
	h.write(t, spool, text)
	h.rescanAndRead()
	if cursors := h.store.cursorsFor(spool); len(cursors) == 0 {
		t.Fatalf("the launched run's spool was not read; the log held %v", operationLevels(h.records(t)))
	}
}

// requireEndedOnce answers the run's one terminal, which is the last thing
// written of it, and its last tail.
func requireEndedOnce(t *testing.T, store *fakeStore, run string) (*conversationv1.AgentBashSuccess, string) {
	t.Helper()
	frames := goldenBashReplay(store.entries())[run]
	ended := terminalsFor(store.accepted(), run)
	if len(ended) != 1 || !isTerminalBash(frames[len(frames)-1]) {
		t.Fatalf("the run's frames = %v, want one terminal, last", describeBashRows(frames))
	}
	tails := slices.DeleteFunc(slices.Clone(frames), func(f *conversationv1.AgentBash) bool { return f.GetTail() == nil })
	if len(tails) == 0 {
		t.Fatalf("the run ended with no tail written: %v", describeBashRows(frames))
	}
	return ended[0], tails[len(tails)-1].GetTail().GetText()
}

// lostArm names the way a run was concluded LOST, in the log's own words.
func lostArm(lost *conversationv1.DetachedLost) string {
	switch {
	case lost.GetFileVanished() != nil:
		return "file_vanished"
	case lost.GetWentSilent() != nil:
		return "went_silent"
	case lost.GetSweptUp() != nil:
		return "swept_up"
	default:
		return ""
	}
}

func TestALostRunEndsNamingHowItWasConcluded(t *testing.T) {
	const said = "all it managed to say\n"
	// read is a sidecar that watched the run say it.
	read := func(t *testing.T) (*harness, string) {
		h, _, spool := launchedShell(t)
		h.spoolSays(t, spool, said)
		return h, spool
	}
	// found is a sidecar started after a reboot, over what the run had said
	// before it.
	found := func(t *testing.T) (*harness, string) {
		h := newHarness(t, &fakeStore{})
		_, spool := h.backgroundShell(t, detachedSession, capturedTask1, capturedBash1)
		h.write(t, spool, said)
		booted := h.clock.Add(time.Second).UnixMilli()
		h.sc.bootTimeMs = func() int64 { return booted }
		h.advance(2 * time.Second)
		h.begin(t)
		h.rescanAndRead()
		return h, spool
	}
	tests := []struct {
		name, arm string
		open      func(t *testing.T) (h *harness, spool string)
		// lose takes the run away from the reader that has read all it said.
		lose func(t *testing.T, h *harness, spool string)
	}{
		{name: "its file vanished", arm: "file_vanished", open: read, lose: func(t *testing.T, h *harness, spool string) {
			if err := os.Remove(spool); err != nil {
				t.Fatalf("removing the spool: %v", err)
			}
			h.readAll()
			h.advance(stale.DefaultGrace)
		}},
		{name: "it went silent", arm: "went_silent", open: read, lose: func(_ *testing.T, h *harness, _ string) {
			h.advance(stale.DefaultShellSilence)
		}},
		{name: "the machine restarted while it ran", arm: "swept_up", open: read, lose: func(_ *testing.T, h *harness, _ string) {
			booted := h.clock.Add(time.Second).UnixMilli()
			h.sc.bootTimeMs = func() int64 { return booted }
			h.advance(2 * time.Second)
		}},
		{name: "the machine restarted before it was read", arm: "swept_up", open: found, lose: func(*testing.T, *harness, string) {}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h, spool := tc.open(t)

			// Act.
			tc.lose(t, h, spool)
			h.sc.sweep()

			// Assert: the terminal carries what the run said, and blames nobody.
			end, tail := requireEndedOnce(t, h.store, capturedBash1)
			cut := end.GetInterrupted()
			if got := lostArm(cut.GetLost()); got != tc.arm {
				t.Errorf("the terminal's cause is %v, want lost by %s", cut.GetCause(), tc.arm)
			}
			if got := cut.GetOutput().GetText().GetStdout(); got != said || tail != said {
				t.Errorf("the terminal's stdout = %q and the last tail = %q, want both to be %q", got, tail, said)
			}

			// Assert: the log joins to it by the same word.
			lost := h.requireOnce(t, "lost-terminal", "")
			if got := ctxString(t, lost, "reason"); got != tc.arm {
				t.Errorf("the record's reason = %q, want %q", got, tc.arm)
			}
			if got := ctxString(t, lost, "path"); got != spool {
				t.Errorf("the record's path = %q, want %q", got, spool)
			}
		})
	}
}

func TestARunThatKeepsWritingOutlastsItsSilenceWindow(t *testing.T) {
	// Arrange.
	h, _, spool := launchedShell(t)
	h.spoolSays(t, spool, "started\n")

	// Act: it writes inside every window, well past one whole window.
	for range 4 {
		h.advance(stale.DefaultShellSilence / 2)
		h.grow(t, spool, "still going\n")
		h.readAll()
		h.sc.sweep()
	}

	// Assert.
	h.requireNone(t, "lost-policy", "warn")
	h.requireNone(t, "lost-terminal", "")
	if ended := terminalsFor(h.store.accepted(), capturedBash1); len(ended) != 0 {
		t.Errorf("a run still writing was ended: %v", ended)
	}

	// The same run is concluded once it does stop, so the window was armed.
	h.advance(stale.DefaultShellSilence)
	h.sc.sweep()
	h.requireOnce(t, "lost-terminal", "")
}

func TestOutputAfterAWentSilentVerdictIsStillWritten(t *testing.T) {
	// Arrange: a run concluded silent, wrongly.
	h, _, spool := launchedShell(t)
	h.spoolSays(t, spool, "before the silence\n")
	h.advance(stale.DefaultShellSilence)
	h.sc.sweep()
	h.requireOnce(t, "lost-terminal", "")

	// Act.
	h.grow(t, spool, "and it spoke again after all\n")
	h.readAll()

	// Assert.
	tails := tailsOf(h.store)
	if got, want := tails[len(tails)-1].GetText(), "before the silence\nand it spoke again after all\n"; got != want {
		t.Errorf("the last tail = %q, want every byte either side of the verdict, %q", got, want)
	}
	if cursors := h.store.cursorsFor(spool); cursors[len(cursors)-1].GetOffset() != fileSizeOf(t, spool) {
		t.Errorf("the spool's cursors = %v, want the last at its end", cursors)
	}
}

func TestASpoolReadInPiecesEndsItsRunOnceWithEveryByte(t *testing.T) {
	// Arrange.
	h, _, spool := launchedShell(t)
	h.spoolSays(t, spool, "the first poll's output\n")

	// Act: more output, and then the exit marker in a read of its own.
	for _, more := range []string{"a later poll's output\n", "EXIT=0\n"} {
		h.grow(t, spool, more)
		h.readAll()
	}
	h.advance(24 * time.Hour)
	h.sc.sweep()

	// Assert.
	end, tail := requireEndedOnce(t, h.store, capturedBash1)
	if end.GetCompleted().GetTermination().GetExited() == nil {
		t.Errorf("the run ended on %v, want the exit its marker states", end)
	}
	if want := "the first poll's output\na later poll's output\nEXIT=0\n"; tail != want {
		t.Errorf("the last tail = %q, want the spool's bytes in order, %q", tail, want)
	}
}

func TestATruncatedSpoolIsReadFromItsNewStart(t *testing.T) {
	// Arrange.
	const rewritten = "a shorter second life\n"
	h, _, spool := launchedShell(t)
	h.spoolSays(t, spool, "a long first life of this spool, several lines worth of it\nand a second line too\n")

	// Act: the same file, cut to nothing and written again.
	h.write(t, spool, rewritten)
	h.readAll()
	h.readAll()

	// Assert.
	cursors := h.store.cursorsFor(spool)
	if got := cursors[len(cursors)-1].GetOffset(); got != int64(len(rewritten)) {
		t.Errorf("the cursor stands at %d, want the new length %d", got, len(rewritten))
	}
	tails := tailsOf(h.store)
	if last := tails[len(tails)-1]; last.GetText() != rewritten || last.GetBytesOmitted() != 0 {
		t.Errorf("the last tail = %v, want only the new text with nothing omitted", last)
	}
}

func TestATaskStopReadFromTheTranscriptEndsItsShell(t *testing.T) {
	const said = "said this much before it was stopped\n"
	tests := []struct {
		name string
		stop func(t *testing.T) *harness
	}{
		{name: "whose spool is being read", stop: func(t *testing.T) *harness {
			h, transcript, spool := launchedShell(t)
			h.spoolSays(t, spool, said)
			h.growRecords(t, transcript, h.taskStop(t, detachedSession, capturedTask1, "local_bash")...)
			h.readAll()
			return h
		}},
		{name: "whose launch is read after it", stop: func(t *testing.T) *harness {
			h := newHarness(t, &fakeStore{})
			spool := h.spoolFile(t, capturedTask1, said)
			transcript := h.transcript(t, detachedSession, linesOf(t, h.taskStop(t, detachedSession, capturedTask1, "local_bash")...)...)
			h.begin(t)
			h.requireOnce(t, "hold-spool", "")
			h.requireOnce(t, "task-stopped", "")
			h.growRecords(t, transcript, h.shellLaunch(t, detachedSession, capturedTask1, capturedBash1, spool)...)
			h.readAll()
			h.rescanAndRead()
			return h
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange + Act.
			h := tc.stop(t)

			// Assert.
			end, tail := requireEndedOnce(t, h.store, capturedBash1)
			cut := end.GetInterrupted()
			if cut.GetByUser() == nil {
				t.Errorf("the stopped run ended on %v, want it interrupted by the user", end)
			}
			if got := cut.GetOutput().GetText().GetStdout(); got != said || tail != said {
				t.Errorf("the terminal's stdout = %q and the last tail = %q, want both to be %q", got, tail, said)
			}
		})
	}
}

// subagentEnds answers every way the spawn a call opened was written as failed,
// with the entry that says so.
func subagentEnds(entries []*storev1.StoreEntry, call string) (ends []*conversationv1.AgentSubagentFailure, books []string) {
	for _, entry := range entriesKeyed(entries, "activity:"+call) {
		line := entry.GetAgentUpdate().GetServeableFrame()
		if failure := mockActivityOf(line).GetSubagent().GetFailure(); failure != nil {
			ends = append(ends, failure)
			books = append(books, line.GetPageAgentId().GetValue())
		}
	}
	return ends, books
}

func TestABackgroundAgentEndsOnTheUnitThatSpawnedIt(t *testing.T) {
	tests := []struct {
		name string
		end  func(t *testing.T, h *harness, transcript, spool string)
		want func(*conversationv1.AgentSubagentFailure) bool
	}{
		{
			name: "lost, when its spool goes silent",
			end: func(t *testing.T, h *harness, _, spool string) {
				h.spoolSays(t, spool, corpusText(t, "sidechain/agent-"+corpusSubagentFile+".jsonl"))
				h.advance(stale.DefaultAgentSilence)
				h.sc.sweep()
			},
			want: func(f *conversationv1.AgentSubagentFailure) bool {
				return f.GetStoppedByUser() == nil && lostArm(f.GetLost()) == "went_silent"
			},
		},
		{
			name: "stopped by the user, on a TaskStop",
			end: func(t *testing.T, h *harness, transcript, _ string) {
				h.growRecords(t, transcript, h.taskStop(t, detachedSession, corpusAsyncTask, "local_agent")...)
				h.readAll()
			},
			want: func(f *conversationv1.AgentSubagentFailure) bool { return f.GetStoppedByUser() != nil },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			spool := h.spoolPath(corpusAsyncTask)
			transcript := h.transcript(t, detachedSession, linesOf(t, h.agentLaunch(t, detachedSession, corpusAsyncTask, capturedBash1, spool)...)...)
			h.begin(t)

			// Act.
			tc.end(t, h, transcript, spool)

			// Assert: the spawning agent's book holds it, and no shell row does.
			ends, books := subagentEnds(h.store.entries(), capturedBash1)
			if len(ends) != 1 || !tc.want(ends[0]) {
				t.Fatalf("the spawn's failures = %v, want the one", ends)
			}
			if books[0] != detachedSession {
				t.Errorf("the spawn ended in book %q, want its spawner's %q", books[0], detachedSession)
			}
			for _, key := range upsertKeys(h.store.entries()) {
				if strings.HasPrefix(key, "bash:") {
					t.Errorf("an agent's end wrote the shell row %s", key)
				}
			}
		})
	}
}
