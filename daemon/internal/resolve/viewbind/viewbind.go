// Package viewbind resolves the log sink of a workspace a per-workspace view
// resolver (the footer, the topbar) was never bound to, and records the
// invariant violation when it cannot be resolved. Every such resolver shares
// it, so the resolution and the violation's record take one shape.
//
// A workspace is bound (SetWorkspaceDir) at registration, at the boot's view
// binding, and at every session start. A workspace whose directory did not
// exist at either of the first two (a space's lead, whose worktree is made
// when it is first opened) is not bound until its session starts, yet a
// participant stream of it can open before that. The registry still answers
// its directory, so its frames reach its own sink.
package viewbind

import (
	"errors"
	"fmt"

	"zettel/logging/logsite"

	"zettel/daemon/internal/callstack"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// Registry answers the directory the store registered a workspace at.
type Registry func(ws ids.WorkspaceID) (string, error)

// Resolve resolves the log sink of WS through REGISTRY: its directory's
// sink, or the central sink naming it when the directory has since been
// removed (dlog.WorkspaceUnlessGone). It answers the binding: the directory,
// the logger tagged with the workspace, and whether that is the central one;
// or the cause it could not.
func Resolve(surfaces dlog.Surfaces, registry Registry, ws ids.WorkspaceID) (Binding, error) {
	if registry == nil {
		return Binding{}, errors.New("the resolver has no registry to resolve an unbound workspace through (WithWorkspaceDir)")
	}
	dir, err := registry(ws)
	if err != nil {
		return Binding{}, fmt.Errorf("the registry could not answer the workspace's directory: %w", err)
	}
	log, gone, err := dlog.WorkspaceUnlessGone(surfaces, dir)
	if err != nil {
		return Binding{}, fmt.Errorf("the log sink of directory %q could not be opened: %w", dir, err)
	}
	return Binding{Dir: dir, Log: log.With(dlog.Context{"workspace_id": string(ws)}), Central: gone}, nil
}

// Violation is one view resolver's statement of a frame for a workspace it
// neither bound nor could resolve.
type Violation struct {
	// Operation is the record's operation, daemon.<view>.unbound_workspace.
	Operation string
	// Message is the record's message, written in the resolver's own
	// function so the record's site is the resolver's.
	Message logsite.Message
	// Invariant names the broken invariant.
	Invariant string
}

// Record records the violation for WS at ERROR on the global sink, the only
// one that exists before a directory is known, naming CAUSE, why the registry
// could not resolve it, and the frame's source: the call stack that met it,
// from Record's caller outward (callstack.Outward).
func (v Violation) Record(surfaces dlog.Surfaces, ws ids.WorkspaceID, cause error) {
	surfaces.Global().Log(dlog.LevelError, v.Operation, v.Message, dlog.Context{
		"workspace_id":        string(ws),
		"source":              callstack.Outward(1),
		"invariant_violation": v.Invariant,
		"remediation":         "call SetWorkspaceDir at registration",
		"cause":               cause.Error(),
	})
}
