package mergeapi

import (
	"zettel/daemon/internal/ids"
)

// The refusal arms UpdateProductionPause answers beyond the queue's shared
// ArmAlreadyPaused, ArmNotPaused and ArmUnknownRepository.
const (
	// ArmProductionChecksOff refuses a pause or a resume of a repository
	// whose lifecycle config turns no production checks on
	// (UpdateProductionPauseError.checks_off).
	ArmProductionChecksOff = "checks_off"
	// ArmProductionPaused refuses a repository lead's decision or fold
	// while its repository's checks are paused
	// (UpdateProductionCheckError.paused).
	ArmProductionPaused = "paused"
)

// ProductionPaused is what a pause stopped.
type ProductionPaused struct {
	// Interrupted is the repository lead whose running turn the pause
	// interrupted, empty when it ran none or there is no lead yet.
	Interrupted ids.WorkspaceID
	// Dropped is how many undecided spans the pause dropped.
	Dropped int
}

// ProductionStanding is one repository's production checks as the topbar's
// production-checks chip draws them.
type ProductionStanding struct {
	// On reports that the repository's lifecycle config turns production
	// checks on; nothing else is set when it is false.
	On bool
	// Paused reports that the checks are paused.
	Paused bool
	// Lead is the repository's lead, empty while none is
	// made yet.
	Lead ids.WorkspaceID
	// Dir is the repository's main checkout, which the chip's click names.
	Dir string
}
