package linkstate

import (
	"fmt"
)

// ShownLinkLimit is how many of a workspace's links the topbar summary's menu
// shows at most.
const ShownLinkLimit = 5

// WorkspaceLink is one stored link.
type WorkspaceLink struct {
	// URL is the link, verbatim as it was set; the key a relabel, a removal
	// or a show names it by.
	URL string
	// Label is what the menu draws for it.
	Label string
	// Shown is true while the menu shows the link.
	Shown bool
	// Owned is true when the workspace's work made what the link points at,
	// false when it only references it (zettel.v1.WorkspaceLinkOwnership).
	Owned bool
	// PullRequest is the GitHub pull request the url names; nil for any
	// other url.
	PullRequest *PullRequestKey
	// Follow is the workspace's follow of PullRequest in the Watcher, ended
	// or not, read through the attach (watcherservice.go); nil when it holds
	// none.
	Follow *LinkFollow
	// State is how PullRequest stands, as the watcher last read it
	// (pullrequeststates.go); empty for any other url, and for a pull request
	// not yet read.
	State PullRequestState
	// Title is the title GitHub gives PullRequest, as the watcher last read
	// it; empty for any other url, and for a pull request not yet read.
	Title string
	// Announces is the url of the stored link this owned link announces
	// (zettel.v1.WorkspaceLinkOwned.announces), empty when it announces
	// nothing.
	Announces string
	// SlackSubscribed is true when the url names a Slack thread the
	// workspace subscribes to (slackthreads.go): the subscription was taken
	// by the link itself or by any other link to the same thread.
	SlackSubscribed bool
}

// Subscribed reports whether the workspace is told about the link's updates
// through Zettel: a pull request it follows and has not stopped
// following, or a Slack thread it subscribes to. The ONE rule the summary's
// menu draws its "subscribed" badge by (frontend.v1.TopbarTitleLinkMenuItem.subscribed).
func (l WorkspaceLink) Subscribed() bool {
	return (l.Follow != nil && l.Follow.Ended == nil) || l.SlackSubscribed
}

// LinkSet is one store or relabel of a link (SetWorkspaceLink).
type LinkSet struct {
	URL   string
	Label string
	// Owned is the link's ownership.
	Owned bool
	// Announces is the url of the link this owned link announces, which
	// must be a link the workspace already holds (an
	// *UnknownAnnouncedLinkError otherwise); empty for none.
	Announces string
	// PullRequest is the GitHub pull request the url names; nil for any
	// other url. An owned one makes the workspace its owner, which the
	// Watcher follows for every event (watcherservice.go).
	PullRequest *PullRequestKey
}

// UnknownLinkError is a removal or a show naming a url the workspace does not
// hold. It is the store answering what was asked, never a failure.
type UnknownLinkError struct {
	// URL is the url as the caller named it.
	URL string
}

func (e *UnknownLinkError) Error() string {
	return fmt.Sprintf("wsm: the workspace holds no link %q", e.URL)
}

// SubpageOfOwnedLinkError is an owned set naming a GNS subpage of a GNS page
// the workspace already owns as a link (gnsurl.Page.Contains): the owned page
// stands for its subpages, so nothing is stored. It is the store answering
// what was asked, never a failure.
type SubpageOfOwnedLinkError struct {
	// URL is the url as the caller named it.
	URL string
	// OwnedPageURL is the stored owned link whose page contains it.
	OwnedPageURL string
}

func (e *SubpageOfOwnedLinkError) Error() string {
	return fmt.Sprintf("wsm: %q is a GNS subpage of the owned link %q", e.URL, e.OwnedPageURL)
}

// OwnedLinkUnshownError is a show that would leave an owned link unshown
// while it shows a reference, when the owned links alone fit the menu. It is
// the store answering what was asked, never a failure.
type OwnedLinkUnshownError struct {
	// OwnedURL is the owned link the show leaves out.
	OwnedURL string
	// ReferenceURL is a reference the show names in its place.
	ReferenceURL string
}

func (e *OwnedLinkUnshownError) Error() string {
	return fmt.Sprintf("wsm: a show leaves the owned link %q unshown while it shows the reference %q", e.OwnedURL, e.ReferenceURL)
}

// DuplicateLabelError is a write giving a link the label another link of the
// workspace carries, compared without regard to case. Every row of the menu
// must say which link it is, so nothing is written. It is the store answering
// what was asked, never a failure.
type DuplicateLabelError struct {
	// URL is the link the write labeled.
	URL string
	// Label is the label it was given.
	Label string
	// OtherURL is the link already carrying that label.
	OtherURL string
}

func (e *DuplicateLabelError) Error() string {
	return fmt.Sprintf("wsm: the label %q of %q is already the label of %q", e.Label, e.URL, e.OtherURL)
}

// LinkLabel is one link's new label (RelabelWorkspaceLinks).
type LinkLabel struct {
	// URL is the stored link, exactly as it was set.
	URL string
	// Label is what the menu draws for it from now on.
	Label string
}

// LinkAdd is one reference link the daemon stores from a response, under the
// label the link titling call gave it (TitleWorkspaceLinks).
type LinkAdd struct {
	URL   string
	Label string
	// PullRequest is the GitHub pull request the url names; nil for any
	// other url.
	PullRequest *PullRequestKey
}

// LinkRetitle is one held link the link titling call relabeled, applied only
// while the link still carries the label the call read (TitleWorkspaceLinks).
type LinkRetitle struct {
	URL   string
	Label string
	// From is the label the call read the link under.
	From string
}

// Titled is what TitleWorkspaceLinks wrote.
type Titled struct {
	// Added is the urls stored, in the order asked.
	Added []string
	// Retitled is the urls relabeled, in the order asked.
	Retitled []string
	// Kept is the urls asked to be retitled that were left as they were:
	// removed, or relabeled by someone else, since the call read them.
	Kept []string
}

// OwnedPullRequestsMerged reports whether LINKS hold at least one canonical
// owned pull request (an owned link naming a GitHub pull request) and every
// such pull request has merged, by its subscription's recorded end. A pull
// request still open, closed unmerged, or no longer followed (its merge
// cannot be known) is not merged. The ONE rule both closes answer by: a
// workspace whose owned pull requests have all merged is closed, and one
// whose owned pull requests have not is never closed by its finish
// (owner ruling, 2026-11-10).
func OwnedPullRequestsMerged(links []WorkspaceLink) (owns, merged bool) {
	merged = true
	for _, link := range OwnedPullRequestLinks(links) {
		owns = true
		if link.Follow == nil || link.Follow.Ended == nil || !link.Follow.Ended.Merged {
			merged = false
		}
	}
	return owns, owns && merged
}

// OwnedPullRequestOpen reports whether LINKS hold a canonical owned pull
// request that is still open: one the workspace follows whose subscription has
// recorded no end (frontend.v1.RosterRowOpenOwnedPullRequest). A pull request
// that merged or closed, or one no longer followed (its state cannot be
// known), is not open.
func OwnedPullRequestOpen(links []WorkspaceLink) bool {
	for _, link := range OwnedPullRequestLinks(links) {
		if link.Follow != nil && link.Follow.Ended == nil {
			return true
		}
	}
	return false
}

// OwnedPullRequestLinks is LINKS' canonical owned pull requests: the owned
// links naming a GitHub pull request, in LINKS' order. Every rule that reads a
// workspace's own pull requests reads them through it.
func OwnedPullRequestLinks(links []WorkspaceLink) []WorkspaceLink {
	var out []WorkspaceLink
	for _, link := range links {
		if link.Owned && link.PullRequest != nil {
			out = append(out, link)
		}
	}
	return out
}

// DeployablePullRequests is the urls of LINKS' owned pull requests that a
// deploy may still carry: every one but those whose subscription recorded a
// close without a merge. One still open, one merged, and one no longer
// followed are each counted, so a merge's head keeps naming its pull request
// once it merges.
func DeployablePullRequests(links []WorkspaceLink) []string {
	var out []string
	for _, link := range OwnedPullRequestLinks(links) {
		if link.Follow != nil && link.Follow.Ended != nil && !link.Follow.Ended.Merged {
			continue
		}
		out = append(out, link.URL)
	}
	return out
}
