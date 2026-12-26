package faultstate

import (
	"time"

	"zettel/daemon/internal/ids"
)

// FaultScope narrows an OpenFaults query.
type FaultScope struct {
	// Workspace, when set, restricts to that workspace's faults.
	Workspace *ids.WorkspaceID
	// Kind, when set, restricts to that fault kind.
	Kind string
}

// FaultMatch names a fault by what it was raised ABOUT rather than by its id:
// one workspace, one kind, and evidence fields that must all be present with
// exactly these values. It is how a caller asks whether a verdict it is about
// to raise was already recorded — by this process or by any before it.
type FaultMatch struct {
	// Workspace is the faulting workspace.
	Workspace ids.WorkspaceID
	// Kind names the fault.
	Kind string
	// Evidence holds the fields that identify the occurrence, keyed as
	// Fault.Evidence is. Every pair must match; fields not named are free.
	Evidence map[string]string
}

// Fault is one recorded fault, open until it is explicitly closed. The
// resolved-at instant is persisted, so a fault's history survives a restart.
type Fault struct {
	ID ids.FaultID
	// Workspace is the faulting workspace, nil for a daemon-scoped fault.
	Workspace *ids.WorkspaceID
	// Kind names the fault. It is the arm name of the typed DaemonFault /
	// SessionFault kind oneof the health reporter answers with, so the record
	// and the wire cannot disagree about which fault this is.
	Kind string
	// Detail is the human-readable evidence.
	Detail string
	// Evidence carries the typed kind's OWN fields — a shim exit code, a
	// stderr tail, a resume cause — keyed by the proto field name. It exists
	// so the reporter fills the typed arm from a record rather than parsing
	// them back out of Detail, which is prose and is allowed to change.
	Evidence map[string]string
	// OpenedAt is when it was raised.
	OpenedAt time.Time
	// ResolvedAt is when it was closed, nil while open.
	ResolvedAt *time.Time
}
