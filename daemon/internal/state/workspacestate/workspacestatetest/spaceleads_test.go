package workspacestatetest

import (
	"slices"
	"testing"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

func leadIDs(leads []workspacestate.Workspace) []string {
	var out []string
	for _, ws := range leads {
		out = append(out, string(ws.ID)+":"+string(ws.Leads))
	}
	return out
}

func TestSpaceLeads(t *testing.T) {
	repo := workspacestate.Repository{ID: "r1", Dir: "/src/one", Name: "one", DefaultBranch: "main"}
	tests := []struct {
		name         string
		workspaces   []workspacestate.Workspace
		repositories []workspacestate.Repository
		subsections  []workspacestate.Subsection
		want         []string
	}{
		{name: "a repository with no lead gains one, and its merge queue lead", repositories: []workspacestate.Repository{repo}, want: []string{"lead-r1:repository", "merge-queue-lead-r1:merge_queue"}},
		{
			name:         "a repository whose lead is listed gains only its merge queue lead",
			workspaces:   []workspacestate.Workspace{{ID: "main", Repo: "r1", Leads: workspacestate.SpaceRepository}},
			repositories: []workspacestate.Repository{repo},
			want:         []string{"merge-queue-lead-r1:merge_queue"},
		},
		{
			name:         "a repository whose leads are both listed gains none",
			workspaces:   []workspacestate.Workspace{{ID: "main", Repo: "r1", Leads: workspacestate.SpaceRepository}, {ID: "mq", Repo: "r1", Leads: workspacestate.SpaceMergeQueue}},
			repositories: []workspacestate.Repository{repo},
		},
		{name: "a repository listed twice gains one lead of each kind", repositories: []workspacestate.Repository{repo, repo}, want: []string{"lead-r1:repository", "merge-queue-lead-r1:merge_queue"}},
		{
			name:         "a subsection gains its lead under its own id",
			workspaces:   []workspacestate.Workspace{{ID: "main", Repo: "r1", Leads: workspacestate.SpaceRepository}},
			repositories: []workspacestate.Repository{repo},
			subsections:  []workspacestate.Subsection{{ID: "s1", Repo: "r1", Name: "later"}},
			want:         []string{"merge-queue-lead-r1:merge_queue", "s1:subsection"},
		},
		{
			name:         "the one-shots subsection's lead leads the one-shots",
			workspaces:   []workspacestate.Workspace{{ID: "main", Repo: "r1", Leads: workspacestate.SpaceRepository}},
			repositories: []workspacestate.Repository{repo},
			subsections:  []workspacestate.Subsection{{ID: "s1", Repo: "r1", Name: "One-shots", OneShots: true}},
			want:         []string{"merge-queue-lead-r1:merge_queue", "s1:one_shots"},
		},
		{
			name:         "a subsection whose lead is listed gains none",
			workspaces:   []workspacestate.Workspace{{ID: "main", Repo: "r1", Leads: workspacestate.SpaceRepository}, {ID: "s1", Repo: "r1", Leads: workspacestate.SpaceSubsection}},
			repositories: []workspacestate.Repository{repo},
			subsections:  []workspacestate.Subsection{{ID: "s1", Repo: "r1", Name: "later"}},
			want:         []string{"merge-queue-lead-r1:merge_queue"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := leadIDs(SpaceLeads(tt.workspaces, tt.repositories, tt.subsections))

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("SpaceLeads = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestARepositorysLeadIsFoldedAndNamedAsItsRepository(t *testing.T) {
	// Arrange
	repo := workspacestate.Repository{ID: "r1", Dir: "/src/one", Name: "one", DefaultBranch: "main", Folded: true}

	// Act
	leads := SpaceLeads(nil, []workspacestate.Repository{repo}, nil)

	// Assert
	lead := leads[0]
	if !lead.ChildrenFolded || lead.Name != workspacestate.MainWorkspaceName("one") || lead.Dir != "/src/one" || lead.ID != RepositoryLeadID("r1") {
		t.Fatalf("lead = %+v, want folded, named and placed as its repository's main workspace", lead)
	}
}

func TestASubsectionsLeadIsFoldedAndNamedAsItsSubsection(t *testing.T) {
	// Arrange
	sub := workspacestate.Subsection{ID: "s1", Repo: "r1", Name: "later", Folded: true}

	// Act
	leads := SpaceLeads([]workspacestate.Workspace{{ID: "main", Repo: "r1", Leads: workspacestate.SpaceRepository}}, nil, []workspacestate.Subsection{sub})

	// Assert
	if lead := leads[0]; !lead.ChildrenFolded || lead.Name != "later" || lead.ID != ids.WorkspaceID("s1") || lead.Repo != "r1" {
		t.Fatalf("lead = %+v, want the subsection's id, name, repository and fold", lead)
	}
}

func TestEveryLeadMadeWithItsSpaceOwesItsWorktree(t *testing.T) {
	// Arrange
	repo := workspacestate.Repository{ID: "r1", Dir: "/src/one", Name: "one", DefaultBranch: "main"}
	subs := []workspacestate.Subsection{{ID: "s1", Repo: "r1", Name: "later"}, {ID: "s2", Repo: "r1", Name: "One-shots", OneShots: true}}

	// Act
	leads := SpaceLeads(nil, []workspacestate.Repository{repo}, subs)

	// Assert
	for _, lead := range leads {
		if owes := lead.WorktreeOwed(); owes != lead.Leads.MadeWithItsSpace() {
			t.Errorf("lead %s (%s) owes its worktree %v, want %v", lead.ID, lead.Leads, owes, lead.Leads.MadeWithItsSpace())
		}
	}
}
