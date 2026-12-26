// Package heldingress is the held-prompt ingress:
// $ZETTEL_STATE_DIR/held-prompts/, the files Glob and ReferenceGlob match.
//
// A client whose SubmitPrompt the daemon did not answer (no daemon, a stuck
// one, a handover refusal) writes the prompt here instead of holding it in its
// own memory. The directory needs no live daemon, survives a restart of the
// client, the daemon and the shim alike, and is read by the ONE path a typed
// prompt takes: every entry is handed to the server's SubmitHeld (Submitter)
// under the idempotency key the client first submitted it with, and with what
// it referred to when it was sent. So the queue holds,
// classifies and delivers it by its ordinary rules, it lands in the held tray
// like any other held prompt, and a prompt the daemon DID accept before the
// client gave up is answered duplicate_submission and never delivered twice.
//
// THE FILE IS REMOVED ONLY AFTER THE QUEUE ACCEPTED ITS PROMPT (or answered
// that it already had). The one entry that leaves otherwise is one whose
// reference is gone, or that is malformed: it is moved to the quarantine
// directory. A crash anywhere before the removal leaves the file,
// and the next sweep resubmits it under the same key, which the handler's
// durable claim answers as the duplicate it is. So a crash mid-ingest neither
// loses nor duplicates a prompt.
//
// See ARCHITECTURE.md "heldingress" for the file format.
package heldingress

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/heldretry"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/intakegate"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/resolve/holds"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock"
)

// Ingress watches the held-prompt directory and ingests what it finds.
type Ingress interface {
	// Sweep ingests every entry once, oldest first. An entry the queue did
	// not accept stays for a later sweep; only a malformed file is moved
	// aside.
	Sweep(ctx context.Context) error
	// Run sweeps the directory until ctx is cancelled: once at start, which is
	// what ingests everything written while no daemon was serving, then at
	// every change that can let an entry in (Deps.IntakeChanged,
	// Deps.ServingChanged, Deps.FleetChanges, and an entry written or
	// removed).
	Run(ctx context.Context) error
	// PersonPrompted says a prompt the person sent WS directly was accepted.
	// The entries of WS drawn as having lost their reference are then moved
	// aside at the next sweep, which it wakes.
	PersonPrompted(ws ids.WorkspaceID)
}

// WorkspaceByDirFunc resolves an entry's project directory to its
// registered workspace. It is wsm.DB.WorkspaceByDir.
type WorkspaceByDirFunc func(ctx context.Context, dir string) (workspacestate.Workspace, error)

// Submitter submits a held prompt exactly as SubmitPrompt submits a sent one,
// with the prompt's own reference in place of what is asked about, highlighted
// or selected now. It is the server's (server.Server.SubmitHeld), so the two
// share one body and cannot come to mean different things.
//
// Besides the prompt handler's and the queue's own errors it answers
// *promptapi.LostReferenceError, promptapi.ErrReferenceUnread,
// promptapi.ErrAwaitingFirstAnswer, *promptapi.NotTakenError and
// *promptapi.HandOffFailedError.
type Submitter interface {
	SubmitHeld(ctx context.Context, p heldretry.Prompt) (promptapi.HeldAnswer, error)
}

// Deps are the ingress's collaborators.
type Deps struct {
	// Dir is the ingress directory.
	Dir string
	// WorkspaceByDir resolves an entry's project_dir. The directory is the
	// key because it is the one identity a client holds while no daemon is
	// serving to tell it an id.
	WorkspaceByDir WorkspaceByDirFunc
	// Prompts is the SubmitPrompt body the rpc shares, which is what makes an
	// ingested prompt indistinguishable from a typed one — and what dedupes it
	// by its idempotency key.
	Prompts Submitter
	// Pending is the held section: told every workspace's unaccepted entries
	// after each sweep, and each entry the queue answered at once.
	Pending holds.IngressSink
	// PublishHost re-pushes one workspace's host state. It is called AFTER an
	// entry's file is removed, so a client re-counting the directory on that
	// push reads the removal.
	PublishHost func(ws ids.WorkspaceID)
	// Serves reports whether THIS daemon takes the intake now:
	// rollout.Controller.ServesIntake. A sweep while it answers false takes
	// nothing. See internal/intakegate.
	Serves func() bool
	// ServesWorkspace reports whether THIS daemon serves one workspace now:
	// rollout.Controller.ServesWorkspace. Serves opens for the whole daemon
	// once the outgoing daemon's transfer pass ends, while a workspace still
	// busy on it is not adopted yet, so an entry of a workspace this answers
	// false for waits until the adoption, which ServingChanged tells.
	ServesWorkspace func(ids.WorkspaceID) bool
	// ServingChanged answers a channel that closes at the next change of what
	// ServesWorkspace answers: rollout.Controller.ServingChanged. Run sweeps
	// again on it while any entry waits. The roster says nothing of it: an
	// adoption publishes the workspace's views before it is served here, so a
	// sweep a FleetChanges woke may still have met it unserved.
	ServingChanged func() <-chan struct{}
	// IntakeChanged answers a channel that closes at the next change of
	// Serves' answer: rollout.Controller.IntakeChanged. Run sweeps again on
	// it, so a daemon that comes to serve takes what waited on disk at once.
	IntakeChanged func() <-chan struct{}
	// FleetChanges answers a channel that receives once per change of the
	// fleet, until ctx ends: the sidebar roster's own topic. Every condition
	// a refused entry waits on -- a workspace registered, a merge ended, a
	// cold gate answered, a session started -- is drawn on the roster, so its
	// change is what lets the entry in, and Run sweeps again on it while any
	// entry waits. Each change is counted until ack (publish.Changes), which
	// Run calls once the sweep it woke has run, or at once when nothing waits.
	FleetChanges func(ctx context.Context) (changes <-chan struct{}, ack func())
	// Log is the ingress's logger.
	Log dlog.Surfaces

	// SubmitBound bounds one entry's submission. Zero means
	// DefaultSubmitBound.
	SubmitBound time.Duration
	// QuarantineDir is where a file that will never be submitted is renamed to
	// (a malformed one, and one whose reference is gone); empty means
	// "quarantine" beneath Dir.
	QuarantineDir string
	// LockPath is the kernel lock a sweep holds for its whole run; empty means
	// LockName beneath Dir.
	LockPath string
	// Remove deletes an ingested entry's file; nil means os.Remove. It is a
	// seam so a test can stand in for a crash between the acceptance and the
	// removal.
	Remove func(path string) error
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// DefaultSubmitBound bounds one entry's submission: the bound the editor
// gives the same SubmitPrompt (zettel-workspace-connect-unary-timeout-seconds),
// whose attempt the entry re-drives. Unbounded, a submission whose delivery
// never answered held the workspace's one shim call and every sweep after it:
// on 2026-10-20 a re-driven /compact waited on a session that never came up,
// and every stop and restart of its workspace waited behind it.
const DefaultSubmitBound = 10 * time.Second

// Glob and ReferenceGlob match the entries the ingress ingests: those without
// a reference and those with one (Entry). A producer writes a dot-prefixed
// temporary name and renames it into place, and the dot-prefixed names
// deliberately do not match, so a half-written entry is never read.
const (
	Glob          = entryPrefix + "*.json"
	ReferenceGlob = referencePrefix + "*.json"
)

// LockName is the sweep lock's file name beneath the ingress directory. It
// matches neither glob, so it is never read as an entry.
const LockName = ".sweep.lock"

// New builds the ingress.
func New(deps Deps) (Ingress, error) {
	switch {
	case deps.Dir == "":
		return nil, fmt.Errorf("heldingress: an ingress directory is required")
	case deps.WorkspaceByDir == nil:
		return nil, fmt.Errorf("heldingress: the workspace lookup is required")
	case deps.Prompts == nil:
		return nil, fmt.Errorf("heldingress: the prompt submission is required")
	case deps.Pending == nil:
		return nil, fmt.Errorf("heldingress: the held section is required")
	case deps.PublishHost == nil:
		return nil, fmt.Errorf("heldingress: the host publisher is required")
	case deps.Serves == nil:
		return nil, fmt.Errorf("heldingress: the serving answer is required")
	case deps.ServesWorkspace == nil:
		return nil, fmt.Errorf("heldingress: the workspace serving answer is required")
	case deps.ServingChanged == nil:
		return nil, fmt.Errorf("heldingress: the serving answer's change signal is required")
	case deps.IntakeChanged == nil:
		return nil, fmt.Errorf("heldingress: the intake's change signal is required")
	case deps.FleetChanges == nil:
		return nil, fmt.Errorf("heldingress: the fleet's change signal is required")
	case deps.Log == nil:
		return nil, fmt.Errorf("heldingress: log surfaces are required")
	}
	if deps.SubmitBound <= 0 {
		deps.SubmitBound = DefaultSubmitBound
	}
	if deps.QuarantineDir == "" {
		deps.QuarantineDir = filepath.Join(deps.Dir, "quarantine")
	}
	if deps.LockPath == "" {
		deps.LockPath = filepath.Join(deps.Dir, LockName)
	}
	if deps.Remove == nil {
		deps.Remove = removeFile
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &ingress{
		deps:    deps,
		retries: map[string]retry{},
		lost:    map[string]*lostEntry{},
		wakes:   make(chan struct{}, 1),
		clock:   clock.System{}, hold: recordlock.HoldIn, readFile: os.ReadFile,
		gate: intakegate.New(deps.Serves, deps.Log.Global().With(dlog.Context{"dir": deps.Dir}), opGate),
	}, nil
}
