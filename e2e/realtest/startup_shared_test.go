//go:build realtest

package realtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// WHAT THE THREE REALTESTS SHARE: the run's setup, the cold launch and its
// startup, the waits, the key presses and the harvest that closes every run.
//
// Every log record, elisp function and binding they rely on is read from
// relies.json (relies.go), never spelled here.

const (
	runGateEnv = "ZETTEL_REALTEST"
	socketEnv  = "ZETTEL_REALTEST_EMACS_SOCKET"
	outEnv     = "ZETTEL_REALTEST_OUT"
)

// Every bound is two to three times a measured time, or says it has none. The
// startup times are from the module's central log, 2026-12-20 to 2026-12-25
// (budgets.go).
const (
	// serverCeiling bounds `open` to an answering Emacs server, which starts
	// during init: healthy init max 4.7s. 2.1x.
	serverCeiling = 10 * time.Second
	// startupCeiling bounds the launch to the report naming every tab: healthy
	// max 9.97s, reported one second later. 2.3x.
	startupCeiling = 25 * time.Second
	// firstPageCeiling bounds the wait for the landed page's paint after that.
	// NOT MEASURED: no log held the milestone on 2026-12-26.
	firstPageCeiling = 60 * time.Second
	// switchCeiling bounds a switch chord to its switch completing: healthy
	// max 0.72s over 86 switches in the workspace logs, 2026-12-20..26. 2.8x.
	// It also bounds the composer taking focus and evil changing state, which
	// NOTHING MEASURES and which are no slower than a switch.
	switchCeiling = 2 * time.Second
	// pollEvery is how often a wait reads again.
	pollEvery = 200 * time.Millisecond
)

// run is one realtest's setup: the owner's home, the run directory, the
// channel to Emacs, the state database's workspaces and the log snapshot.
type run struct {
	home     string
	stateDir string
	dir      string
	client   *Client
	open     []Workspace
	env      Env
	sources  []Source
	snapshot Snapshot
	started  time.Time
	manifest Manifest
}

// beginRun gates the test on bin/realtest.sh and reads the world it starts in.
func beginRun(ctx context.Context, t *testing.T, slug, title string) *run {
	t.Helper()
	if os.Getenv(runGateEnv) != "1" {
		t.Skipf("%s drives the owner's real editor and runs only through bin/realtest.sh, which sets %s=1",
			title, runGateEnv)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("resolve the owner's home directory: %v", err)
	}
	r := &run{home: home, stateDir: ownerHome(home).State(), dir: os.Getenv(outEnv)}
	if r.dir == "" {
		r.dir = filepath.Join(r.stateDir, "realtest", fmt.Sprintf("%s-%s", slug, time.Now().Format("20060102-150405")))
	}
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		t.Fatalf("create the run directory %s: %v", r.dir, err)
	}
	socket := os.Getenv(socketEnv)
	if socket == "" {
		socket = filepath.Join(os.TempDir(), fmt.Sprintf("emacs%d", os.Getuid()), "server")
	}
	r.client = &Client{Socket: socket, Scratch: r.dir}
	r.open, _, err = ReadWorkspaces(ctx, StateDBPath(r.stateDir))
	if err != nil {
		t.Fatalf("read the workspaces the state database holds: %v", err)
	}
	r.env = RealEnv(home, r.open)
	r.sources, err = EnumerateSources(r.env)
	if err != nil {
		t.Fatalf("enumerate the logs to harvest: %v", err)
	}
	r.started = time.Now()
	r.snapshot = TakeSnapshot(r.sources)
	r.manifest = Manifest{Title: title, Started: r.started, Workspaces: r.open}
	return r
}

func (r *run) note(t *testing.T, format string, args ...any) {
	t.Helper()
	note := fmt.Sprintf(format, args...)
	r.manifest.Notes = append(r.manifest.Notes, note)
	t.Log(note)
}

// records is every record the run's logs gained. The sources are enumerated
// again each time, for a sink can appear after the run began.
func (r *run) records(t *testing.T) []record {
	t.Helper()
	sources, err := EnumerateSources(r.env)
	if err != nil {
		t.Fatalf("enumerate the logs: %v", err)
	}
	records, err := recordsSince(sources, r.snapshot, r.started)
	if err != nil {
		t.Fatalf("read the run's records: %v", err)
	}
	return records
}

// await polls done until it answers true or bound passes, and answers which.
func await(ctx context.Context, bound time.Duration, done func() bool) bool {
	deadline := time.Now().Add(bound)
	for {
		if done() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(pollEvery):
		}
	}
}

// read evaluates form and decodes its answer into out, failing the run when it
// cannot.
func (r *run) read(ctx context.Context, t *testing.T, out any, form string) {
	t.Helper()
	raw, err := r.client.Read(ctx, form)
	if err != nil {
		t.Fatalf("read %s from Emacs: %v", form, err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("Emacs answered %s to %s, which does not decode: %v", raw, form, err)
	}
}

// coldStart launches the app in the background and waits for its server.
func (r *run) coldStart(ctx context.Context, t *testing.T) Launch {
	t.Helper()
	if r.client.Alive(ctx) {
		t.Fatalf("an Emacs is already answering %s. A cold start starts the process itself, and bin/realtest.sh "+
			"is what quits a standing editor, after the backups and only with ZETTEL_REALTEST_TAKEOVER=1",
			r.client.Socket)
	}
	launch, err := LaunchOpenBackground(ctx)
	if err != nil {
		t.Fatalf("cold start: %v", err)
	}
	if !await(ctx, serverCeiling, func() bool { return r.client.Alive(ctx) }) {
		t.Fatalf("no Emacs server answered %s within %s of the launch", r.client.Socket, serverCeiling)
	}
	if err := launch.ObserveFocus(ctx); err != nil {
		t.Fatalf("read which application is frontmost after the launch: %v", err)
	}
	return launch
}

// awaitStartup waits for the startup's reports and answers its measurements,
// failing for every milestone none named.
func (r *run) awaitStartup(ctx context.Context, t *testing.T) []Measurement {
	t.Helper()
	var milestones map[PhaseName]time.Duration
	held := func(phase PhaseName) func() bool {
		return func() bool {
			milestones = startupMilestones(r.records(t))
			_, ok := milestones[phase]
			return ok
		}
	}
	if !await(ctx, startupCeiling, held(PhaseAllTabs)) {
		t.Errorf("no startup report named %s within %s", PhaseAllTabs, startupCeiling)
	} else if !await(ctx, firstPageCeiling, held(PhaseFirstPage)) {
		t.Errorf("no startup report named %s within %s of every tab (the bound is not measured)",
			PhaseFirstPage, firstPageCeiling)
	}
	measurements := measureStartup(milestones)
	for _, m := range measurements {
		if m.Note != "" {
			t.Errorf("phase %s: %s", m.Phase, m.Note)
			continue
		}
		t.Logf("phase %-16s %s from the process's start", m.Phase, m.Elapsed)
	}
	return measurements
}

// refuseUnguarded stops the run when any process of the stack could call the
// real vendor: Emacs itself (which runs `claude -p` for prompt summaries when
// it is up), the serving daemon, and every shim and shim helper.
func (r *run) refuseUnguarded(ctx context.Context, t *testing.T) {
	t.Helper()
	pid, serving, err := daemonPID(r.stateDir)
	if err != nil {
		t.Fatalf("name the serving daemon: %v", err)
	}
	// A stopped daemon can leave its address file behind.
	if !serving || errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		pid = 0
	}
	listing, err := processListing(ctx)
	if err != nil {
		t.Fatalf("check the vendor guard: %v", err)
	}
	unguarded := unguardedProcesses(listing, pid, r.stateDir, filepath.Join(filepath.Dir(r.stateDir), "bin"))
	if r.client.Alive(ctx) {
		emacs, err := r.client.ReadInt(ctx, `(emacs-pid)`)
		if err != nil {
			t.Fatalf("read the Emacs pid: %v", err)
		}
		env, err := ProcessEnvironment(ctx, emacs)
		if err != nil {
			t.Fatalf("read the Emacs environment: %v", err)
		}
		if env[vendorGuardEnv] == "" {
			unguarded = append(unguarded, fmt.Sprintf("emacs pid %d", emacs))
		}
	}
	if len(unguarded) > 0 {
		t.Fatalf("refusing: these processes do not carry %s, so a prompt could reach the real vendor: %s",
			vendorGuardEnv, strings.Join(unguarded, ", "))
	}
}

// keyDriver builds the key helper against the standing Emacs.
func (r *run) keyDriver(ctx context.Context, t *testing.T) *KeyDriver {
	t.Helper()
	pid, err := r.client.ReadInt(ctx, `(emacs-pid)`)
	if err != nil {
		t.Fatalf("read the Emacs pid for the key driver: %v", err)
	}
	driver := &KeyDriver{Pid: pid, Scratch: r.dir, Client: r.client, KeepFocus: sweepHoldsFocus()}
	if err := driver.Build(ctx); err != nil {
		t.Fatalf("no key can be pressed, and there is no elisp fallback: %v", err)
	}
	return driver
}

// frontmost is the application holding the desktop's focus.
func (r *run) frontmost(ctx context.Context, t *testing.T) string {
	t.Helper()
	app, err := FrontmostApp(ctx)
	if err != nil {
		t.Fatalf("read the frontmost application: %v", err)
	}
	return app
}

// judgeFocus reports where focus ended after the keys named what, pressed from
// before, and fails the run when that is a finding.
func (r *run) judgeFocus(ctx context.Context, t *testing.T, driver *KeyDriver, what, before string) {
	t.Helper()
	note, finding := focusAfterPressesNote(what, driver.KeepFocus, before, r.frontmost(ctx, t))
	r.note(t, "%s", note)
	if finding {
		t.Errorf("%s", note)
	}
}

// press posts chords one at a time, stopping the run at the first that Emacs's
// own recent keys do not hold.
func (r *run) press(ctx context.Context, t *testing.T, driver *KeyDriver, chords ...Chord) {
	t.Helper()
	for _, chord := range chords {
		if err := driver.Press(ctx, chord); err != nil {
			t.Fatalf("press %s (%s): %v", chord.Emacs, chord.Why, err)
		}
		keys, err := RecentKeys(ctx, r.client)
		if err != nil {
			t.Fatalf("read (recent-keys) after %s: %v", chord.Emacs, err)
		}
		if !strings.Contains(keys, chord.recorded()) {
			t.Fatalf("pressed %s and Emacs's (recent-keys) does not hold %s; it ends: %s",
				chord.Emacs, chord.recorded(), tail(keys, 120))
		}
		r.manifest.Notes = append(r.manifest.Notes, driver.DrainNotes()...)
	}
}

// finish harvests the run's window, writes the manifest and fails the run for
// every budget breach and every finding.
func (r *run) finish(ctx context.Context, t *testing.T) {
	t.Helper()
	r.manifest.Ended = time.Now()
	sources, err := EnumerateSources(r.env)
	if err != nil {
		t.Fatalf("enumerate the logs after the run: %v", err)
	}
	harvest, err := HarvestSources(sources, r.snapshot, Window{Start: r.started, End: r.manifest.Ended}, r.open)
	if err != nil {
		t.Fatalf("harvest the logs: %v", err)
	}
	r.manifest.Findings = harvest.Findings
	r.manifest.InfoCounts = harvest.InfoCounts
	if messages, err := r.client.Messages(ctx); err != nil {
		t.Errorf("Emacs's *Messages* buffer could not be harvested: %v", err)
	} else {
		r.manifest.Findings = append(r.manifest.Findings, HarvestMessages(messages, 0, r.open)...)
		if err := os.WriteFile(filepath.Join(r.dir, "Messages.txt"), []byte(messages), 0o644); err != nil {
			t.Fatalf("preserve the *Messages* buffer: %v", err)
		}
	}
	sortFindings(r.manifest.Findings)
	path, err := r.manifest.Write(r.dir)
	if err != nil {
		t.Fatalf("write the run manifest: %v", err)
	}
	t.Logf("manifest: %s", path)
	for _, breach := range r.manifest.BudgetBreaches {
		t.Errorf("%s", breach)
	}
	if len(r.manifest.Findings) > 0 {
		t.Errorf("the log harvest found %d warning(s), error(s) or non-record(s) inside the run window; every one "+
			"is in %s, verbatim. There is no allowlist (docs/REALTEST-PLAN.md).", len(r.manifest.Findings), path)
	}
}
