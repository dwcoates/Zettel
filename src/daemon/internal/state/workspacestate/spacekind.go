package workspacestate

// SpaceKind is the kind of space a workspace LEADS (owner rulings,
// 2026-12-04; docs/archive/PLAN-sidebar-spaces-and-leads.md). A space is what the
// sidebar draws as a thing that holds workspaces: a repository, a subsection,
// the merge queue, the one-shots. Its lead is the one workspace that belongs
// to it, a normal workspace the daemon makes, and the zero value is a
// workspace that leads no space.
type SpaceKind string

// The kinds of space a workspace may lead.
const (
	// LeadsNothing is an ordinary workspace, which leads no space.
	LeadsNothing SpaceKind = ""
	// SpaceRepository is the repository's own space. Its lead is the
	// workspace on the repository's main checkout.
	SpaceRepository SpaceKind = "repository"
	// SpaceSubsection is a subsection's space.
	SpaceSubsection SpaceKind = "subsection"
	// SpaceMergeQueue is the repository's merge queue. Its lead is the
	// workspace that checks each landing and holds the queue until it
	// decides.
	SpaceMergeQueue SpaceKind = "merge_queue"
	// SpaceOneShots is the repository's one-shots space.
	SpaceOneShots SpaceKind = "one_shots"
)

// MadeWithItsSpace reports whether a lead of this kind is made with its
// space (insertLead): a workspace the daemon writes at its planned worktree,
// on a branch of its own cut at the repository's default branch
// (plannedLeadWorktree). The repository's lead is its main checkout, and an
// ordinary workspace leads nothing.
func (k SpaceKind) MadeWithItsSpace() bool {
	return k == SpaceSubsection || k == SpaceOneShots || k == SpaceMergeQueue
}

// OwnName answers the name the workspace is addressed by as itself, false for
// the lead of a space made with its lead: such a lead's name is its SPACE's,
// by which it is addressed only as that space, within its repository
// (SpaceLeadHeadsNamed, the rule WorkspaceHeadsNamed keeps). Every match of a
// name against the listing goes through it, so two repositories' same-named
// spaces never collide and a space never holds a workspace's name.
func (w Workspace) OwnName() (string, bool) {
	if w.Leads.MadeWithItsSpace() {
		return "", false
	}
	return w.Name, true
}
