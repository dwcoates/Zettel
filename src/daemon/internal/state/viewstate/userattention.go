package viewstate

import (
	"time"
)

// AttentionKind is what a user_attention stamp records.
type AttentionKind string

// The kinds of stamp. The target of a prompt is a workspace id, of an opened
// fold the id of the repository, subsection or workspace whose fold it is.
const (
	// AttentionPrompt is the user's last prompt to a workspace, held or sent.
	AttentionPrompt AttentionKind = "prompt"
	// AttentionOpenedRepository is the user's last explicit open of a
	// repository's roster section.
	AttentionOpenedRepository AttentionKind = "opened_repository"
	// AttentionOpenedSubsection is the user's last explicit open of a
	// subsection.
	AttentionOpenedSubsection AttentionKind = "opened_subsection"
	// AttentionOpenedChildren is the user's last explicit open of a
	// workspace's children.
	AttentionOpenedChildren AttentionKind = "opened_children"
)

// UserAttention is one stamp.
type UserAttention struct {
	Kind   AttentionKind
	Target string
	At     time.Time
}
