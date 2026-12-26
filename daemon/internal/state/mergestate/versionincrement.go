package mergestate

import (
	"fmt"
	"strings"
)

// This file is the durable half of what a MERGE SAYS ABOUT THE VERSION
// (zettel.v1.MergeWorkspaceVersionIncrement): the changelog line its tag
// carries, and whether the human asked for a major. It rides the merge's queue
// row (MergeSource.Version). WHICH PART A LANDING MOVES IS NOT HERE: the
// daemon decides it when the merge lands, from what the landing changes
// (semver.PartFor).

// VersionIncrement is one merge's say about Zettel's version.
type VersionIncrement struct {
	// Major reports that the human asked for a major version.
	Major bool
	// ChangelogLine is the tag's annotation: one non-blank line.
	ChangelogLine string
}

// Validate refuses a changelog line that is not exactly one non-blank line. It
// is the one rule every path that builds an increment (the rpc, the queue row)
// holds it to.
func (v VersionIncrement) Validate() error {
	if strings.TrimSpace(v.ChangelogLine) == "" || strings.ContainsAny(v.ChangelogLine, "\r\n") {
		return fmt.Errorf("a version increment carries one non-blank changelog line, not %q", v.ChangelogLine)
	}
	return nil
}
