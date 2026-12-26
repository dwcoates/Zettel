package sidebar

import (
	"fmt"
	"slices"
	"sort"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/logsite"
)

// THE ARRANGEMENT IS ONE ORDER, walked by two surfaces (zettel.v1
// ArrangeSidebar). The repository grouping draws it and the editor's tab bar
// lists the open workspaces in it:
//
//   - repository by repository, in the repositories' stored place;
//   - inside one, its WALK (viewstate.Walk): its families in no subsection, then
//     its subsections (a repository always draws its own rows above all its
//     subsections);
//   - inside each run, roster order (sortWorkspaces).
//
// So every workspace of an earlier repository precedes every one of a later
// repository on the tab bar, and a workspace dragged into a subsection takes
// its tab where the subsection stands. Both surfaces read the order from
// arrange, so they cannot disagree about it.

// repoArrangement is one repository's place in the arrangement: the
// repository and its buckets, in its walk's order.
type repoArrangement struct {
	repo    workspacestate.Repository
	buckets []bucket
}

// bucket is one run of a repository's workspaces: consecutive families in no
// subsection (subsection nil), or one subsection's workspaces, in roster
// order. Two unsectioned runs are never adjacent: a run ends only where a
// subsection stands. A one-shot is filed like any other workspace: its mark
// draws no bucket of its own (owner request, 2026-11-03).
type bucket struct {
	subsection *workspacestate.Subsection
	workspaces []workspacestate.Workspace
}

// arrange files WORKSPACES into the registry's arrangement. Every
// repository and every subsection is present, with or without workspaces, so
// a grouping keeps its shape as workspaces move. A workspace whose repository
// the registry does not carry is answered in the orphans map rather than
// placed (the caller records it, as assertRepositoryInvariant does).
func arrange(reg Registry, workspaces []workspacestate.Workspace) ([]repoArrangement, map[ids.RepoID][]workspacestate.Workspace) {
	bySubsection := map[ids.SubsectionID][]workspacestate.Workspace{}
	unsectioned := map[ids.RepoID][]workspacestate.Workspace{}
	section := workspacestate.SectionRepos(workspaces)
	for _, ws := range workspaces {
		repo := section[ws.ID]
		if ws.Subsection != nil {
			bySubsection[*ws.Subsection] = append(bySubsection[*ws.Subsection], ws)
			continue
		}
		unsectioned[repo] = append(unsectioned[repo], ws)
	}
	subsections := map[ids.RepoID][]workspacestate.Subsection{}
	for _, sub := range sortSubsections(reg.Subsections) {
		subsections[sub.Repo] = append(subsections[sub.Repo], sub)
	}
	var out []repoArrangement
	for _, repo := range sortRepositories(reg.Repositories) {
		placed := repoArrangement{repo: repo, buckets: walkBuckets(unsectioned[repo.ID], subsections[repo.ID], bySubsection)}
		delete(unsectioned, repo.ID)
		out = append(out, placed)
	}
	return out, unsectioned
}

// walkBuckets files one repository's UNSECTIONED workspaces and its SUBS'
// workspaces (BY_SUBSECTION) into its walk (viewstate.Walk): the families of the
// unsectioned ones in their top-level rows' place order, sharing one run,
// then the subsections.
func walkBuckets(unsectioned []workspacestate.Workspace, subs []workspacestate.Subsection, bySubsection map[ids.SubsectionID][]workspacestate.Workspace) []bucket {
	root := workspacestate.FamilyRoots(unsectioned)
	family := map[ids.WorkspaceID][]workspacestate.Workspace{}
	var tops []workspacestate.Workspace
	for _, ws := range unsectioned {
		family[root[ws.ID]] = append(family[root[ws.ID]], ws)
		if root[ws.ID] == ws.ID {
			tops = append(tops, ws)
		}
	}
	var out []bucket
	for _, entry := range viewstate.Walk(tops, func(ws workspacestate.Workspace) int64 { return ws.Place }, subs) {
		if entry.Subsection != nil {
			out = append(out, bucket{subsection: entry.Subsection, workspaces: bySubsection[entry.Subsection.ID]})
			continue
		}
		if len(out) == 0 || out[len(out)-1].subsection != nil {
			out = append(out, bucket{})
		}
		last := &out[len(out)-1]
		last.workspaces = append(last.workspaces, family[entry.Root.ID]...)
	}
	// EACH RUN IS SORTED ONCE, whole: sorted again at each family that joins
	// it, a run of N families copied and sorted its workspaces N times over.
	for i := range out {
		out[i].workspaces = sortWorkspaces(out[i].workspaces)
	}
	return out
}

// sortRepositories is THE repository order every per-repository list in the
// roster takes: the repositories' stored place (wsm's arrange.go), unique
// across the registry. The repository grouping's sections, the
// recently-merged band's groups and the tab bar all follow it. It sorts a
// copy.
func sortRepositories(in []workspacestate.Repository) []workspacestate.Repository {
	out := slices.Clone(in)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Place < out[j].Place })
	return out
}

// sortSubsections orders subsections by their stored place, which is unique
// within a repository. It sorts a copy.
func sortSubsections(in []workspacestate.Subsection) []workspacestate.Subsection {
	out := slices.Clone(in)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Place < out[j].Place })
	return out
}

// assertArrangement refuses a registry whose arrangement cannot be drawn: a
// workspace naming a subsection the registry does not carry, or one of
// another repository than its FAMILY's, or a subsection of an unregistered
// repository.
//
// A FAMILY'S REPOSITORY IS ITS ROOT'S (workspacestate.SectionRepos). A child reads its
// subsection from its root (wsm's rootSubsectionColumn), and a child of
// another repository than its parent's nests in that family, so the
// subsection it names is its root's repository's, never necessarily its own.
//
// EACH IS UNREACHABLE. SQLite refuses a root in another repository's
// subsection (wsm's workspaces_subsection_same_repo triggers), a child stores
// none (workspaces_child_stores_no_subsection), a deleted subsection sets its
// workspaces' reference to NULL in the same statement, a repository's
// subsections cascade with it, and the registry reads all three in ONE
// snapshot (wsm.ReadArrangement). Reaching here is a defect in one of those,
// so it fails hard rather than drawing a guess.
func (r *resolver) assertArrangement(reg Registry) {
	repos := map[ids.RepoID]bool{}
	for _, repo := range reg.Repositories {
		repos[repo.ID] = true
	}
	subsections := map[ids.SubsectionID]workspacestate.Subsection{}
	for _, sub := range reg.Subsections {
		if !repos[sub.Repo] {
			r.failArrangement(logsite.Msg("a subsection names a repository the registry does not carry"),
				dlog.Context{"subsection": string(sub.ID), "repo_id": string(sub.Repo)})
		}
		subsections[sub.ID] = sub
	}
	family := workspacestate.SectionRepos(reg.Workspaces)
	for _, ws := range reg.Workspaces {
		if ws.Subsection == nil {
			continue
		}
		sub, ok := subsections[*ws.Subsection]
		if !ok {
			r.failArrangement(logsite.Msg("a workspace names a subsection the registry does not carry"),
				dlog.Context{"row_workspace": string(ws.ID), "subsection": string(*ws.Subsection)})
		}
		if sub.Repo != family[ws.ID] {
			r.failArrangement(logsite.Msg("a workspace sits in another repository's subsection"),
				dlog.Context{"row_workspace": string(ws.ID), "subsection": string(sub.ID), "repo_id": string(ws.Repo), "family_repo_id": string(family[ws.ID]), "subsection_repo_id": string(sub.Repo)})
		}
	}
}

// failArrangement records an arrangement invariant violation once, at ERROR,
// and panics with MESSAGE. The caller holds no lock.
func (r *resolver) failArrangement(message logsite.Message, ctx dlog.Context) {
	ctx["invariant_violation"] = "every subsection a workspace names is one of its family root's repository's, read in the same snapshot"
	ctx["remediation"] = "compose the registry from one wsm.ReadArrangement"
	dlog.Direct(r.log.Global()).Log(dlog.LevelError, "daemon.sidebar.set_registry", message, ctx)
	panic(fmt.Sprintf("sidebar: %s: %v", message.Template(), ctx))
}
