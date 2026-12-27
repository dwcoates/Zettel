package workspaceapi

import (
	"zettel/daemon/internal/state/linkstate"
	zettelv1 "zettel/proto/zettel/v1"
)

// LinkOwnershipView renders whether a link is owned
// (zettel.v1.WorkspaceLinkOwnership).
func LinkOwnershipView(owned bool) *zettelv1.WorkspaceLinkOwnership {
	if owned {
		return &zettelv1.WorkspaceLinkOwnership{Ownership: &zettelv1.WorkspaceLinkOwnership_Owned{Owned: &zettelv1.WorkspaceLinkOwned{}}}
	}
	return &zettelv1.WorkspaceLinkOwnership{Ownership: &zettelv1.WorkspaceLinkOwnership_Reference{Reference: &zettelv1.WorkspaceLinkReference{}}}
}

// LinkFollows are the subscriptions a workspace holds in the Watcher, as the
// agent API spells each, for the links view to draw an owned link's follow
// with (LinksView): Subscriptions by pull request, or Unreachable when the
// Watcher did not answer.
type LinkFollows struct {
	Subscriptions map[linkstate.PullRequestKey]*zettelv1.PullRequestSubscription
	// Unreachable is why the Watcher could not be asked, empty when it
	// answered.
	Unreachable string
}

// LinksView renders a workspace's stored links as an agent reads them
// (zettel.v1.WorkspaceLinks): every link with its placement, and whether
// the menu has room for another, each owned pull request with its follow.
func LinksView(links []linkstate.WorkspaceLink, follows LinkFollows) *zettelv1.WorkspaceLinks {
	out := &zettelv1.WorkspaceLinks{Links: make([]*zettelv1.WorkspaceLink, len(links))}
	var shown uint32
	for i, link := range links {
		placement := &zettelv1.WorkspaceLinkPlacement{}
		if link.Shown {
			shown++
			placement.Placement = &zettelv1.WorkspaceLinkPlacement_Shown{Shown: &zettelv1.WorkspaceLinkPlacementShown{}}
		} else {
			placement.Placement = &zettelv1.WorkspaceLinkPlacement_Unshown{Unshown: &zettelv1.WorkspaceLinkPlacementUnshown{}}
		}
		out.Links[i] = &zettelv1.WorkspaceLink{Url: link.URL, Label: link.Label, Placement: placement, Ownership: ownershipView(link, follows)}
	}
	if shown < linkstate.ShownLinkLimit {
		out.Menu = &zettelv1.WorkspaceLinksMenu{Standing: &zettelv1.WorkspaceLinksMenu_Room{
			Room: &zettelv1.WorkspaceLinksMenuRoom{Free: linkstate.ShownLinkLimit - shown}}}
	} else {
		out.Menu = &zettelv1.WorkspaceLinksMenu{Standing: &zettelv1.WorkspaceLinksMenu_Full{
			Full: &zettelv1.WorkspaceLinksMenuFull{Limit: linkstate.ShownLinkLimit, Unshown: uint32(len(links)) - shown}}}
	}
	return out
}

// ownershipView renders whether the workspace's work made what LINK points
// at, and for an owned link how the daemon follows it.
func ownershipView(link linkstate.WorkspaceLink, follows LinkFollows) *zettelv1.WorkspaceLinkOwnership {
	view := LinkOwnershipView(link.Owned)
	if owned := view.GetOwned(); owned != nil {
		owned.Follow = followView(link, follows)
		if link.Announces != "" {
			owned.Announces = &zettelv1.WorkspaceLinkAnnouncement{Url: link.Announces}
		}
	}
	return view
}

// followView renders how the daemon follows an owned LINK: its standing from
// the attach (linkstate.WorkspaceLink.Follow), and a live follow's subscription from
// the Watcher's answer.
func followView(link linkstate.WorkspaceLink, follows LinkFollows) *zettelv1.WorkspaceLinkOwnedFollow {
	follow := &zettelv1.WorkspaceLinkOwnedFollow{}
	switch sub := link.Follow; {
	case link.PullRequest == nil:
		follow.Standing = &zettelv1.WorkspaceLinkOwnedFollow_NotFollowable{NotFollowable: &zettelv1.WorkspaceLinkOwnedFollowNotFollowable{}}
	case sub == nil:
		follow.Standing = &zettelv1.WorkspaceLinkOwnedFollow_Unsubscribed{Unsubscribed: &zettelv1.WorkspaceLinkOwnedFollowUnsubscribed{}}
	case sub.Ended != nil:
		state := &zettelv1.PullRequestState{State: &zettelv1.PullRequestState_Closed{Closed: &zettelv1.PullRequestStateClosed{}}}
		if sub.Ended.Merged {
			state.State = &zettelv1.PullRequestState_Merged{Merged: &zettelv1.PullRequestStateMerged{MergeCommitSha: sub.Ended.MergeSHA}}
		}
		follow.Standing = &zettelv1.WorkspaceLinkOwnedFollow_Ended{Ended: &zettelv1.WorkspaceLinkOwnedFollowEnded{State: state}}
	case follows.Unreachable != "":
		follow.Standing = &zettelv1.WorkspaceLinkOwnedFollow_WatcherUnreachable{WatcherUnreachable: &zettelv1.WorkspaceLinkOwnedFollowWatcherUnreachable{Detail: follows.Unreachable}}
	default:
		subscription, held := follows.Subscriptions[*link.PullRequest]
		if !held {
			// THE ATTACH AND THE WATCHER READ ONE FILE, a moment apart: a
			// follow the attach saw and the Watcher's answer lacks ended
			// between the two reads.
			follow.Standing = &zettelv1.WorkspaceLinkOwnedFollow_Unsubscribed{Unsubscribed: &zettelv1.WorkspaceLinkOwnedFollowUnsubscribed{}}
			return follow
		}
		follow.Standing = &zettelv1.WorkspaceLinkOwnedFollow_Following{Following: &zettelv1.WorkspaceLinkOwnedFollowFollowing{Subscription: subscription}}
	}
	return follow
}
