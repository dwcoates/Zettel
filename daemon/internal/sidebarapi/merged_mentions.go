package sidebarapi

import "zettel/daemon/internal/ids"

// MergedMention is what a workspace mention needs of one merged workspace: who
// it is, the name it is mentioned by, the name of its repository ("" when the
// registry carries none), and when it closed.
type MergedMention struct {
	ID         ids.WorkspaceID
	Dir        string
	Name       string
	Repository string
	ClosedAtMs int64
}

// MergedMentions is every merged workspace that carries a close record, in
// registry order: the workspaces no roster stream carries, so whoever links or
// completes their names reads them here. It is never changed once answered,
// and THE SAME FACTS ARE THE SAME POINTER, so a holder tells by comparing
// pointers whether anything changed.
type MergedMentions struct {
	Mentions []MergedMention
}
