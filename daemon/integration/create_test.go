//go:build integration

package integration

import (
	"regexp"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// mintedSlug is the name the fake vendor answers a naming call with. Another
// case of the shared daemon may hold that name when this one is minted, and
// the daemon then numbers it.
var mintedSlug = regexp.MustCompile("^" + regexp.QuoteMeta(harness.FakeClaudeMintedName) + `(-[0-9]+)?$`)

// ---- Standard create ----

func TestCreateWorkspaceStandardDerivesTheSlugCreatesTheBranchAndSubmitsTheInitialPromptWithWorkspaceCreatedOrigin(t *testing.T) {
	t.Parallel()
	// Arrange
	d := canonicalView(t)
	repo := harness.NewRepo(t)
	repository := createRepositoryRef(t, d, repo)

	// Act
	resp, err := d.Client().CreateWorkspace(d.Ctx(), connect.NewRequest(&zettelv1.CreateWorkspaceRequest{
		Originator:    &zettelv1.WorkspaceOriginator{Originator: &zettelv1.WorkspaceOriginator_UserOrWorkspace{UserOrWorkspace: &zettelv1.WorkspaceOriginatorUserOrWorkspace{}}},
		Repository:    repository,
		Requester:     harness.User(),
		ContextOrigin: harness.Fresh(),
		Form: &zettelv1.CreateWorkspaceRequest_Standard{Standard: &zettelv1.CreateWorkspaceStandard{
			Relationship:  harness.Peer(),
			InitialPrompt: said("fix the flaky reconnect test"),
		}},
	}))

	// Assert: minted ref, worktree and branch created off the default branch.
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("CreateWorkspace(standard) = (%v, %v), want a success", resp, err)
	}
	ws := resp.Msg.GetSuccess().GetWorkspace()
	if ws.GetId() == "" || ws.GetDir() == "" {
		t.Fatalf("CreateWorkspace success = %v, want a minted workspace ref", resp.Msg)
	}
	if !repo.HasWorktree(ws.GetDir()) {
		t.Fatalf("the repository's worktrees = %v, want the new worktree %q", repo.Worktrees(), ws.GetDir())
	}
	// Its warnings are this case's to answer for.
	d.Claim(ws.GetDir())
	if got := len(repo.Branches()); got < 2 {
		t.Fatalf("the repository's branches = %v, want a new branch cut off %q for the workspace", repo.Branches(), harness.DefaultBranch)
	}

	// Assert: the slug is the one the headless naming call answered, and the
	// branch carries it.
	host := d.WatchHost(ws)
	slug := harness.AwaitView(t, d.Ctx(), host, "a derived slug", func(r *zettelv1.WatchHostWorkspaceResponse) bool {
		return r.GetHost().GetNaming().GetSlug() != ""
	}).GetHost().GetNaming().GetSlug()
	if !mintedSlug.MatchString(slug) {
		t.Fatalf("the new workspace's naming.slug = %q, want the name the vendor answered, %q", slug, harness.FakeClaudeMintedName)
	}
	if !repo.HasBranch(slug) {
		t.Fatalf("the repository's branches = %v, want the slug's own, %q", repo.Branches(), slug)
	}

	// Assert: the initial prompt was submitted, WORKSPACE_CREATED-attributed.
	shim := d.Shim(ws)
	fresh := shim.ExpectStartSession()
	if fresh.GetFresh() == nil {
		t.Fatalf("StartSession request = %v, want fresh for a brand-new workspace", fresh)
	}
	turn := shim.ExpectStartTurn()
	if want := "fix the flaky reconnect test" + d.OwedSummaryNote(t); text(turn.GetSaid()) != want {
		t.Fatalf("StartTurn.said = %q, want the initial prompt verbatim, closed by the owed-summary note %q", text(turn.GetSaid()), want)
	}
	if turn.GetOrigin() != conversationv1.PromptOrigin_PROMPT_ORIGIN_WORKSPACE_CREATED {
		t.Fatalf("StartTurn.origin = %v, want WORKSPACE_CREATED", turn.GetOrigin())
	}
}

// ---- create* helpers (prefixed create* so they cannot collide) ----

// createRepositoryRef registers a fresh workspace under a repository and
// reads back the daemon-minted RepositoryRef from the roster's repo section,
// since CreateWorkspace needs the echo token and no direct mint RPC exists.
func createRepositoryRef(t *testing.T, d *harness.Daemon, repo *harness.Repo) *workspacev1.RepositoryRef {
	t.Helper()
	ws := harness.Register(t, d, repo.Dir)
	roster := d.WatchRoster()
	got := harness.AwaitView(t, d.Ctx(), roster, "the repository section", func(r *frontendv1.RosterPush) bool {
		return rosterRepoRow(r, ws.GetId()) != nil
	})
	for _, s := range got.GetWorkspaces().GetRepository().GetSpaces() {
		for _, open := range rosterwalk.FlattenOpen([]*frontendv1.RosterOpenRow{s}) {
			if open.GetRow().GetWorkspace().GetWorkspace().GetId() == ws.GetId() {
				return spaceKey(s)
			}
		}
	}
	t.Fatalf("no repository section found for %s", repo.Dir)
	return nil
}
