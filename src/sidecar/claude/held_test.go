package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/shim-claude-sidecar/internal/discover"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/storeclient"
	"zettel/shim-claude-sidecar/internal/tail"
)

func TestUnownedSpoolIsHeldNotTailed(t *testing.T) {
	// Arrange: a spool nobody has claimed.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "hello\n")

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert: tailing it would mean inventing an owner or reading the spool
	// path's runtime id as an identity.
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("an unclaimed spool was tailed")
	}
}

func TestUnownedSpoolIsRetainedAcrossRescans(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "hello\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act: the spawning call arrives on a later pass.
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.rescan()

	// Assert: it was held, never dropped, so it is tailed the moment it is
	// claimed.
	watched, ok := h.sc.watchers[spool]
	if !ok {
		t.Fatal("a held spool was not picked up once its owner arrived")
	}
	if watched.target.WorkspaceDir != "/workspace" || watched.target.WorkspaceID != "workspace-id" || watched.target.ClaudeSessionID != "session-1" {
		t.Fatalf("spool attribution = %+v, want the spawning transcript's workspace and session", watched.target)
	}
}

func TestAnAgedUnownedSpoolIsNotRead(t *testing.T) {
	// Arrange: a spool whose owner never arrives.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "hello\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act.
	h.advance(UnownedSpoolWindow)
	h.sc.rescan()

	// Assert: nothing renders an unclaimed spool, so nothing reads it.
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("an aged unclaimed spool was tailed; nothing renders it")
	}
}

func TestAnAgedUnownedSpoolWritesNothingToTheStore(t *testing.T) {
	tests := []struct {
		name string
		task string
		// booted is when the machine last started, from when the spool was
		// written.
		booted time.Duration
	}{
		{name: "a shell's", task: "b1", booted: -time.Hour},
		{name: "a workflow's", task: "ww0dfgg1i", booted: -time.Hour},
		{name: "a shell's from before the machine started", task: "b1", booted: time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the spool keeps growing after its window lapsed, as a
			// test log does.
			h := newHarness(t, &fakeStore{})
			booted := h.clock.Add(tc.booted).UnixMilli()
			h.sc.bootTimeMs = func() int64 { return booted }
			spool := h.spoolFile(t, tc.task, "hello\n")
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}
			h.advance(UnownedSpoolWindow)
			h.sc.rescan()
			h.sc.sweep()
			h.requireOnce(t, "hold-expired", "")
			held := len(h.ops(t, "hold-spool"))

			// Act.
			h.write(t, spool, "hello\nmore\n")
			h.rescanAndRead()
			h.sc.sweep()

			// Assert: held again, and not a residue row, a shape or a cursor.
			if again := len(h.ops(t, "hold-spool")); again <= held {
				t.Errorf("the hold was stated %d time(s) and %d after another rescan, want it restated", held, again)
			}
			if h.store.writeCalls != 0 {
				t.Errorf("an unclaimed spool cost %d store write(s), want none", h.store.writeCalls)
			}
			h.requireNone(t, "lost-policy", "")
			h.requireNone(t, "lost-terminal", "")
		})
	}
}

func TestALapsedSpoolIsReadFromItsStartOnceClaimed(t *testing.T) {
	// Arrange: the window lapses first; the launch is read afterwards, as it
	// is when a restart catches up on a backlog.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "hello\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.advance(UnownedSpoolWindow)
	h.sc.rescan()

	// Act.
	h.sc.TaskSpawned("b1", "call-1", "agent-1", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	h.sc.rescan()

	// Assert: it is claimed as the shell run it is, not left to residue.
	watched, ok := h.sc.watchers[spool]
	if !ok {
		t.Fatal("a lapsed spool was not read once a launch claimed it")
	}
	if watched.target.Kind != tail.KindShellSpool {
		t.Fatalf("kind = %s, want the shell spool it was claimed as", watched.target.Kind)
	}
}

func TestAnAgedUnownedSpoolIsStatedOnce(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.spoolFile(t, "b1", "hello\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.advance(UnownedSpoolWindow)

	// Act.
	h.sc.rescan()
	h.sc.rescan()

	// Assert.
	if got := strings.Count(h.logText(), `"message":"spool unclaimed after`); got != 1 {
		t.Fatalf("the lapse was stated %d times, want once", got)
	}
}

func TestAnAgedUnownedSpoolStatesItsPathAndReason(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.advance(time.Second)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.advance(time.Second)
	spool := h.spoolFile(t, "b1", "hello\n")
	h.sc.rescan()
	h.advance(UnownedSpoolWindow)

	// Act.
	h.sc.rescan()

	// Assert.
	rec := h.requireOnce(t, "hold-expired", "info")
	if got := ctxString(t, rec, "path"); got != spool {
		t.Fatalf("path = %q, want %q", got, spool)
	}
	if got := ctxString(t, rec, "reason"); got != reasonSpoolUnclaimed {
		t.Fatalf("reason = %q, want %q", got, reasonSpoolUnclaimed)
	}
}

func TestAClaimedSpoolStatesTheClaim(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "hello\n")
	h.sc.TaskSpawned("b1", "call-1", "agent-1", "", false, "/workspace", "workspace-id", "session-1", noLaunch)

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert: the decision to read it names the file and the call.
	rec := h.requireOnce(t, "spool-claim", "info")
	if got := ctxString(t, rec, "path"); got != spool {
		t.Fatalf("path = %q, want %q", got, spool)
	}
	if got := ctxString(t, rec, "activity_id"); got != "call-1" {
		t.Fatalf("activity_id = %q, want call-1", got)
	}
	if reason, stated := rec.Context["reason"]; stated {
		t.Fatalf("reason = %v, want none: the spool was never held", reason)
	}
}

func TestSpoolsNothingRendersAreNeverRead(t *testing.T) {
	tests := []struct {
		name       string
		arrange    func(t *testing.T, h *harness) string
		wantReason string
	}{
		{
			name: "an unrecognized task-id prefix",
			arrange: func(t *testing.T, h *harness) string {
				return h.spoolFile(t, "q1", "hello\n")
			},
			wantReason: reasonUnrecognizedPrefix,
		},
		{
			name: "an agent spool linking a transcript not written yet",
			arrange: func(t *testing.T, h *harness) string {
				return h.danglingAgentSpool(t, "a1")
			},
			wantReason: reasonTranscriptSymlink,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: claimed, so only the skip rule can keep it unread.
			h := newHarness(t, &fakeStore{})
			spool := tc.arrange(t, h)
			h.sc.TaskSpawned(strings.TrimSuffix(filepath.Base(spool), ".output"), "call-1", "agent-1", "", true, "/workspace", "workspace-id", "session-1", noLaunch)

			// Act.
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}

			// Assert.
			if _, watched := h.sc.watchers[spool]; watched {
				t.Fatal("a spool nothing renders was tailed")
			}
			rec := h.requireOnce(t, "spool-skip", "info")
			if got := ctxString(t, rec, "reason"); got != tc.wantReason {
				t.Fatalf("reason = %q, want %q", got, tc.wantReason)
			}
			if got := ctxString(t, rec, "path"); got != spool {
				t.Fatalf("path = %q, want %q", got, spool)
			}
		})
	}
}

func TestASkippedSpoolIsStatedOnce(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	h.spoolFile(t, "q1", "hello\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act: every rescan re-resolves every unwatched spool.
	h.sc.rescan()

	// Assert.
	h.requireOnce(t, "spool-skip", "info")
}

func TestAnAgentSpoolThatIsItsOwnFileIsStillRead(t *testing.T) {
	// Arrange: an a* spool that is NOT a link holds the only copy the reader
	// can prove, so the skip rule leaves it to its claim.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "a1", promptLine+"\n")
	h.sc.TaskSpawned("a1", "call-1", "agent-1", "", true, "/workspace", "workspace-id", "session-1", noLaunch)

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert.
	if _, watched := h.sc.watchers[spool]; !watched {
		t.Fatal("a claimed agent spool that is a regular file was not read")
	}
}

func TestAnAgentSpoolThatCannotBeExaminedIsNotRead(t *testing.T) {
	// Arrange: an agent spool target whose parent directory cannot be searched,
	// so whether it is a link cannot be established.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "a1", "x\n")
	dir := filepath.Dir(spool)
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	target := discover.Target{Path: spool, Kind: tail.KindAgentTranscript, TaskID: "a1"}

	// Act.
	_, _, skip, ok := h.sc.unrenderedSpool(target)

	// Assert: not read this pass, and said so at warn.
	if ok || skip {
		t.Fatalf("ok=%t skip=%t, want the examination refused", ok, skip)
	}
	h.requireOnce(t, "spool-skip", "warn")
}

// readGuards are the two questions about a file whose failed read is stated once
// per path and cause.
var readGuards = []struct {
	name, operation string
	ask             func(*sidecar, discover.Target)
}{
	{name: "whether a spool is a link", operation: "spool-skip", ask: func(s *sidecar, target discover.Target) {
		s.unrenderedSpool(target)
	}},
	{name: "which file it is", operation: "watch", ask: func(s *sidecar, target discover.Target) {
		s.identityToWatch(target, target)
	}},
}

func TestAFileWhoseDirectoryIsAFileNowIsGoneAndNoFailedRead(t *testing.T) {
	for _, guard := range readGuards {
		t.Run(guard.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			spool := h.spoolFile(t, "a1", "x\n")
			fileInPlaceOf(t, filepath.Dir(spool))

			// Act.
			guard.ask(h.sc, discover.Target{Path: spool, Kind: tail.KindAgentTranscript, TaskID: "a1"})

			// Assert.
			h.requireNone(t, guard.operation, "warn")
			if len(h.sc.held.unexamined)+len(h.sc.held.unidentified) != 0 {
				t.Fatalf("failed reads = %v and %v, want none", h.sc.held.unexamined, h.sc.held.unidentified)
			}
		})
	}
}

// setMode changes one path's permissions.
func setMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

func TestEveryFileUnderAnUnreadableDirectoryIsWarnedAboutOnce(t *testing.T) {
	const files, rounds = 5, 4
	for _, tt := range readGuards {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, &fakeStore{})
			var targets []discover.Target
			for n := range files {
				task := fmt.Sprintf("a%d", n)
				targets = append(targets, discover.Target{Path: h.spoolFile(t, task, "x\n"), Kind: tail.KindAgentTranscript, TaskID: task})
			}
			dir := filepath.Dir(targets[0].Path)
			setMode(t, dir, 0)
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

			// Act.
			for range rounds {
				for _, target := range targets {
					tt.ask(h.sc, target)
				}
			}

			// Assert.
			warned := map[string]int{}
			for _, record := range h.opsAt(t, tt.operation, "warn") {
				warned[ctxString(t, record, "path")]++
			}
			for _, target := range targets {
				if warned[target.Path] != 1 {
					t.Fatalf("%s was warned about %d time(s) in %d rounds, want once; all: %v", target.Path, warned[target.Path], rounds, warned)
				}
			}
			if got, want := len(h.opsAt(t, tt.operation, "debug")), files*(rounds-1); got != want {
				t.Fatalf("%d repeat(s) stated at debug, want %d", got, want)
			}
		})
	}
}

func TestAFailedReadIsWarnedAboutAgainOnlyWhenItIsNew(t *testing.T) {
	// deny is what every case starts and ends with: the file's directory cannot
	// be searched.
	deny := func(t *testing.T, _ *harness, path string) { setMode(t, filepath.Dir(path), 0) }
	allow := func(t *testing.T, path string) { setMode(t, filepath.Dir(path), 0o755) }
	tests := []struct {
		name string
		// between happens after the first failure, and is followed by a question.
		between func(t *testing.T, h *harness, path string)
		// again puts the failure asked about last in place.
		again func(t *testing.T, h *harness, path string)
		want  int
	}{
		{name: "the same failure", between: func(*testing.T, *harness, string) {}, again: deny, want: 1},
		{name: "another cause", between: func(*testing.T, *harness, string) {}, again: func(t *testing.T, _ *harness, path string) {
			allow(t, path)
			dir := filepath.Dir(path)
			if err := os.Rename(dir, dir+".aside"); err != nil {
				t.Fatalf("moving %s aside: %v", dir, err)
			}
			// Not a file in its place: nothing can exist beneath one, so that
			// would say the path is gone, which is no failure.
			if err := os.Symlink(dir, dir); err != nil {
				t.Fatalf("putting a link to itself at %s: %v", dir, err)
			}
		}, want: 2},
		{name: "after it could be read", between: func(t *testing.T, _ *harness, path string) { allow(t, path) }, again: deny, want: 2},
		{name: "after it was gone", between: func(t *testing.T, _ *harness, path string) {
			allow(t, path)
			if err := os.Remove(path); err != nil {
				t.Fatalf("removing %s: %v", path, err)
			}
		}, again: func(t *testing.T, h *harness, path string) {
			h.write(t, path, "x\n")
			deny(t, h, path)
		}, want: 2},
	}
	for _, guard := range readGuards {
		for _, tt := range tests {
			t.Run(guard.name+"/"+tt.name, func(t *testing.T) {
				// Arrange.
				h := newHarness(t, &fakeStore{})
				path := h.spoolFile(t, "a1", "x\n")
				target := discover.Target{Path: path, Kind: tail.KindAgentTranscript, TaskID: "a1"}
				t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o755) })
				deny(t, h, path)
				guard.ask(h.sc, target)
				tt.between(t, h, path)
				guard.ask(h.sc, target)
				tt.again(t, h, path)

				// Act.
				guard.ask(h.sc, target)

				// Assert.
				if got := len(h.opsAt(t, guard.operation, "warn")); got != tt.want {
					t.Fatalf("warned %d time(s), want %d", got, tt.want)
				}
			})
		}
	}
}

func TestAFailedReadOfAFileNoScanFindsAnyMoreIsForgotten(t *testing.T) {
	for _, tt := range readGuards {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: two files fail, and a scan then finds only one of them.
			h := newHarness(t, &fakeStore{})
			kept := discover.Target{Path: h.spoolFile(t, "a1", "x\n"), Kind: tail.KindAgentTranscript, TaskID: "a1"}
			gone := discover.Target{Path: h.spoolFile(t, "a2", "x\n"), Kind: tail.KindAgentTranscript, TaskID: "a2"}
			dir := filepath.Dir(kept.Path)
			setMode(t, dir, 0)
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			tt.ask(h.sc, kept)
			tt.ask(h.sc, gone)

			// Act.
			h.sc.pruneDormant([]discover.Target{kept})
			tt.ask(h.sc, kept)
			tt.ask(h.sc, gone)

			// Assert: only the forgotten one's failure is new.
			warned := h.opsAt(t, tt.operation, "warn")
			if len(warned) != 3 || ctxString(t, warned[2], "path") != gone.Path {
				t.Fatalf("%d warning(s), want the third to be a second one about %s", len(warned), gone.Path)
			}
		})
	}
}

func TestRescansWarnOnceAboutEachFileUnderAnUnreadableDirectory(t *testing.T) {
	names := []string{"a1", "a2", "a3"}
	tests := []struct {
		name, operation string
		// arrange writes one file per name into one directory, and answers their
		// paths and the workspaces whose shims start once it is unreadable.
		arrange func(t *testing.T, h *harness) (paths, starting []string)
	}{
		{name: "agent spools", operation: "spool-skip", arrange: func(t *testing.T, h *harness) (paths, starting []string) {
			for _, name := range names {
				paths = append(paths, h.spoolFile(t, name, "x\n"))
			}
			return paths, nil
		}},
		{name: "transcripts not watched yet", operation: "watch", arrange: func(t *testing.T, h *harness) (paths, starting []string) {
			for _, name := range names {
				starting = append(starting, h.closedWorkspace(t, "sess-"+name))
				paths = append(paths, h.inactiveTranscript(t, "sess-"+name, promptLine))
			}
			return paths, starting
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a scan finds the files, and then their directory cannot be
			// searched, so every rescan offers what the last listing held.
			h := newHarness(t, &fakeStore{})
			paths, starting := tt.arrange(t, h)
			if err := h.sc.beginCycle(); err != nil {
				t.Fatalf("beginCycle: %v", err)
			}
			dir := filepath.Dir(paths[0])
			setMode(t, dir, 0)
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			for _, key := range starting {
				h.hold(t, key)
			}

			// Act.
			h.sc.rescan()
			h.sc.rescan()
			h.sc.rescan()

			// Assert.
			var warned []string
			for _, record := range h.opsAt(t, tt.operation, "warn") {
				warned = append(warned, ctxString(t, record, "path"))
			}
			slices.Sort(warned)
			if !slices.Equal(warned, paths) {
				t.Fatalf("three rescans warned about %v, want each of %v once", warned, paths)
			}
		})
	}
}

func TestAnAgentSpoolGoneBeforeItsExaminationIsNotRead(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	target := discover.Target{Path: filepath.Join(h.spool, "claude-501", "proj", "runtime-sess", "tasks", "a9.output"), Kind: tail.KindAgentTranscript, TaskID: "a9"}

	// Act.
	reason, _, skip, ok := h.sc.unrenderedSpool(target)

	// Assert.
	if !ok || !skip || reason != reasonSpoolVanished {
		t.Fatalf("reason=%q skip=%t ok=%t, want a vanished spool skipped", reason, skip, ok)
	}
}

func TestAConfigRootTargetNeedsNoOwner(t *testing.T) {
	// Arrange: the transcript IS its session's record.
	h := newHarness(t, &fakeStore{})
	path := h.transcript(t, "sess-1", promptLine)

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("a session transcript was held for an owner it names itself")
	}
}

func TestAZeroHoldWindowKeepsTheDefault(t *testing.T) {
	// Arrange: zero is how the caller says "unset".
	log := logging.New(io.Discard, io.Discard).With(logging.Context{Component: "held-test"})

	// Act.
	held := newHeldSpools(0, log)

	// Assert.
	if held.window != UnownedSpoolWindow {
		t.Fatalf("hold window = %s, want the default %s", held.window, UnownedSpoolWindow)
	}
}

func TestAConfiguredHoldWindowReplacesTheDefault(t *testing.T) {
	// Arrange.
	log := logging.New(io.Discard, io.Discard).With(logging.Context{Component: "held-test"})

	// Act.
	held := newHeldSpools(15*time.Millisecond, log)

	// Assert.
	if held.window != 15*time.Millisecond {
		t.Fatalf("hold window = %s, want the configured 15ms", held.window)
	}
}

// backlogGap is how far the fake clock is advanced between writing a fixture and
// the first production cycle, so the fixture's mtime is comfortably before the
// process-start boundary and reads as pre-existing backlog.
const backlogGap = 5 * time.Minute

func TestStartupCatchUpSummarizesABacklogOfUnclaimedSpools(t *testing.T) {
	// Arrange: three spools already on disk before the sidecar starts, none of
	// which any transcript will ever claim.
	h := newHarness(t, &fakeStore{})
	for _, task := range []string{"b1", "b2", "b3"} {
		h.spoolFile(t, task, "orphaned\n")
	}
	h.advance(backlogGap)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act: the hold window lapses for the whole backlog on one rescan.
	h.advance(UnownedSpoolWindow)
	h.sc.rescan()

	// Assert: one summary at info naming the count, not three per-spool warnings.
	rec := h.requireOnce(t, "catchup-summary", "info")
	if got := ctxString(t, rec, "reason"); got != "spool_unclaimed" {
		t.Fatalf("summary reason = %q, want spool_unclaimed", got)
	}
	if got := ctxInt(t, rec, "repeat_count"); got != 3 {
		t.Fatalf("summary repeat_count = %d, want 3", got)
	}
	if got := len(h.opsAt(t, "hold-expired", "info")); got != 0 {
		t.Fatalf("catch-up stated %d per-spool hold-expiry records, want none", got)
	}
}

func TestABacklogSpoolsLapseIsStatedAtDebugNotInfo(t *testing.T) {
	// Arrange: one pre-existing unclaimed spool.
	h := newHarness(t, &fakeStore{})
	h.spoolFile(t, "b1", "orphaned\n")
	h.advance(backlogGap)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act.
	h.advance(UnownedSpoolWindow)
	h.sc.rescan()

	// Assert: nothing is silenced — the lapse is still stated, at debug.
	if got := len(h.opsAt(t, "hold-expired", "debug")); got != 1 {
		t.Fatalf("the backlog lapse was stated at debug %d times, want once", got)
	}
}

func TestASpoolThatAppearsAfterCatchUpIsStatedPerItem(t *testing.T) {
	// Arrange: the sidecar is already running when the spool appears.
	h := newHarness(t, &fakeStore{})
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.advance(time.Second)
	h.spoolFile(t, "b1", "appeared while running\n")
	h.sc.rescan()

	// Act: its window lapses.
	h.advance(UnownedSpoolWindow)
	h.sc.rescan()

	// Assert: a newly-arising unclaimed spool is stated per file, at INFO —
	// the not-rendered-so-not-read rule working.
	h.requireOnce(t, "hold-expired", "info")
	if got := len(h.opsAt(t, "catchup-summary", "")); got != 0 {
		t.Fatalf("a steady-state spool produced %d catch-up summaries, want none", got)
	}
}

func TestAnEmptySpoolBacklogEmitsNoSummary(t *testing.T) {
	// Arrange: nothing unclaimed on disk.
	h := newHarness(t, &fakeStore{})
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act.
	h.advance(UnownedSpoolWindow)
	h.sc.rescan()

	// Assert.
	if got := len(h.opsAt(t, "catchup-summary", "")); got != 0 {
		t.Fatalf("an empty spool backlog emitted %d summaries, want none", got)
	}
}

// unresolvableTranscript writes a session transcript whose only line carries no
// cwd, so workspace attribution cannot be resolved and the transcript is held.
func (h *harness) unresolvableTranscript(t *testing.T, session string) string {
	t.Helper()
	h.activate(t, session)
	path := filepath.Join(h.rootA, "projects", "proj", session+".jsonl")
	h.write(t, path, promptLine+"\n")
	return normalized(path)
}

func TestStartupCatchUpSummarizesUnattributableTranscripts(t *testing.T) {
	// Arrange: two pre-existing transcripts whose workspace cannot be resolved.
	h := newHarness(t, &fakeStore{})
	h.unresolvableTranscript(t, "70000000-0000-4000-8000-000000000001")
	h.unresolvableTranscript(t, "70000000-0000-4000-8000-000000000002")
	h.advance(backlogGap)

	// Act: the first cycle's rescan catches up on the whole backlog at once.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert: one summary at info, not one warning per transcript.
	rec := h.requireOnce(t, "catchup-summary", "info")
	if got := ctxString(t, rec, "reason"); got != "workspace_unattributed" {
		t.Fatalf("summary reason = %q, want workspace_unattributed", got)
	}
	if got := ctxInt(t, rec, "repeat_count"); got != 2 {
		t.Fatalf("summary repeat_count = %d, want 2", got)
	}
	if got := len(h.opsAt(t, "resolve-transcript-workspace", "warn")); got != 0 {
		t.Fatalf("catch-up stated %d per-transcript warnings, want none", got)
	}
}

func TestAnUnattributableTranscriptAfterCatchUpWarnsPerItem(t *testing.T) {
	// Arrange: the sidecar is already running when the transcript appears.
	h := newHarness(t, &fakeStore{})
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.advance(time.Second)
	h.unresolvableTranscript(t, "80000000-0000-4000-8000-000000000001")
	h.sc.rescan()
	h.advance(FirstCWDWindow)

	// Act: the re-check after the first-cwd window lapsed.
	h.sc.rescan()

	// Assert.
	h.requireOnce(t, "resolve-transcript-workspace", "warn")
	if got := len(h.opsAt(t, "catchup-summary", "")); got != 0 {
		t.Fatalf("a steady-state transcript produced %d catch-up summaries, want none", got)
	}
}

func TestStartupCatchUpSummarizesABacklogOfLegacyBookConflicts(t *testing.T) {
	// Arrange: production began AFTER these records were written, so a corrected
	// re-ingest of them is startup catch-up rather than steady state.
	h := newHarness(t, &fakeStore{})
	nowMs := h.clock.UnixMilli()
	h.sc.processStartMs = nowMs + int64(time.Hour/time.Millisecond)

	// Act: the store skipped two legacy book-conflicts, folded across the pass.
	h.sc.noteSkips("/nonexistent/session.jsonl", []storeclient.SkippedEntry{
		{UpsertKey: "activity:msg_1:0", FromBook: "toolu_A", ToBook: "toolu_B"},
		{UpsertKey: "activity:msg_2:0", FromBook: "toolu_A", ToBook: "toolu_B"},
	}, nowMs)
	h.sc.flushCatchupSummaries(nowMs)

	// Assert: one INFO summary naming the count, not two per-entry warnings.
	rec := h.requireOnce(t, "catchup-summary", "info")
	if got := ctxString(t, rec, "reason"); got != "legacy_book_conflict" {
		t.Fatalf("summary reason = %q, want legacy_book_conflict", got)
	}
	if got := ctxInt(t, rec, "repeat_count"); got != 2 {
		t.Fatalf("summary repeat_count = %d, want 2", got)
	}
	if got := len(h.opsAt(t, "book-conflict-skip", "warn")); got != 0 {
		t.Fatalf("catch-up stated %d per-entry skip warnings, want none", got)
	}
}

// --- a transcript that was gone before its first byte -----------------------

// vanishedTranscript names a session transcript that is NOT on disk: the vendor
// session directory was removed between the scan that listed it and the
// attribution read, which is what deleting a session does to every file under it
// at once.
func (h *harness) vanishedTranscript(session string) discover.Target {
	return discover.Target{
		Path:       filepath.Join(h.rootA, "projects", "proj", session+".jsonl"),
		Kind:       tail.KindSessionTranscript,
		ConfigRoot: h.rootA,
		ProjectKey: "proj",
		SessionID:  session,
	}
}

func TestATranscriptGoneBeforeItsFirstByteIsStatedNotWarned(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	target := h.vanishedTranscript("90000000-0000-4000-8000-000000000001")

	// Act.
	if _, ok := h.sc.resolveTranscriptWorkspace(target); ok {
		t.Fatal("a transcript that is not on disk was attributed")
	}

	// Assert.
	h.requireNone(t, "resolve-transcript-workspace", "warn")
	rec := h.requireOnce(t, "resolve-transcript-workspace", "info")
	if got := ctxString(t, rec, "reason"); got != reasonTranscriptVanished {
		t.Fatalf("the record's reason = %q, want %q", got, reasonTranscriptVanished)
	}
}

func TestATranscriptWhoseDirectoryIsAFileNowIsStatedNotWarned(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	target := h.vanishedTranscript("90000000-0000-4000-8000-000000000006")
	h.write(t, filepath.Dir(target.Path), "")

	// Act.
	h.sc.resolveTranscriptWorkspace(target)

	// Assert.
	h.requireNone(t, "resolve-transcript-workspace", "warn")
	rec := h.requireOnce(t, "resolve-transcript-workspace", "info")
	if got := ctxString(t, rec, "reason"); got != reasonTranscriptVanished {
		t.Fatalf("the record's reason = %q, want %q", got, reasonTranscriptVanished)
	}
}

func TestATranscriptGoneBeforeItsFirstByteIsStatedOncePerFile(t *testing.T) {
	// Arrange: a rescan re-checks every discovered transcript each pass.
	h := newHarness(t, &fakeStore{})
	target := h.vanishedTranscript("90000000-0000-4000-8000-000000000002")

	// Act.
	h.sc.resolveTranscriptWorkspace(target)
	h.sc.resolveTranscriptWorkspace(target)

	// Assert.
	h.requireOnce(t, "resolve-transcript-workspace", "info")
}

// noCWDTarget writes a present session transcript that records no cwd and
// answers the target that names it.
func (h *harness) noCWDTarget(t *testing.T, session string) discover.Target {
	t.Helper()
	h.unresolvableTranscript(t, session)
	return discover.Target{
		Path:       filepath.Join(h.rootA, "projects", "proj", session+".jsonl"),
		Kind:       tail.KindSessionTranscript,
		ConfigRoot: h.rootA,
		ProjectKey: "proj",
		SessionID:  session,
	}
}

func TestAPresentTranscriptThatCannotBeAttributedStillWarns(t *testing.T) {
	// Arrange: the file is there and has carried no cwd for a whole first-cwd
	// window, which is the condition an operator must look at.
	h := newHarness(t, &fakeStore{})
	target := h.noCWDTarget(t, "90000000-0000-4000-8000-000000000003")
	h.sc.resolveTranscriptWorkspace(target)
	h.advance(FirstCWDWindow)

	// Act.
	h.sc.resolveTranscriptWorkspace(target)

	// Assert.
	h.requireOnce(t, "resolve-transcript-workspace", "warn")
}

func TestATranscriptWithNoCWDYetIsHeldAtInfoNotWarned(t *testing.T) {
	// Arrange: the vendor's cwd-less queue line is written and the cwd-bearing
	// prompt record is not yet, which is how every session's transcript begins.
	h := newHarness(t, &fakeStore{})
	target := h.noCWDTarget(t, "90000000-0000-4000-8000-000000000004")

	// Act.
	_, ok := h.sc.resolveTranscriptWorkspace(target)

	// Assert.
	if ok {
		t.Fatal("a transcript that records no cwd was attributed")
	}
	h.requireNone(t, "resolve-transcript-workspace", "warn")
	rec := h.requireOnce(t, "resolve-transcript-workspace", "info")
	if got := ctxString(t, rec, "reason"); got != reasonFirstCWDPending {
		t.Fatalf("the record's reason = %q, want %q", got, reasonFirstCWDPending)
	}
}

func TestATranscriptStillWithoutACWDInsideTheWindowIsStatedOnce(t *testing.T) {
	// Arrange: a rescan re-checks the held transcript every pass.
	h := newHarness(t, &fakeStore{})
	target := h.noCWDTarget(t, "90000000-0000-4000-8000-000000000005")
	h.sc.resolveTranscriptWorkspace(target)
	h.advance(FirstCWDWindow - time.Millisecond)

	// Act.
	h.sc.resolveTranscriptWorkspace(target)

	// Assert.
	h.requireNone(t, "resolve-transcript-workspace", "warn")
	h.requireOnce(t, "resolve-transcript-workspace", "info")
}

func TestATranscriptWhoseCWDArrivesInsideTheWindowIsAttributed(t *testing.T) {
	// Arrange: held once with no cwd, then the prompt record lands.
	h := newHarness(t, &fakeStore{})
	target := h.noCWDTarget(t, "90000000-0000-4000-8000-000000000006")
	h.sc.resolveTranscriptWorkspace(target)
	h.write(t, target.Path, promptLine+"\n"+`{"cwd":"/work/repo","type":"user"}`+"\n")

	// Act.
	got, ok := h.sc.resolveTranscriptWorkspace(target)

	// Assert.
	if !ok || got.WorkspaceDir != "/work/repo" {
		t.Fatalf("attribution = (%q, %v), want /work/repo", got.WorkspaceDir, ok)
	}
	h.requireNone(t, "resolve-transcript-workspace", "warn")
}

func TestATranscriptWithoutACWDPastTheWindowIsWarnedOnce(t *testing.T) {
	// Arrange: the window lapsed and the warning was stated.
	h := newHarness(t, &fakeStore{})
	target := h.noCWDTarget(t, "90000000-0000-4000-8000-000000000007")
	h.sc.resolveTranscriptWorkspace(target)
	h.advance(FirstCWDWindow)
	h.sc.resolveTranscriptWorkspace(target)

	// Act: a later rescan re-checks it again.
	h.sc.resolveTranscriptWorkspace(target)

	// Assert.
	h.requireOnce(t, "resolve-transcript-workspace", "warn")
}

// --- a transcript whose cwds do not name its project folder -----------------

// cwdTranscript writes a main transcript into project folder slug of root A,
// one record per cwd, and answers the target that names it.
func (h *harness) cwdTranscript(t *testing.T, slug, session string, cwds ...string) discover.Target {
	t.Helper()
	path := filepath.Join(h.rootA, "projects", slug, session+".jsonl")
	var contents string
	for _, cwd := range cwds {
		contents += `{"cwd":"` + cwd + `","type":"user"}` + "\n"
	}
	h.write(t, path, contents)
	return discover.Target{
		Path: path, Kind: tail.KindSessionTranscript, ConfigRoot: h.rootA, ProjectKey: slug, SessionID: session,
	}
}

func TestATranscriptAttributedToItsFirstCWDIsStatedAtInfo(t *testing.T) {
	// Arrange: neither cwd encodes to the folder the file lives in.
	h := newHarness(t, &fakeStore{})
	target := h.cwdTranscript(t, "proj", "a0000000-0000-4000-8000-000000000001", "/work/iterm-2", "/work/ship-gns")

	// Act.
	got, ok := h.sc.resolveTranscriptWorkspace(target)

	// Assert.
	if !ok || got.WorkspaceDir != "/work/iterm-2" {
		t.Fatalf("attribution = (%q, %v), want the first cwd, never held back", got.WorkspaceDir, ok)
	}
	rec := h.requireOnce(t, "resolve-transcript-workspace", "info")
	if got := ctxString(t, rec, "reason"); got != reasonFirstCWDFallback {
		t.Fatalf("the record's reason = %q, want %q", got, reasonFirstCWDFallback)
	}
}

func TestAFirstCWDFallbackIsStatedOncePerFile(t *testing.T) {
	// Arrange: a rescan re-checks every discovered transcript each pass.
	h := newHarness(t, &fakeStore{})
	target := h.cwdTranscript(t, "proj", "a0000000-0000-4000-8000-000000000002", "/work/iterm-2")

	// Act.
	h.sc.resolveTranscriptWorkspace(target)
	h.sc.resolveTranscriptWorkspace(target)

	// Assert.
	h.requireOnce(t, "resolve-transcript-workspace", "info")
}

func TestATranscriptMatchedToItsProjectFolderStatesNoFallback(t *testing.T) {
	// Arrange: the later cwd encodes to the folder the file lives in.
	h := newHarness(t, &fakeStore{})
	target := h.cwdTranscript(t, "-work-ship-gns", "a0000000-0000-4000-8000-000000000003", "/work/iterm-2", "/work/ship-gns")

	// Act.
	got, ok := h.sc.resolveTranscriptWorkspace(target)

	// Assert.
	if !ok || got.WorkspaceDir != "/work/ship-gns" {
		t.Fatalf("attribution = (%q, %v), want the cwd that encodes to the project folder", got.WorkspaceDir, ok)
	}
	h.requireNone(t, "resolve-transcript-workspace", "info")
}

// heldSummaries is every newly-held count stated at INFO so far.
func (h *harness) heldSummaries(t *testing.T) []logRecord {
	t.Helper()
	return h.opsAt(t, "hold-spool-summary", "info")
}

// spoolsHeldByTheProbe begins a cycle over a tasks directory holding one claimed
// spool, which is what makes the change probe ask that directory, then lets one
// poll tick each find a new unclaimed spool in it.
func spoolsHeldByTheProbe(t *testing.T, h *harness, tasks ...string) {
	t.Helper()
	h.spoolFile(t, "b0", "claimed\n")
	h.sc.TaskSpawned("b0", "call-0", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	for _, task := range tasks {
		h.spoolFile(t, task, "hello\n")
		h.tick()
	}
	if held := len(h.sc.held.firstSeen); held != len(tasks) {
		t.Fatalf("the ticks held %d spool(s), want %d, so this arrangement proves nothing", held, len(tasks))
	}
}

func TestPollTicksThatHoldSpoolsStateNoCount(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})

	// Act.
	spoolsHeldByTheProbe(t, h, "b1", "b2", "b3")

	// Assert.
	if got := h.heldSummaries(t); len(got) != 0 {
		t.Fatalf("poll ticks stated %d count(s) of held spools, want none before the rescan: %v", len(got), got)
	}
}

func TestARescanStatesTheSpoolsHeldSinceTheLastOne(t *testing.T) {
	// Arrange: three ticks each held a spool, and one has been claimed since.
	h := newHarness(t, &fakeStore{})
	spoolsHeldByTheProbe(t, h, "b1", "b2", "b3")
	h.sc.TaskSpawned("b1", "call-1", "", "", false, "/workspace", "workspace-id", "session-1", noLaunch)

	// Act.
	h.sc.rescan()

	// Assert.
	record := h.requireOnce(t, "hold-spool-summary", "info")
	if got := ctxInt(t, record, "repeat_count"); got != 3 {
		t.Fatalf("the rescan counted %d newly held spool(s), want 3", got)
	}
	if !strings.Contains(record.Message, "2 of them still unclaimed") {
		t.Fatalf("the count = %q, want it to say 2 are still unclaimed", record.Message)
	}
}

func TestAnOrderlyShutdownStatesTheUnstatedCount(t *testing.T) {
	// Arrange: two spools were held since the last rescan.
	h := newHarness(t, &fakeStore{})
	spoolsHeldByTheProbe(t, h, "b1", "b2")
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM

	// Act.
	if err := h.sc.runUntilStopped(stop); err != nil {
		t.Fatalf("runUntilStopped: %v", err)
	}

	// Assert.
	record := h.requireOnce(t, "hold-spool-summary", "info")
	if got := ctxInt(t, record, "repeat_count"); got != 2 {
		t.Fatalf("the shutdown counted %d newly held spool(s), want 2", got)
	}
}

func TestEachNewlyHeldSpoolIsStatedAtDebug(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	spool := h.spoolFile(t, "b1", "hello\n")

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Assert.
	record := h.requireOnce(t, "hold-spool", "debug")
	if got := ctxString(t, record, "path"); got != spool {
		t.Fatalf("the hold names %s, want %s", got, spool)
	}
	h.requireNone(t, "hold-spool", "info")
}

func TestARescanWithNoNewlyHeldSpoolStatesNoCount(t *testing.T) {
	// Arrange: the one spool was held and counted by the first rescan.
	h := newHarness(t, &fakeStore{})
	h.spoolFile(t, "b1", "hello\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act.
	h.sc.rescan()

	// Assert: the first rescan's record alone.
	h.requireOnce(t, "hold-spool-summary", "")
}

// TestATranscriptThatReturnsWithItsDirectoryIsFound: a file stood where its
// directory was when it was looked for, and the directory was not looked at then.
func TestATranscriptThatReturnsWithItsDirectoryIsFound(t *testing.T) {
	// Arrange.
	h := newHarness(t, &fakeStore{})
	path := h.unresolvableTranscript(t, "90000000-0000-4000-8000-000000000009")
	dir := filepath.Dir(path)
	h.begin(t)
	h.forget()
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := os.WriteFile(dir, nil, 0o644); err != nil {
		t.Fatalf("writing a file in the directory's place: %v", err)
	}
	h.report(t, path)
	h.settle(t)
	h.requireOnce(t, "resolve-transcript-workspace", "info")

	// Act: the directory comes back, and is first looked at then.
	if err := os.Remove(dir); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := os.Rename(dir+".away", dir); err != nil {
		t.Fatalf("rename: %v", err)
	}
	h.add(t, path, `{"cwd":"/work/repo","type":"user"}`)
	h.report(t, dir)
	h.settle(t)

	// Assert.
	if _, watched := h.sc.watchers[path]; !watched {
		t.Fatal("the transcript is not read before the next rescan")
	}
}
