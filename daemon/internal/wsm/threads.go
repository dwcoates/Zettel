package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	learnv1 "zettel/proto/learn/v1"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

// threadsDDL is the layout-78 addition: the kinds, and the two triggers that
// keep threads and the zettel home paired.
//
// IT IS ADDITIVE: the previous build names no `kind` column, so every row it
// writes takes the defaults (a git repository, a repository workspace), which
// is exactly what that build ever writes.
//
// It also adds where a thread prompt's question was asked from: the held
// prompt carries it (thread_parent) from the moment it is sent, so every copy
// the queue makes of the hold carries it too, and the turn row it is delivered
// as carries the question whole (thread_question, thread_parent) until the
// answer is known and the exchange is recorded in learn. The question's TEXT
// is taken from the prompt's words when the turn row is written, so an edit of
// the held prompt can never leave a stale copy of it.
const threadsDDL = `
ALTER TABLE repositories ADD COLUMN kind TEXT NOT NULL DEFAULT 'git' CHECK (kind IN ('git', 'zettel'));
ALTER TABLE workspaces ADD COLUMN kind TEXT NOT NULL DEFAULT 'repository' CHECK (kind IN ('repository', 'thread'));
ALTER TABLE held_prompts ADD COLUMN thread_parent BLOB;
ALTER TABLE turns ADD COLUMN thread_question TEXT;
ALTER TABLE turns ADD COLUMN thread_parent BLOB;

CREATE TRIGGER workspaces_thread_lives_in_the_zettel_home_insert
BEFORE INSERT ON workspaces
WHEN (NEW.kind = 'thread') != (COALESCE((SELECT kind FROM repositories WHERE id = NEW.repo_id), 'git') = 'zettel')
BEGIN
  SELECT RAISE(ABORT, 'wsm: a thread lives in the zettel home, and nothing else does');
END;

CREATE TRIGGER workspaces_thread_lives_in_the_zettel_home_update
BEFORE UPDATE OF kind, repo_id ON workspaces
WHEN (NEW.kind = 'thread') != (COALESCE((SELECT kind FROM repositories WHERE id = NEW.repo_id), 'git') = 'zettel')
BEGIN
  SELECT RAISE(ABORT, 'wsm: a thread lives in the zettel home, and nothing else does');
END;
`

// RegisterThread records a new chat thread whose directory is dir, inside the
// zettel home (dir's parent), minting the zettel home's repository row on first
// sight. Unlike RegisterWorkspace it is NOT idempotent: a thread is created
// once, by CreateThread, and a directory already registered is refused with
// ErrThreadNameTaken.
func (s *store) RegisterThread(ctx context.Context, dir, name string) (Workspace, error) {
	const op = "daemon.wsm.register_thread"
	normalized, err := normalizeDir(dir)
	if err != nil {
		s.log.Error(op, "refused a thread dir that cannot be normalized", withError(dlog.Context{"dir": dir}, err))
		return Workspace{}, err
	}
	home := filepath.Dir(normalized)
	fields := dlog.Context{"dir": normalized, "zettel_home": home, "name": name}
	var out Workspace
	err = s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		var existing string
		switch err := tx.QueryRowContext(ctx, `SELECT id FROM workspaces WHERE dir = ?`, normalized).Scan(&existing); {
		case err == nil:
			return ErrThreadNameTaken
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		repo, err := ensureZettelHome(ctx, tx, home)
		if err != nil {
			return err
		}
		out = Workspace{ID: NewWorkspaceID(), Kind: WorkspaceKindThread, Repo: repo, Dir: normalized, Name: name, CreatedAt: time.Now().UTC()}
		out.Place, err = landingPlace(ctx, tx, nil, out.ID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO workspaces (id, kind, repo_id, dir, name, branch, parent_branch, parent_id, closed, attention, priority, task_id, is_current, last_selected_at, merged_at, serving_instance, created_at, place)
			 VALUES (?, 'thread', ?, ?, ?, '', '', NULL, 0, 0, NULL, NULL, 0, NULL, NULL, NULL, ?, ?)`,
			out.ID, out.Repo, out.Dir, out.Name, sqlrows.Nanos(out.CreatedAt), out.Place)
		return err
	})
	if errors.Is(err, ErrThreadNameTaken) {
		s.log.Info(op, "refused a thread whose directory is already registered", fields)
		return Workspace{}, err
	}
	if err != nil {
		return Workspace{}, err
	}
	s.log.Info(op, "registered a thread", dlog.Context{dlog.KeyWorkspaceID: string(out.ID), "dir": out.Dir, "name": out.Name})
	return out, nil
}

// ensureZettelHome answers the zettel home's repository row, minting it on
// first sight. A git repository already registered at the same directory is
// an invariant violation: the zettel home is never a repository.
func ensureZettelHome(ctx context.Context, tx *sql.Tx, home string) (RepoID, error) {
	var id RepoID
	var kind string
	switch err := tx.QueryRowContext(ctx, `SELECT id, kind FROM repositories WHERE dir = ?`, home).Scan(&id, &kind); {
	case err == nil:
		if RepositoryKind(kind) != RepositoryKindZettel {
			return "", fmt.Errorf("wsm: the zettel home %q is registered as a %s repository", home, kind)
		}
		return id, nil
	case !errors.Is(err, sql.ErrNoRows):
		return "", err
	}
	id = NewRepoID()
	if _, err := tx.ExecContext(ctx, `INSERT INTO repositories (id, dir, name, default_branch, kind) VALUES (?, ?, 'zettel', '', 'zettel')`, id, home); err != nil {
		return "", err
	}
	return id, nil
}

// encodeThreadAsk renders an ask as its column, NULL for none.
func encodeThreadAsk(a *ThreadAsk) (any, error) {
	if a == nil {
		return nil, nil
	}
	if a.Parent.GetOrigin() == nil {
		return nil, errors.New("wsm: a thread ask carries where it was asked from")
	}
	blob, err := proto.Marshal(a.Parent)
	if err != nil {
		return nil, fmt.Errorf("wsm: encode a thread ask's parent: %w", err)
	}
	return blob, nil
}

// decodeThreadAsk reads the column back.
func decodeThreadAsk(table, row string, parent []byte) (*ThreadAsk, error) {
	if parent == nil {
		return nil, nil
	}
	var decoded learnv1.NodeParent
	if err := proto.Unmarshal(parent, &decoded); err != nil {
		return nil, &DecodeError{Table: table, Row: row, Field: "thread_parent", Err: err}
	}
	if decoded.GetOrigin() == nil {
		return nil, &DecodeError{Table: table, Row: row, Field: "thread_parent", Err: errors.New("a thread ask's parent names an origin")}
	}
	return &ThreadAsk{Parent: &decoded}, nil
}

// encodeThreadQuestion renders a question as its two columns, both NULL for
// none. A question is stored whole or not at all.
func encodeThreadQuestion(q *ThreadQuestion) (text, parent any, err error) {
	if q == nil {
		return nil, nil, nil
	}
	if strings.TrimSpace(q.Text) == "" {
		return nil, nil, errors.New("wsm: a thread question carries the words the user typed")
	}
	if q.Parent.GetOrigin() == nil {
		return nil, nil, errors.New("wsm: a thread question carries where it was asked from")
	}
	blob, err := proto.Marshal(q.Parent)
	if err != nil {
		return nil, nil, fmt.Errorf("wsm: encode a thread question's parent: %w", err)
	}
	return q.Text, blob, nil
}

// decodeThreadQuestion reads the two columns back; one set without the other,
// or a parent that does not decode, is a corrupt row.
func decodeThreadQuestion(table, row string, text sql.NullString, parent []byte) (*ThreadQuestion, error) {
	switch {
	case !text.Valid && parent == nil:
		return nil, nil
	case !text.Valid || parent == nil:
		return nil, &DecodeError{Table: table, Row: row, Field: "thread_question", Err: errors.New("a thread question is stored whole or not at all")}
	}
	var decoded learnv1.NodeParent
	if err := proto.Unmarshal(parent, &decoded); err != nil {
		return nil, &DecodeError{Table: table, Row: row, Field: "thread_parent", Err: err}
	}
	if decoded.GetOrigin() == nil {
		return nil, &DecodeError{Table: table, Row: row, Field: "thread_parent", Err: errors.New("a thread question's parent names an origin")}
	}
	return &ThreadQuestion{Text: text.String, Parent: &decoded}, nil
}
