package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/desktopnotify"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/state/workspacestate/workspacestatetest"
	"zettel/daemon/internal/unconfigured/unconfiguredtest"
	"zettel/daemon/internal/workspace"
)

// silentClicks is a click sink no test clicks.
type silentClicks struct{ desktopnotify.ClickSink }

func TestTheServersFocusIsTheNotifiersOwn(t *testing.T) {
	// Arrange
	focus := desktopnotify.NewFocus(dlog.NewTestLogger())
	notifier := desktopnotify.New(desktopnotify.Deps{
		Focus: focus, BackendErr: errors.New("no banner program"), ChimeErr: errors.New("no sound player"),
		Speech: &desktopnotify.Speech{}, Clicks: silentClicks{}, Workspaces: bannerWorkspaces{},
		Configuration: &unconfiguredtest.Recorder{}, Log: dlog.NewTestLogger(),
	})
	t.Cleanup(notifier.Close)

	// Act
	release := serverBanners{notifier}.Focus().Attach(true)
	attached := focus.Focused()
	release()

	// Assert
	if !attached || focus.Focused() {
		t.Fatalf("the notifier's focus read %v while the server's stream stood and %v after, want true then false", attached, focus.Focused())
	}
}

// arrangementOf is a store of WORKSPACES, their repository and subsections, with
// no merge queued.
type arrangementOf struct {
	arrangement viewstate.Arrangement
	err         error
}

func (a arrangementOf) ReadArrangement(context.Context) (viewstate.Arrangement, error) {
	a.arrangement.SpaceLeads = workspacestatetest.SpaceLeads(a.arrangement.Workspaces, a.arrangement.Repositories, a.arrangement.Subsections)
	return a.arrangement, a.err
}

func (a arrangementOf) AllMergeQueues(context.Context) (map[mergestate.RepoKey][]mergestate.MergeQueueEntry, error) {
	return nil, nil
}

// rosterShowing is a roster that shows every workspace as VISIBILITY.
type rosterShowing struct {
	sidebar.Resolver
	visibility visibilitystate.Visibility
}

func (r rosterShowing) Visibility(ids.WorkspaceID) visibilitystate.Visibility { return r.visibility }

func TestTheForkPeersAreGivenTheVerbsBoundOfOneAnswer(t *testing.T) {
	// Act
	deps := forkPeerDeps(nil, nil, nil, dlog.NewTestLogger())

	// Assert
	if deps.AnswerBound != workspace.DefaultForkAnswerBound {
		t.Fatalf("AnswerBound = %v, want the verbs' %v", deps.AnswerBound, workspace.DefaultForkAnswerBound)
	}
}

func TestServerWithheldNamesWhatNothingRunsFor(t *testing.T) {
	const ws = ids.WorkspaceID("ws1")
	backloggedAt, sub := time.Unix(1_700_000_000, 0), ids.SubsectionID("s")
	cases := []struct {
		name         string
		record       workspacestate.Workspace
		repositories []workspacestate.Repository
		subsections  []workspacestate.Subsection
		live         visibilitystate.Visibility
		withheld     bool
	}{
		{name: "a backlogged workspace", withheld: true, live: visibilitystate.NotVisible,
			record:       workspacestate.Workspace{Backlogged: true, BackloggedAt: &backloggedAt, Repo: "r"},
			repositories: []workspacestate.Repository{{ID: "r", Place: 1}}},
		{name: "a workspace in a collapsed section", withheld: true, live: visibilitystate.NotVisible,
			record:       workspacestate.Workspace{Repo: "r"},
			repositories: []workspacestate.Repository{{ID: "r", Folded: true, Place: 1}}},
		{name: "a workspace in a collapsed subsection", withheld: true, live: visibilitystate.NotVisible,
			record:       workspacestate.Workspace{Repo: "r", Subsection: &sub},
			repositories: []workspacestate.Repository{{ID: "r", Place: 1}},
			subsections:  []workspacestate.Subsection{{ID: sub, Repo: "r", Name: "s", Place: 1, Folded: true}}},
		// The editor opens a workspace the moment a push shows it, before the
		// store's copy is written.
		{name: "a workspace the roster shows before its visibility is stored", live: visibilitystate.UnselectedVisible,
			record:       workspacestate.Workspace{Repo: "r", Visibility: visibilitystate.NotVisible},
			repositories: []workspacestate.Repository{{ID: "r", Place: 1}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			tc.record.ID, tc.record.Dir = ws, "/work/ws1"
			records := []workspacestate.Workspace{tc.record}
			store := arrangementOf{arrangement: viewstate.Arrangement{Workspaces: records, Repositories: tc.repositories, Subsections: tc.subsections}}
			of := serverWithheld(store, rosterShowing{visibility: tc.live}, dlog.NewTestLogger())

			// Act
			withheld, err := of(context.Background(), records)

			// Assert
			if err != nil || (len(withheld) == 1 && withheld[0].ID == ws) != tc.withheld || len(withheld) > 1 {
				t.Fatalf("withheld = %+v, %v, want the workspace withheld %v", withheld, err, tc.withheld)
			}
		})
	}
}

func TestServerWithheldFailsWhenTheFoldsCannotBeRead(t *testing.T) {
	// Arrange
	cause := errors.New("arranged: the store is gone")
	of := serverWithheld(arrangementOf{err: cause}, rosterShowing{visibility: visibilitystate.NotVisible}, dlog.NewTestLogger())

	// Act
	withheld, err := of(context.Background(), []workspacestate.Workspace{{ID: "ws1"}})

	// Assert
	if !errors.Is(err, cause) || withheld != nil {
		t.Fatalf("withheld = %+v, %v, want the read's cause and nothing", withheld, err)
	}
}
