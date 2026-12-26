package promptqueue

import (
	"context"

	"zettel/daemon/internal/dlog"
)

// redriveKey marks a context whose submission RE-DRIVES an earlier attempt.
//
// THE MARKS LIVE HERE, in the lowest package that reads one, and nowhere else,
// so the handler and the queue read one mark rather than two that could
// disagree.
type redriveKey struct{}

// heldRedriveKey marks a context whose submission is a held prompt's re-drive.
type heldRedriveKey struct{}

// WithRedrive marks ctx's submission as a re-drive of an attempt its caller
// already made under the same idempotency key -- the held-prompt ingress's
// resubmission of a prompt a client could not hand to a live daemon. For such
// a submission the handler's ErrDuplicateSubmission is the EXPECTED answer when
// the earlier attempt did land, so it is recorded at INFO rather than as the
// WARN an unexplained duplicate is; and a refusal about a standing condition is
// the re-driver's to record, so the queue records it at DEBUG.
func WithRedrive(ctx context.Context) context.Context {
	return context.WithValue(ctx, redriveKey{}, true)
}

// WithHeldRedrive is WithRedrive for the held-prompt ingress, which goes through
// many workspaces' entries one after another: a submission whose first try still
// runs is told so at once (the handler's InFlightError), and the ingress looks
// again when that try ends, rather than wait here in front of all the others.
func WithHeldRedrive(ctx context.Context) context.Context {
	return WithRedrive(context.WithValue(ctx, heldRedriveKey{}, true))
}

// WithoutRedrive clears WithRedrive's and WithHeldRedrive's marks, for a
// submission of its own that a re-driven one makes on the way, such as a card's
// question sent on to the workspace answering the card: nobody re-drives that
// one, so its refusal is recorded at its own level.
func WithoutRedrive(ctx context.Context) context.Context {
	return context.WithValue(context.WithValue(ctx, heldRedriveKey{}, false), redriveKey{}, false)
}

// IsRedrive reports whether ctx carries WithRedrive's mark.
func IsRedrive(ctx context.Context) bool {
	marked, _ := ctx.Value(redriveKey{}).(bool)
	return marked
}

// IsHeldRedrive reports whether ctx carries WithHeldRedrive's mark.
func IsHeldRedrive(ctx context.Context) bool {
	marked, _ := ctx.Value(heldRedriveKey{}).(bool)
	return marked
}

// refusalLevel answers the level a refusal about a STANDING CONDITION (a merge
// in flight, a cold gate, no session, a move sealed away) is recorded at here.
//
// A live caller's refusal is recorded at LEVEL, the arm's own, answered for
// its caller to log at (dlog.Logger.Log). A RE-DRIVEN
// submission's is DEBUG: its re-driver retries it on a backoff for as long as
// the condition stands, and records the refusal itself, once per entry and
// refusal kind. At level here, one merge produced the same WARN on every retry
// of every held prompt waiting on it.
func refusalLevel(ctx context.Context, level string) string {
	if IsRedrive(ctx) {
		return dlog.LevelDebug
	}
	return level
}
