package viewstate

import (
	"errors"
	"fmt"
	"slices"
	"sort"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// ErrNoRepositoryBlock refuses a block move naming a block the parent does
// not have: its own repository (whose children are no block), or a
// repository with no child under it. Nothing is written.
var ErrNoRepositoryBlock = errors.New("wsm: the parent has no block of that repository")

// RepositoryBlock is one arranged block: parent PARENT's children of
// repository REPO stand at PLACE among the parent's blocks (from 1, unique
// per parent).
type RepositoryBlock struct {
	Parent ids.WorkspaceID
	Repo   ids.RepoID
	Place  int64
}

// OrderRepositoryBlocks answers PRESENT, the repositories of one parent's
// blocks, in drawn order: the arranged ones (STORED, that parent's rows) by
// their place, then the rest by the repositories' stored place
// (REPOSITORY_PLACE). It is THE ONE statement of a parent's block order,
// which the store's moves and the roster both read, so the order a move
// writes is the order the roster draws.
//
// A present repository with no place in REPOSITORY_PLACE is a repository the
// registry does not carry, an invariant violation that panics.
func OrderRepositoryBlocks(present []ids.RepoID, stored []RepositoryBlock, repositoryPlace map[ids.RepoID]int64) []ids.RepoID {
	arranged := map[ids.RepoID]int64{}
	for _, b := range stored {
		arranged[b.Repo] = b.Place
	}
	out := slices.Clone(present)
	for _, repo := range out {
		if _, ok := repositoryPlace[repo]; !ok {
			panic(fmt.Sprintf("wsm: repository block %s names a repository the registry does not carry", repo))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, aArranged := arranged[out[i]]
		b, bArranged := arranged[out[j]]
		switch {
		case aArranged && bArranged:
			return a < b
		case aArranged != bArranged:
			return aArranged
		default:
			return repositoryPlace[out[i]] < repositoryPlace[out[j]]
		}
	})
	return out
}

// RepositoryPlaces answers each of REPOS' stored place, by id: the tie-break
// OrderRepositoryBlocks orders unarranged blocks by.
func RepositoryPlaces(repos []workspacestate.Repository) map[ids.RepoID]int64 {
	out := make(map[ids.RepoID]int64, len(repos))
	for _, r := range repos {
		out[r.ID] = r.Place
	}
	return out
}
