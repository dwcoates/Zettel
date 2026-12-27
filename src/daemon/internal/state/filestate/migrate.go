package filestate

// MigrationKind is what one migration step means for the build before it.
//
// AN ADDITIVE STEP IS HANDED OVER; ONLY A BREAKING STEP IS A RESTART. An
// additive step (a new table, a new column with a default or NULL, a backfill
// of a value the old build never read) leaves the old build working: its
// statements name their columns, so a wider schema is invisible to it. The
// joining successor applies such a step while the incumbent still serves
// (OpenJoining), and the deploy hands over as it does for any build. A
// breaking step (a dropped or renamed column or table, a column whose meaning
// changed) would break the incumbent's statements mid-flight, so it needs
// the incumbent gone first: the deploy restarts across it.
//
// A CHANGE THAT WOULD BREAK IS SHIPPED AS AN ADDITIVE STEP AND A CONTRACT
// STEP: the additive step adds the new shape beside the old (the code writes
// both and reads the new), and the contract step drops the old shape once no
// running build reads it, which the successor does itself when its incumbent
// exits (MigrationContract). Neither is a restart: every deploy is a handover,
// and the two daemons serve side by side for as long as a busy turn holds the
// old one.
//
// "ADDITIVE" IS PROVED, NOT DECLARED: the merge queue's handover check runs
// the serving build's probe against a file this build joined, and the
// landing fails when the serving build cannot read or write it
// (handoverprobe.go, src/daemon/internal/handovercheck). Layout 245, declared
// additive, wrote a row the layout-244 build refused (2026-12-05).
type MigrationKind int

// The migration kinds. The zero value is no kind at all, which the guard test
// refuses: a step that does not say is never guessed at.
const (
	MigrationUnmarked MigrationKind = iota
	// MigrationAdditive is a step the previous build keeps working across.
	MigrationAdditive
	// MigrationBreaking is a step the previous build cannot survive. NO NEW
	// STEP IS BREAKING (owner ruling, 2026-11-15): a breaking step forced a
	// stop-then-start deploy that waited on every busy turn, and the 0.443
	// restart held every workspace for 8 minutes. A change that would break
	// is an additive step now and a MigrationContract step for what it
	// retires (TestNoStepPastTheLastBreakingOneBreaks).
	MigrationBreaking
	// MigrationContract is a step that only REMOVES a shape or rows no build
	// still running reads: a dropped table, column, index or trigger, deleted
	// rows. It runs only on a handle no predecessor shares -- a fresh boot's,
	// or a successor's once the incumbent has exited (DB.ApplyContracts) --
	// so a handover never waits on it.
	//
	// A CONTRACT STEP ADDS AND REWRITES NOTHING, so it commutes with every
	// later step that is no contract: a join applies those past the
	// contracts it owes (layoutstamp.go), and the file then holds every shape
	// the build reads whatever is still owed. A step that adds a shape, or
	// repairs rows, is additive, however it is placed in the list
	// (TestAContractStepOnlyRemoves).
	MigrationContract
	// MigrationConstraint is a step that only TIGHTENS what may be written:
	// it repairs rows to the shape the rule wants and adds triggers that
	// refuse (RAISE) a write breaking it. It is DEFERRED AS A CONTRACT IS: it
	// runs only on a handle no predecessor shares (DB.ApplyContracts), so the
	// incumbent never meets a refusal its own build would never expect, and a
	// join applies later steps past it.
	//
	// A CONSTRAINT STEP IS IDEMPOTENT, so it commutes with later steps as a
	// contract does: its repairs are no-ops on rows already in shape, its
	// triggers are created only if they do not exist, and it adds no shape a
	// build reads (TestAConstraintStepOnlyRepairsAndRefuses). An additive
	// step before it repairs the rows while the incumbent still serves.
	MigrationConstraint
)

// Deferred reports whether a step of kind K waits until the daemon serves
// alone: a contract's removal, or a constraint's refusal, neither of which a
// running predecessor may meet.
func (k MigrationKind) Deferred() bool {
	return k == MigrationContract || k == MigrationConstraint
}

// String names the kind as the deploy's flag answer spells it.
func (k MigrationKind) String() string {
	switch k {
	case MigrationAdditive:
		return "additive"
	case MigrationBreaking:
		return "breaking"
	case MigrationContract:
		return "contract"
	case MigrationConstraint:
		return "constraint"
	default:
		return "unmarked"
	}
}
