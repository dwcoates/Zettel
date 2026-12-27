package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"zettel/shared/dlog"
	"zettel/shared/sqlrows"
)

// This file is the durable half of WORKSPACE SUBSCRIPTIONS
// (zettel.v1.SubscribeWorkspace): which workspace's agent is told which of
// another workspace's lifecycle edges. DURABLE for the reason a merge queue
// subscription is: a landing in the daemon's own checkout restarts the
// daemon, and a subscription a restart dropped would end at the very change
// it exists to report.
//
// A SUBSCRIPTION ENDS WITH EITHER WORKSPACE'S LIFE. The SUBSCRIBER's: marking
// it finished deletes its subscriptions in that transaction, and a finished
// workspace cannot take one (ErrSubscriberClosed). The FOLLOWED workspace's: once
// it has finished and nothing more of it is left to tell, which the notifier
// that tells its edges decides (internal/workspacesubs), EndFollowings deletes
// every subscription to it, in one statement that holds only while it is still
// finished. Forgetting either workspace's row cascades to what is left.

// workspaceSubscriptionsDDL is the layout-62 addition: one row per
// subscription, keyed by its subscriber and the workspace it follows, with
// the followed workspace indexed for the edge's lookup. The fresh-file schema
// appends this same text (schemareplay_test.go), so a migrated file and a created one
// cannot differ.
const workspaceSubscriptionsDDL = `
CREATE TABLE workspace_subscriptions (
  subscriber    TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  followed      TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  events        INTEGER NOT NULL,
  subscribed_at INTEGER NOT NULL,
  PRIMARY KEY (subscriber, followed)
);
CREATE INDEX workspace_subscriptions_followed ON workspace_subscriptions(followed);
`

// parentUpdateDDL is the layout-118 addition: when a child's open parent was
// given the child's one update (ParentFollowedEvents), after which the parent
// follows nothing of it.
const parentUpdateDDL = `
ALTER TABLE workspaces ADD COLUMN parent_updated_at INTEGER;
`

// MarkParentUpdated records that workspace CHILD's open parent was given the
// child's one update at AT (ParentFollowedEvents).
func (s *store) MarkParentUpdated(ctx context.Context, child WorkspaceID, at time.Time) error {
	return s.setWorkspaceColumns(ctx, "daemon.wsm.mark_parent_updated", child, dlog.Context{"at": at},
		workspaceColumn{name: "parent_updated_at", value: sqlrows.Nanos(at)})
}

// SubscribeWorkspace records SUB, replacing the events of the subscription
// its subscriber already holds to the same workspace, and answers whether it
// replaced one. Both workspaces' rows are checked in the same transaction, so
// a close or a forget cannot slip between the check and the write: an
// unregistered subscriber is ErrNotFound, a closed one ErrSubscriberClosed,
// and an unregistered followed workspace ErrUnknownFollowed. In the same
// transaction the subscriber is subscribed to the merge of every pull request
// the followed workspace owns (followedpullrequests.go).
func (s *store) SubscribeWorkspace(ctx context.Context, sub WorkspaceSubscription) (bool, error) {
	const op = "daemon.wsm.subscribe_workspace"
	fields := dlog.Context{"subscriber": string(sub.Subscriber), "followed": string(sub.Followed), "events": sub.Events.String()}
	if !sub.Events.Valid() || sub.Subscriber == sub.Followed {
		err := fmt.Errorf("wsm: workspace subscription of %s to %s: events %b, or a workspace following itself", sub.Subscriber, sub.Followed, uint32(sub.Events))
		s.log.Error(op, "refused a workspace subscription its caller should never have made", withError(fields, err))
		return false, err
	}
	var (
		replaced    bool
		followedPRs []FollowedPullRequest
	)
	err := s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		var closed bool
		err := tx.QueryRowContext(ctx, `SELECT closed FROM workspaces WHERE id = ?`, sub.Subscriber).Scan(&closed)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("wsm: workspace subscription of %s: %w", sub.Subscriber, ErrNotFound)
		case err != nil:
			return err
		case closed:
			return ErrSubscriberClosed
		}
		var followed int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspaces WHERE id = ?`, sub.Followed).Scan(&followed); err != nil {
			return err
		}
		if followed == 0 {
			return ErrUnknownFollowed
		}
		var held int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_subscriptions WHERE subscriber = ? AND followed = ?`,
			sub.Subscriber, sub.Followed).Scan(&held); err != nil {
			return err
		}
		replaced = held > 0
		_, err = tx.ExecContext(ctx,
			`INSERT INTO workspace_subscriptions (subscriber, followed, events, subscribed_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(subscriber, followed) DO UPDATE SET events = excluded.events, subscribed_at = excluded.subscribed_at`,
			sub.Subscriber, sub.Followed, int64(sub.Events), sqlrows.Nanos(sub.SubscribedAt))
		if err != nil {
			return err
		}
		followedPRs, err = followOwnedPullRequestsInTx(ctx, tx, sub.Subscriber, sub.Followed, nil)
		return err
	})
	if err == nil {
		s.logFollowedPullRequests(op, followedPRs)
	}
	return replaced, err
}

// UnsubscribeWorkspace ends SUBSCRIBER's subscription to FOLLOWED, and
// answers whether one stood.
func (s *store) UnsubscribeWorkspace(ctx context.Context, subscriber, followed WorkspaceID) (bool, error) {
	const op = "daemon.wsm.unsubscribe_workspace"
	fields := dlog.Context{"subscriber": string(subscriber), "followed": string(followed)}
	var ended bool
	err := s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM workspace_subscriptions WHERE subscriber = ? AND followed = ?`, subscriber, followed)
		if err != nil {
			return err
		}
		ended, err = sqlrows.TouchedRow(res)
		return err
	})
	return ended, err
}

// EndFollowings ends every stored subscription to workspace FOLLOWED while it
// is finished, answering the subscribers it ended, in order. A workspace that is
// open again keeps its subscribers: the one statement reads whether it is
// finished and deletes, so no reopen can slip between the two.
func (s *store) EndFollowings(ctx context.Context, followed WorkspaceID) ([]WorkspaceID, error) {
	var ended []WorkspaceID
	err := s.write(ctx, "daemon.wsm.end_followings", dlog.Context{"followed": string(followed)}, func(ctx context.Context, tx *sql.Tx) error {
		ended = nil
		rows, err := tx.QueryContext(ctx, `DELETE FROM workspace_subscriptions WHERE followed = ?1
			AND EXISTS (SELECT 1 FROM workspaces WHERE id = ?1 AND closed = 1) RETURNING subscriber`, followed)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var subscriber WorkspaceID
			if err := rows.Scan(&subscriber); err != nil {
				return err
			}
			ended = append(ended, subscriber)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(ended)
	return ended, nil
}

// WorkspaceSubscriptions loads every stored subscription, all-or-nothing,
// ordered by subscriber and followed. A child's implicit parent following is
// never stored, so it is not among them. A row whose events are undeclared
// refuses the whole read.
func (s *store) WorkspaceSubscriptions(ctx context.Context) ([]WorkspaceSubscription, error) {
	var out []WorkspaceSubscription
	err := s.read(ctx, "daemon.wsm.workspace_subscriptions", dlog.Context{}, func(ctx context.Context) error {
		rows, err := s.q(ctx).QueryContext(ctx,
			`SELECT subscriber, followed, events, subscribed_at FROM workspace_subscriptions ORDER BY subscriber, followed`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var loaded []WorkspaceSubscription
		for rows.Next() {
			var (
				sub    WorkspaceSubscription
				events int64
				at     int64
			)
			if err := rows.Scan(&sub.Subscriber, &sub.Followed, &events, &at); err != nil {
				return err
			}
			sub.Events = WorkspaceEvents(events)
			if !sub.Events.Valid() {
				return fmt.Errorf("wsm: workspace subscription of %s to %s holds undeclared events %b", sub.Subscriber, sub.Followed, events)
			}
			sub.SubscribedAt = sqlrows.FromNanos(at)
			loaded = append(loaded, sub)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		out = loaded
		return nil
	})
	return out, err
}

// WorkspaceSubscribers loads every subscription that follows FOLLOWED, by
// subscriber, all-or-nothing. A row whose events are undeclared refuses the
// whole read: it would otherwise be told events nobody asked for.
//
// A CHILD'S OPEN PARENT IS GIVEN ONE UPDATE WITHOUT A ROW (ParentFollowedEvents). The
// following is read off the child's recorded parent in the same read, never
// stored, so a reparent or a close can never leave a stale follow behind. Only
// a parent that follows the child is given it (Workspace.ParentFollows,
// parentfollows.go): any other child is quiet to its parent unless the parent
// subscribed by hand.
func (s *store) WorkspaceSubscribers(ctx context.Context, followed WorkspaceID) ([]WorkspaceSubscription, error) {
	var out []WorkspaceSubscription
	err := s.read(ctx, "daemon.wsm.workspace_subscribers", dlog.Context{"followed": string(followed)}, func(ctx context.Context) error {
		rows, err := s.q(ctx).QueryContext(ctx,
			`SELECT subscriber, events, subscribed_at FROM workspace_subscriptions WHERE followed = ? ORDER BY subscriber`, followed)
		if err != nil {
			return err
		}
		defer rows.Close()
		var loaded []WorkspaceSubscription
		for rows.Next() {
			var (
				sub    = WorkspaceSubscription{Followed: followed}
				events int64
				at     int64
			)
			if err := rows.Scan(&sub.Subscriber, &events, &at); err != nil {
				return err
			}
			sub.Events = WorkspaceEvents(events)
			if !sub.Events.Valid() {
				return fmt.Errorf("wsm: workspace subscription of %s to %s holds undeclared events %b", sub.Subscriber, followed, events)
			}
			sub.SubscribedAt = sqlrows.FromNanos(at)
			loaded = append(loaded, sub)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		var (
			parent  sql.NullString
			updated sql.NullInt64
			oneShot bool
		)
		// THE PARENT IS THE FAMILY'S (familyParentW): a workspace in its merge
		// queue's space is still followed by the parent it had before it
		// joined.
		err = s.q(ctx).QueryRowContext(ctx, `SELECT parent.id, w.parent_updated_at,
			EXISTS (SELECT 1 FROM creation_jobs WHERE creation_jobs.workspace_id = w.id AND creation_jobs.one_shot = 1)
			FROM workspaces w JOIN workspaces parent ON parent.id = `+familyParentW+`
			WHERE w.id = ? AND `+familyFollowsW+` = 1 AND parent.closed = 0 AND parent.id != w.id`, followed).Scan(&parent, &updated, &oneShot)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			loaded = withImplicitFollowing(loaded, WorkspaceSubscription{Subscriber: WorkspaceID(parent.String), Followed: followed,
				Events: ParentFollowedEvents(oneShot, updated.Valid), ParentFollows: true})
		}
		// A MEMBER OF A MERGE QUEUE'S SPACE IS FOLLOWED BY THE QUEUE'S OPEN
		// LEAD for its eviction (QueueLeadFollowedEvents).
		var lead sql.NullString
		err = s.q(ctx).QueryRowContext(ctx, `SELECT lead.id FROM workspaces w JOIN workspaces lead ON lead.id = w.parent_id
			WHERE w.id = ? AND w.queue_joined AND lead.leads = 'merge_queue' AND lead.closed = 0`, followed).Scan(&lead)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			loaded = withImplicitFollowing(loaded, WorkspaceSubscription{Subscriber: WorkspaceID(lead.String), Followed: followed,
				Events: QueueLeadFollowedEvents(), QueueLeadFollows: true})
		}
		out = loaded
		return nil
	})
	return out, err
}

// withImplicitFollowing adds IMPLICIT, a following its subscriber holds
// without a row (a parent's, a merge queue lead's), to SUBS, kept in
// subscriber order. A subscriber that subscribed explicitly follows by its
// subscription alone, continually, and an implicit following of no events (a
// parent whose update is spent) follows nothing.
func withImplicitFollowing(subs []WorkspaceSubscription, implicit WorkspaceSubscription) []WorkspaceSubscription {
	if implicit.Events == 0 {
		return subs
	}
	for i := range subs {
		if subs[i].Subscriber == implicit.Subscriber {
			return subs
		}
	}
	at := 0
	for at < len(subs) && subs[at].Subscriber < implicit.Subscriber {
		at++
	}
	return append(subs[:at], append([]WorkspaceSubscription{implicit}, subs[at:]...)...)
}

// endWorkspaceSubscriptionsInTx deletes every workspace subscription WS holds
// as a subscriber, inside the caller's transaction, answering how many it
// ended. SetClosed calls it in the transaction that marks WS closed.
func endWorkspaceSubscriptionsInTx(ctx context.Context, tx *sql.Tx, ws WorkspaceID) (int64, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM workspace_subscriptions WHERE subscriber = ?`, ws)
	if err != nil {
		return 0, err
	}
	// A CLOSED WORKSPACE IS TOLD NOTHING MORE, so its untold notices go with
	// its subscriptions (workspacenotices.go).
	if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_untold_notices WHERE subscriber = ?`, ws); err != nil {
		return 0, err
	}
	// Its follows in the Watcher end with its life (watcherservice.go): the
	// closed flag this transaction writes ends every one of them at once. The
	// pull requests it owns are free for another to own.
	if err := disownAllInTx(ctx, tx, ws); err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
