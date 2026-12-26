package mergestate

import (
	"fmt"
	"strings"

	"zettel/daemon/internal/semver"
)

// This file is the durable half of a MERGE'S VERSION INCREMENT
// (zettel.v1.MergeWorkspaceVersionIncrement): how a merge onto Zettel's
// master moves the version, and the changelog line its tag carries. It rides
// the merge's queue row (MergeSource.Version), and an async request's
// hand-off carries it onto the merge workspace's own row, because the version
// is computed when the merge LANDS.

// VersionIncrement is one merge's move of Zettel's version.
type VersionIncrement struct {
	// Part is the number the merge moves.
	Part semver.Part
	// ChangelogLine is the tag's annotation: one non-blank line.
	ChangelogLine string
}

// Validate refuses an increment that moves no declared part or whose
// changelog line is not exactly one non-blank line. It is the one rule every
// path that builds an increment (the rpc, the command file, the queue row)
// holds it to.
func (v VersionIncrement) Validate() error {
	if !v.Part.Valid() {
		return fmt.Errorf("a version increment moves minor or patch, not %s", v.Part)
	}
	if strings.TrimSpace(v.ChangelogLine) == "" || strings.ContainsAny(v.ChangelogLine, "\r\n") {
		return fmt.Errorf("a version increment carries one non-blank changelog line, not %q", v.ChangelogLine)
	}
	return nil
}
