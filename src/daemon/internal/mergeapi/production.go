package mergeapi

import (
	"zettel/daemon/internal/state/deploystate"
)

// ProductionFinding is one thing wrong in production, as the lead states
// it to a child.
type ProductionFinding struct {
	Statement string
	Sites     []string
	Evidence  []string
}

// ProductionChildRequest is one child a dispatch asks for.
type ProductionChildRequest struct {
	// Name is the child's name; empty mints one from its first finding.
	Name     string
	Kind     deploystate.ProductionChildKind
	Findings []ProductionFinding
}

// ProductionDecisionRequest is the repository lead's decision on the
// span it was told: Children empty for nothing to do.
type ProductionDecisionRequest struct {
	Summary  string
	Children []ProductionChildRequest
}

// The refusal arms of zettel.v1.UpdateProductionCheckError the
// orchestrator answers.
const (
	ArmNotRepositoryLead     = "not_repository_lead"
	ArmNoProductionCheckOwed = "no_check_owed"
	ArmSiteOwned             = "site_owned"
	ArmNotFoldable           = "not_foldable"
	ArmChildRefused          = "child_refused"
)
