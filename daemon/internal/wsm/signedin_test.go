package wsm

import (
	"testing"
)

// hiddenBeforeInstantsRows is one backlogged workspace and one shown.
var hiddenBeforeInstantsRows = commonCarry.rows("a backlogged and a shown workspace", 42, func(_ *testing.T, write rowWriter) {
	write(`INSERT INTO workspaces (id, repo_id, dir, name, branch, parent_branch, closed, attention, is_current, created_at, hidden)
		VALUES ('ws-hidden', 'repo-1', '/tmp/ws-hidden', 'hidden', 'hidden', 'master', 0, 0, 0, 1, 1)`)
	write(`INSERT INTO workspaces (id, repo_id, dir, name, branch, parent_branch, closed, attention, is_current, created_at, hidden)
		VALUES ('ws-shown', 'repo-1', '/tmp/ws-shown', 'shown', 'shown', 'master', 0, 0, 0, 1, 0)`)
})

func TestTheMigrationStampsEveryBackloggedRowWithAHideInstant(t *testing.T) {
	// Act
	s := hiddenBeforeInstantsRows.open(t)

	// Assert: backlogged and its instant stand together, and nothing is dwelt.
	if n := scalar[int](t, s, `SELECT count(*) FROM workspaces WHERE id = 'ws-hidden' AND backlogged_at IS NOT NULL`); n != 1 {
		t.Fatal("the backlogged row was not stamped with a hide instant")
	}
	if n := scalar[int](t, s, `SELECT count(*) FROM workspaces WHERE id = 'ws-shown' AND backlogged_at IS NULL`); n != 1 {
		t.Fatal("a shown row was stamped with a hide instant")
	}
	if n := scalar[int](t, s, `SELECT count(*) FROM workspaces WHERE id IN ('ws-hidden', 'ws-shown', ?) AND dwelt_at IS NOT NULL`, fixtureWorkspaceID); n != 0 {
		t.Fatalf("%d rows carry a dwell no user made", n)
	}
}
