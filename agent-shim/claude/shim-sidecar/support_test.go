package main

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	sharedlogging "zettel/logging"
	"zettel/logging/clock/clocktest"
	"zettel/logging/repeats/repeatstest"
	storev1 "zettel/proto/store/v1"
	"zettel/proto/store/v1/storev1connect"
	"zettel/protohelpers/keepalivelines/keepalivelinestest"
	"zettel/shim-claude-sidecar/internal/convert"
	"zettel/shim-claude-sidecar/internal/discover"
	"zettel/shim-claude-sidecar/internal/handler"
	"zettel/shim-claude-sidecar/internal/livelock"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/storeclient/settlementtest"

	"connectrpc.com/connect"
)

// currentConversion is the conversion a stored cursor states when this binary
// wrote it: the current version, with nothing left to re-derive. A seeded
// cursor without it reads as a pre-versioning one and starts a heal.
func currentConversion() *storev1.CursorConversion {
	return &storev1.CursorConversion{
		Version: convert.ConversionVersion,
		State:   &storev1.CursorConversion_Current{Current: &storev1.CursorConversionCurrent{}},
	}
}

func TestMain(m *testing.M) {
	if err := os.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// fakeStore answers the sidecar's two verbs and records what it was asked.
// launchSite is handler.LaunchSite for tests whose locals shadow the package.
type launchSite = handler.LaunchSite

// noLaunch is a spawn read with no launch instant: never judged as pre-boot.
var noLaunch = launchSite{}

type fakeStore struct {
	storev1connect.UnimplementedShimStoreHandler

	cursors      []*storev1.CursorState
	cursorsFail  string // non-empty: answer the failure arm
	cursorsCalls int

	writeFail string // non-empty: answer the failure arm
	// writeInvalidField, when set alongside writeFail, answers the
	// invalid_request arm naming this field — the refusal a retry CANNOT help
	// with. Left empty the failure carries the storage_failure arm, which is
	// the recoverable one. A kind-less failure is a separate, deliberately
	// illegal shape: writeKindless.
	writeInvalidField string
	writeKindless     bool
	// refusePath, when set, narrows writeFail to the batches whose cursor names
	// this file, so one file's refusal can be told from the others' success.
	refusePath string
	// writes is every batch sent, and refused which of them this fake did not
	// take; accepted answers the rest.
	writes  []*storev1.EntryBatch
	refused map[*storev1.EntryBatch]bool
	// onWrite runs as each batch is taken, before it is answered.
	onWrite    func()
	writeCalls int

	// writeWedged makes WriteBatch hang until the CALL's context is cancelled,
	// which is what a store that accepted the connection and then stopped
	// answering looks like from here. entered is closed on the first such call
	// so a subject can wait for the wedge instead of sleeping toward it.
	writeWedged bool
	entered     chan struct{}

	// cursorsWedged is the same wedge on the cursor verb: GetSidecarCursors
	// hangs until the CALL's context is cancelled, so a subject can withdraw a
	// recovery that is genuinely in flight rather than one that already failed.
	// cursorsEntered is closed on the first such call.
	cursorsWedged  bool
	cursorsEntered chan struct{}
	// shapes is the residue shape catalog observations each write carried, one
	// entry per WriteBatch call, so a test can assert what a withheld line left
	// behind.
	shapes [][]*storev1.ShapeObservation

	// claims is every shell run claim on record; claimsFail, non-empty,
	// answers the failure arm; claimsAsked is every id list asked.
	claims      []*storev1.ShellRunClaimed
	claimsFail  string
	claimsAsked [][]string

	// settled is every run the record holds as ended on evidence beyond the
	// ones this fake's own writes ended (see GetRunSettlements);
	// settlementsFail, non-empty, answers the failure arm; endingUnstated
	// answers as a store that does not say what an ending rests on;
	// settlementsAsked is every id list asked.
	settled         map[string]int64
	settlementsFail string
	endingUnstated  bool
	// settlementsWedged is writeWedged on this verb; entered is closed for it too.
	settlementsWedged bool
	settlementsAsked  [][]string

	// liveShells is what GetLiveShellRunsAnnouncedBefore answers; liveShellsFail,
	// non-empty, answers the failure arm; liveShellsAsked is every instant asked.
	liveShells      []*storev1.GetLiveShellRunsAnnouncedBeforeRun
	liveShellsFail  string
	liveShellsAsked []int64
}

// GetLiveShellRunsAnnouncedBefore answers liveShells, or the failure arm.
func (f *fakeStore) GetLiveShellRunsAnnouncedBefore(_ context.Context, request *connect.Request[storev1.GetLiveShellRunsAnnouncedBeforeRequest]) (*connect.Response[storev1.GetLiveShellRunsAnnouncedBeforeResponse], error) {
	f.liveShellsAsked = append(f.liveShellsAsked, request.Msg.GetAnnouncedBeforeMs())
	if f.liveShellsFail != "" {
		return connect.NewResponse(&storev1.GetLiveShellRunsAnnouncedBeforeResponse{
			Result: &storev1.GetLiveShellRunsAnnouncedBeforeResponse_Failure{Failure: &storev1.GetLiveShellRunsAnnouncedBeforeFailure{
				Detail: f.liveShellsFail,
				Kind:   &storev1.GetLiveShellRunsAnnouncedBeforeFailure_StorageFailure{StorageFailure: &storev1.GetLiveShellRunsAnnouncedBeforeStorageFailure{}},
			}},
		}), nil
	}
	return connect.NewResponse(&storev1.GetLiveShellRunsAnnouncedBeforeResponse{
		Result: &storev1.GetLiveShellRunsAnnouncedBeforeResponse_Success{Success: &storev1.GetLiveShellRunsAnnouncedBeforeSuccess{Runs: f.liveShells}},
	}), nil
}

// GetRunSettlements answers the way the store does: a run is settled once a
// terminal for it is on record. The record here is every batch this fake
// accepted plus `settled`, so a FRESH sidecar pointed at the same fake sees
// exactly what an earlier one made durable.
func (f *fakeStore) GetRunSettlements(ctx context.Context, request *connect.Request[storev1.GetRunSettlementsRequest]) (*connect.Response[storev1.GetRunSettlementsResponse], error) {
	f.settlementsAsked = append(f.settlementsAsked, request.Msg.GetRunIds())
	if f.settlementsWedged {
		return nil, f.wedge(ctx)
	}
	if f.settlementsFail != "" {
		return connect.NewResponse(&storev1.GetRunSettlementsResponse{
			Result: &storev1.GetRunSettlementsResponse_Failure{Failure: &storev1.GetRunSettlementsFailure{
				Detail: f.settlementsFail,
				Kind:   &storev1.GetRunSettlementsFailure_StorageFailure{StorageFailure: &storev1.GetRunSettlementsStorageFailure{}},
			}},
		}), nil
	}
	var landed []*storev1.StoreEntry
	for _, batch := range f.accepted() {
		landed = append(landed, batch.GetEntries()...)
	}
	ended := settlementtest.Ended(landed)
	for run, ms := range f.settled {
		if _, wrote := ended[run]; !wrote {
			ended[run] = settlementtest.OnEvidence(run, ms)
		}
	}
	var settled []*storev1.RunSettlement
	for _, run := range request.Msg.GetRunIds() {
		if settlement, ok := ended[run]; ok {
			if f.endingUnstated {
				settlement.Ending = nil
			}
			settled = append(settled, settlement)
		}
	}
	return connect.NewResponse(&storev1.GetRunSettlementsResponse{
		Result: &storev1.GetRunSettlementsResponse_Success{Success: &storev1.GetRunSettlementsSuccess{Settled: settled}},
	}), nil
}

func (f *fakeStore) GetShellRunClaims(_ context.Context, request *connect.Request[storev1.GetShellRunClaimsRequest]) (*connect.Response[storev1.GetShellRunClaimsResponse], error) {
	f.claimsAsked = append(f.claimsAsked, request.Msg.GetVendorTaskIds())
	if f.claimsFail != "" {
		return connect.NewResponse(&storev1.GetShellRunClaimsResponse{
			Result: &storev1.GetShellRunClaimsResponse_Failure{Failure: &storev1.GetShellRunClaimsFailure{
				Detail: f.claimsFail,
				Kind:   &storev1.GetShellRunClaimsFailure_StorageFailure{StorageFailure: &storev1.GetShellRunClaimsStorageFailure{}},
			}},
		}), nil
	}
	asked := map[string]bool{}
	for _, id := range request.Msg.GetVendorTaskIds() {
		asked[id] = true
	}
	var claims []*storev1.ShellRunClaimed
	for _, claim := range f.claims {
		if asked[claim.GetClaim().GetVendorTaskId()] {
			claims = append(claims, claim)
		}
	}
	return connect.NewResponse(&storev1.GetShellRunClaimsResponse{
		Result: &storev1.GetShellRunClaimsResponse_Success{Success: &storev1.GetShellRunClaimsSuccess{Claims: claims}},
	}), nil
}

func (f *fakeStore) GetSidecarCursors(ctx context.Context, _ *connect.Request[storev1.GetSidecarCursorsRequest]) (*connect.Response[storev1.GetSidecarCursorsResponse], error) {
	f.cursorsCalls++
	if f.cursorsWedged {
		if f.cursorsEntered != nil {
			close(f.cursorsEntered)
			f.cursorsEntered = nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.cursorsFail != "" {
		return connect.NewResponse(&storev1.GetSidecarCursorsResponse{
			Result: &storev1.GetSidecarCursorsResponse_Failure{
				Failure: &storev1.GetSidecarCursorsFailure{Detail: f.cursorsFail},
			},
		}), nil
	}
	return connect.NewResponse(&storev1.GetSidecarCursorsResponse{
		Result: &storev1.GetSidecarCursorsResponse_Success{
			Success: &storev1.GetSidecarCursorsSuccess{Cursors: f.cursors},
		},
	}), nil
}

// wedge hangs until the CALL's context is cancelled, and answers its error.
func (f *fakeStore) wedge(ctx context.Context) error {
	if f.entered != nil {
		close(f.entered)
		f.entered = nil
	}
	<-ctx.Done()
	return ctx.Err()
}

// accepted is every batch this fake took, in order.
func (f *fakeStore) accepted() []*storev1.EntryBatch {
	var out []*storev1.EntryBatch
	for _, batch := range f.writes {
		if !f.refused[batch] {
			out = append(out, batch)
		}
	}
	return out
}

func (f *fakeStore) WriteBatch(ctx context.Context, request *connect.Request[storev1.WriteBatchRequest]) (*connect.Response[storev1.WriteBatchResponse], error) {
	f.writeCalls++
	f.writes = append(f.writes, request.Msg.GetBatch())
	f.shapes = append(f.shapes, request.Msg.GetShapes())
	if f.onWrite != nil {
		f.onWrite()
	}
	refuse := f.writeFail != "" && (f.refusePath == "" || f.refusePath == request.Msg.GetBatch().GetCursorAdvance().GetPath())
	if f.writeWedged || refuse {
		if f.refused == nil {
			f.refused = map[*storev1.EntryBatch]bool{}
		}
		f.refused[request.Msg.GetBatch()] = true
	}
	if f.writeWedged {
		return nil, f.wedge(ctx)
	}
	if refuse {
		failure := &storev1.WriteBatchFailure{Detail: f.writeFail}
		switch {
		case f.writeKindless:
			// Deliberately illegal on this contract, so the sidecar's own
			// handling of a store that violates it can be exercised.
		case f.writeInvalidField != "":
			failure.Kind = &storev1.WriteBatchFailure_InvalidRequest{
				InvalidRequest: &storev1.WriteBatchInvalidRequest{Field: f.writeInvalidField},
			}
		default:
			failure.Kind = &storev1.WriteBatchFailure_StorageFailure{
				StorageFailure: &storev1.WriteBatchStorageFailure{},
			}
		}
		return connect.NewResponse(&storev1.WriteBatchResponse{
			Result: &storev1.WriteBatchResponse_Failure{Failure: failure},
		}), nil
	}
	return connect.NewResponse(&storev1.WriteBatchResponse{
		Result: &storev1.WriteBatchResponse_Success{Success: &storev1.WriteBatchSuccess{}},
	}), nil
}

// harness is one sidecar wired to a fake store over a real unix socket, with a
// fake clock. Nothing here sleeps: the cycle is driven by calling its steps.
type harness struct {
	sc        *sidecar
	store     *fakeStore
	logs      *repeatstest.Capture
	base      string
	rootA     string
	spool     string
	workspace string
	// state is the Zettel state root the shim writes its identity records
	// under. It exists for every harness so a subject can drop a record into it
	// without rebuilding the sidecar; an empty one resolves nothing, which is
	// what every other subject sees.
	state string
	// lockDir is where the shims' workspace locks live; a session the harness
	// ACTIVATES holds a real flock there, exactly as a live shim does.
	lockDir string
	// held is every workspace lock the harness holds, by workspace key.
	held map[string]*os.File
	// recorded maps every vendor session id an identity record the harness
	// wrote names — an agent-id.json's original or a link's rotated id — to
	// that record's workspace key.
	recorded map[string]string
	clock    time.Time
	socket   string
	// level is the log threshold every sidecar the harness builds runs at.
	level sharedlogging.Level
	// moreRoots are the accounts every sidecar the harness builds reads beside
	// rootA.
	moreRoots []string
	// logContext is what every record of a sidecar the harness builds carries
	// before its own keys.
	logContext logging.Context
	// paths is the kernel's side of the running sidecar's watches: the last set
	// it opened, or the one it will. opened counts them, and openFails, while
	// set, is the kernel refusing to make one.
	paths     *fakePaths
	opened    int
	openFails error
}

func shortSocket(t testing.TB) string {
	t.Helper()
	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("generating socket suffix: %v", err)
	}
	path := filepath.Join(os.TempDir(), "ar-"+hex.EncodeToString(raw)+".sock")
	t.Cleanup(func() {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Errorf("removing socket %s: %v", path, err)
		}
	})
	return path
}

// newHarness builds the sidecar. store == nil leaves the socket unbound, which
// is what an unreachable store looks like.
func newHarness(t testing.TB, store *fakeStore) *harness {
	t.Helper()
	return newHarnessAtLevel(t, store, sharedlogging.LevelDebug)
}

// newHarnessAtLevel is newHarness with its log threshold chosen: the benchmark
// runs at production's info so it measures the cycle rather than the
// formatting of debug records nothing would keep.
func newHarnessAtLevel(t testing.TB, store *fakeStore, level sharedlogging.Level) *harness {
	t.Helper()
	base := t.TempDir()
	h := &harness{
		store:     store,
		base:      base,
		rootA:     filepath.Join(base, "config-a"),
		spool:     filepath.Join(base, "spool"),
		workspace: filepath.Join(base, "workspace"),
		state:     filepath.Join(base, "state"),
		lockDir:   filepath.Join(base, "lock"),
		held:      map[string]*os.File{},
		recorded:  map[string]string{},
		clock:     time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC),
		socket:    shortSocket(t),
	}
	for _, dir := range []string{h.rootA, h.spool, h.state, h.lockDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("creating %s: %v", dir, err)
		}
	}
	if store != nil {
		h.serve(t, store)
	}
	h.level = level
	h.logContext = logging.Context{Component: "sidecar-test"}
	h.sc = h.buildSidecar()
	t.Cleanup(func() {
		for key := range h.held {
			h.release(t, key)
		}
	})
	// THE SESSION EVERY SPAWN FIXTURE NAMES IS A LIVE Zettel SESSION, so a
	// spool its launch claims belongs to an active workspace.
	h.activate(t, "session-1")
	return h
}

// drivesRPCs puts the store calls' bounds on a clock the test moves, so a
// call's settle after a shutdown passes when the test says.
func (h *harness) drivesRPCs(t *testing.T) *clocktest.Fake {
	t.Helper()
	fake := clocktest.NewFake(t, h.clock)
	h.sc.timers = fake
	return fake
}

// buildSidecar builds one sidecar PROCESS over the harness's store, roots and
// clock, logging into a fresh capture that becomes h.logs.
func (h *harness) buildSidecar() *sidecar {
	h.logs = &repeatstest.Capture{}
	log := logging.NewAtLevel(io.Discard, h.logs, h.level).With(h.logContext)
	sc := newSidecar(Options{
		StoreSocket:    h.socket,
		StateDir:       h.state,
		LockDir:        h.lockDir,
		ConfigRoots:    append([]string{h.rootA}, h.moreRoots...),
		SpoolRoot:      h.spool,
		RescanInterval: 30 * time.Second,
	}, log)
	sc.now = func() time.Time { return h.clock }
	sc.jitter = func(d time.Duration) time.Duration { return d }
	sc.bootTimeMs = func() int64 { return 0 }
	h.paths = newFakePaths()
	h.opened = 0
	sc.paths.open = func() (pathWatch, error) {
		if h.openFails != nil {
			return nil, h.openFails
		}
		if h.opened++; h.opened > 1 {
			h.paths = newFakePaths()
		}
		return h.paths, nil
	}
	return sc
}

// fakePaths is a kernel path set a test hands the changes to. It answers what
// the kernel would of a path that is not there, and records what is watched.
type fakePaths struct {
	// refuse is the kernel's refusal of a path, pauseFails of a pause.
	refuse     map[string]error
	pauseFails error
	// onAdd runs as a path is registered, before Add answers.
	onAdd func(path string)

	watching map[string]bool // reported; false while paused
	added    []string        // every Add the kernel took, in order
	changes  map[string]error
	failure  error // the set's own, answered by the next Take
	ready    chan struct{}
	closed   bool
}

var _ pathWatch = (*fakePaths)(nil)

func newFakePaths() *fakePaths {
	return &fakePaths{
		refuse: map[string]error{}, watching: map[string]bool{},
		changes: map[string]error{}, ready: make(chan struct{}, 1),
	}
}

func (f *fakePaths) Add(path string) error {
	if err := f.refuse[path]; err != nil {
		delete(f.watching, path)
		return err
	}
	if _, err := os.Stat(path); err != nil {
		delete(f.watching, path)
		return err
	}
	f.watching[path] = true
	f.added = append(f.added, path)
	if f.onAdd != nil {
		f.onAdd(path)
	}
	return nil
}

func (f *fakePaths) Pause(path string) error {
	if f.pauseFails != nil {
		return f.pauseFails
	}
	f.watching[path] = false
	return nil
}

func (f *fakePaths) Remove(path string) {
	delete(f.watching, path)
	delete(f.changes, path)
}

func (f *fakePaths) Ready() <-chan struct{} { return f.ready }

func (f *fakePaths) Take() (map[string]error, error) {
	changes, failure := f.changes, f.failure
	f.changes, f.failure = map[string]error{}, nil
	return changes, failure
}

func (f *fakePaths) Close() { f.closed = true }

func (f *fakePaths) signal() {
	select {
	case f.ready <- struct{}{}:
	default:
	}
}

// report is the kernel saying that paths changed. Only a path it was asked
// about can be reported, so a sidecar that is not watching one fails here.
func (h *harness) report(t testing.TB, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if !h.paths.watching[path] {
			t.Fatalf("the kernel cannot report %s: it was not asked to, or is paused", path)
		}
		h.paths.changes[path] = nil
	}
	h.paths.signal()
}

// gaveUp is the kernel saying that it no longer watches path, and why.
func (h *harness) gaveUp(path string, why error) {
	delete(h.paths.watching, path)
	h.paths.changes[path] = why
	h.paths.signal()
}

// readTurn is one turn's reading: what changed, then what was never read to its
// end, for one slice of time.
func (h *harness) readTurn() {
	h.sc.readChanged(true)
	h.sc.producing(h.sc.noteReadSet)
}

// readAll reads every watched file as if the kernel had reported all of them,
// and delivers what each holds: the state of a subject that is not about when a
// file is read.
func (h *harness) readAll() {
	h.sc.holdsMoved = true
	h.sc.producing(h.sc.moveHolds)
	h.sc.watchPaths()
	for _, w := range h.sc.watchers {
		w.changed, w.reported, w.notBefore = true, true, time.Time{}
		if !w.redeliverAt.IsZero() {
			w.redeliverAt = h.sc.now()
		}
	}
	h.readTurn()
}

// refreshActive brings the active set up to date as if every lock had just been
// reported.
func (h *harness) refreshActive() {
	h.sc.askEveryLock()
	h.sc.refreshActive(h.sc.now())
}

// lookEverywhere is one look at everything that says what is to be read: the
// identity records, the locks and every candidate directory, each by its mtime.
func (h *harness) lookEverywhere() {
	h.sc.batch++
	h.refreshActive()
	h.sc.producing(func() {
		for _, dir := range h.sc.disc.Dirs() {
			if _, reported := h.sc.dirs[dir]; !reported {
				h.sc.dirs[dir] = false
			}
		}
		h.sc.dirsNotBefore = time.Time{}
		h.sc.discoverChanged()
	})
	h.sc.producing(h.sc.offerPaths)
}

// restart replaces the harness's sidecar with a FRESH PROCESS over the same
// store, files and clock — what a deploy does. The fake store hands the new
// process every cursor the old one made durable, exactly as the real store's
// GetSidecarCursors would; the new process's records are captured afresh.
func (h *harness) restart(t testing.TB) {
	t.Helper()
	h.rememberCursors()
	h.sc = h.buildSidecar()
}

// rememberCursors has the store answer every cursor it was handed so far, as the
// real one's GetSidecarCursors would.
func (h *harness) rememberCursors() {
	h.store.cursors = h.store.cursorsAfterWrites(nil)
}

// outage is the store going away and coming back with everything it held, to
// the SAME process: every watch is replaced, from the cursors the store kept.
func (h *harness) outage(t testing.TB) {
	t.Helper()
	h.store.cursors = h.store.cursorsAfterWrites(h.store.cursors)
	h.sc.suspend("test", errors.New("the store went away"))
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
}

// cursorsAfterWrites is what the store serves once every batch it accepted has
// moved the cursors it held.
func (f *fakeStore) cursorsAfterWrites(held []*storev1.CursorState) []*storev1.CursorState {
	byFile := map[string]*storev1.CursorState{}
	for _, cursor := range held {
		byFile[cursor.GetFileId()] = cursor
	}
	for _, batch := range f.accepted() {
		if cursor := batch.GetCursorAdvance(); cursor != nil {
			byFile[cursor.GetFileId()] = keepalivelinestest.Kept(byFile[cursor.GetFileId()], cursor)
		}
	}
	var served []*storev1.CursorState
	for _, cursor := range byFile {
		served = append(served, cursor)
	}
	return served
}

// workspaceKeyOf is the fixture's workspace key for a session: eight hex digits,
// the shape the shim's md5(cwd)[:8] has. Nothing reads meaning into it; it only
// has to join the identity record to its lock by name.
func workspaceKeyOf(session string) string {
	sum := md5.Sum([]byte(session))
	return hex.EncodeToString(sum[:])[:8]
}

// activate makes session a LIVE Zettel session: the shim's agent-id.json
// names it as its workspace's conversation, and the workspace's kernel lock is
// held, exactly as a shim inside StartSession holds it. It answers the key.
//
// A session an identity record already names — the original a subject minted,
// or a rotation it linked — is not given a second record: its workspace's lock
// is held, which is what makes it live.
func (h *harness) activate(t testing.TB, session string) string {
	t.Helper()
	key, recorded := h.recorded[session]
	if !recorded {
		key = workspaceKeyOf(session)
		h.writeAgentID(t, key, session)
	}
	h.hold(t, key)
	return key
}

// hold takes a workspace's kernel lock, as a live shim holds it, unless the
// harness already does.
func (h *harness) hold(t testing.TB, key string) {
	t.Helper()
	if _, ok := h.held[key]; ok {
		return
	}
	path := livelock.Path(h.lockDir, key)
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatalf("creating the workspace lock %s: %v", path, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("taking the workspace lock %s: %v", path, err)
	}
	h.held[key] = file
}

// release drops a workspace's lock, which is what a shim's death looks like to
// every other process.
func (h *harness) release(t testing.TB, key string) {
	t.Helper()
	file, ok := h.held[key]
	if !ok {
		t.Fatalf("workspace %s's lock is not held", key)
	}
	delete(h.held, key)
	if err := file.Close(); err != nil {
		t.Fatalf("releasing workspace %s's lock: %v", key, err)
	}
}

// writeAgentID writes a workspace's agent-id.json by tmp-and-rename, the way the
// shim's engine/identity.ts does, so the record directory's mtime moves.
func (h *harness) writeAgentID(t testing.TB, key, original string) {
	t.Helper()
	dir := filepath.Join(h.state, "shim", key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	record := `{"original_vendor_session_id":"` + original + `","workspace_key":"` + key + `","minted_at_ms":1735689600000}` + "\n"
	temporary := filepath.Join(dir, "agent-id.json.tmp")
	if err := os.WriteFile(temporary, []byte(record), 0o644); err != nil {
		t.Fatalf("writing %s: %v", temporary, err)
	}
	if err := os.Rename(temporary, filepath.Join(dir, "agent-id.json")); err != nil {
		t.Fatalf("renaming %s into place: %v", temporary, err)
	}
	h.recorded[original] = key
}

func (h *harness) serve(t testing.TB, store *fakeStore) {
	t.Helper()
	listener, err := net.Listen("unix", h.socket)
	if err != nil {
		t.Fatalf("listening on %s: %v", h.socket, err)
	}
	mux := http.NewServeMux()
	mux.Handle(storev1connect.NewShimStoreHandler(store))
	server := &http.Server{Handler: mux}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("closing the fake store's server: %v", err)
		}
		<-served
	})
}

// advance moves the fake clock.
func (h *harness) advance(d time.Duration) { h.clock = h.clock.Add(d) }

// transcript writes a LIVE Zettel session's transcript and returns its
// resolved path; the session is activated first.
func (h *harness) transcript(t testing.TB, session string, lines ...string) string {
	t.Helper()
	h.activate(t, session)
	return h.inactiveTranscript(t, session, lines...)
}

// inactiveTranscript writes a transcript WITHOUT making its session live: an
// external session, a closed workspace's, or a rotation whose link has not
// landed. It returns the resolved path.
func (h *harness) inactiveTranscript(t testing.TB, session string, lines ...string) string {
	t.Helper()
	path := filepath.Join(h.rootA, "projects", "proj", session+".jsonl")
	h.write(t, path, strings.Join(lines, "\n")+"\n")
	h.attribute(t, "proj", session)
	return normalized(path)
}

// attribute makes a session's transcript in a project folder the fixture
// workspace's.
func (h *harness) attribute(t testing.TB, project, session string) {
	t.Helper()
	workspaceID, err := sharedlogging.WorkspaceID(h.workspace)
	if err != nil {
		t.Fatalf("derive fixture workspace id: %v", err)
	}
	h.sc.workspaceBySession[discover.Normalize(h.rootA)+"\x00"+project+"\x00"+session] = workspaceAttribution{dir: h.workspace, id: workspaceID}
}

// spoolFile writes a task spool and returns its resolved path.
func (h *harness) spoolFile(t *testing.T, taskID, content string) string {
	t.Helper()
	path := filepath.Join(h.spool, "claude-501", "proj", "runtime-sess", "tasks", taskID+".output")
	h.write(t, path, content)
	return normalized(path)
}

// fileInPlaceOf removes a directory and everything in it, and puts a file at its
// path, so nothing can exist beneath it.
func fileInPlaceOf(t testing.TB, dir string) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("removing %s: %v", dir, err)
	}
	if err := os.WriteFile(dir, nil, 0o644); err != nil {
		t.Fatalf("writing a file in its place: %v", err)
	}
}

func (h *harness) write(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	// The LOST policy seeds a run's activity clock from the file's mtime, so a
	// fixture written "now" must be stamped on the harness clock or the fake
	// clock and the file disagree about when the file last grew.
	if err := os.Chtimes(path, h.clock, h.clock); err != nil {
		t.Fatalf("stamping %s: %v", path, err)
	}
}

func (h *harness) logText() string { return strings.Join(h.logs.Lines(), "\n") }

const (
	promptLine    = `{"type":"user","message":{"role":"user","content":"do the thing"}}`
	assistantLine = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}`
)

// normalized is discover.Normalize, spelled here so tests read in the same
// resolved spelling the sidecar keys everything by.
func normalized(path string) string { return discover.Normalize(path) }

// danglingAgentSpool writes an a* task spool that is a LINK to its subagent's
// transcript before that transcript exists — the window in which discovery
// still sees the spool under its own spelling — and returns its path.
func (h *harness) danglingAgentSpool(t *testing.T, taskID string) string {
	t.Helper()
	dir := filepath.Join(h.spool, "claude-501", "proj", "runtime-sess", "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	transcript := filepath.Join(h.rootA, "projects", "proj", "sess-1", "subagents", "agent-"+taskID+".jsonl")
	link := filepath.Join(dir, taskID+".output")
	if err := os.Symlink(transcript, link); err != nil {
		t.Fatalf("linking %s: %v", link, err)
	}
	return normalized(link)
}
