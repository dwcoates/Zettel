package sessionapi

// askreconcile.go — retiring an ask the views stand that the session no longer
// holds.
//
// AN ASK LIVES ONLY IN THE PERMISSION GATE OF THE SHIM THAT ASKED IT. When that
// shim dies without a teardown, nothing ever settles the ask, and every view
// that stood it (the feed's card, the footer, the sidebar, the merge sink, the
// roster's attention marker) goes on standing it: every answer is refused
// `no_open_ask`, and a typed prompt is routed to the dead ask, so the
// workspace can never be prompted again (2026-11-11,
// explanation-engine-remote-control).
//
// Two moments find the contradiction, and both settle the ask through
// settleAbandonedAskLocked, which routes an abandoned settle down exactly the
// path a live settle takes:
//
//   - AT ATTACH (retireAsksAbsentFromFactsLocked): the session's facts name
//     every ask the shim's gate holds (SessionStarted.open_asks), so an ask
//     the views stood before this watcher started that the facts do not name
//     is one no gate holds.
//   - ON A REFUSED ANSWER (AbandonRefusedAsk): the shim's `no_open_ask` for an
//     ask the feed still stands is the same contradiction, found late.

// AskKind names which identity space an ask's id lives in.
type AskKind string

const (
	// AskKindQuestion is a question batch (conversation.v1.AgentQuestionId).
	AskKindQuestion AskKind = "question"
	// AskKindPermission is a consent ask (conversation.v1.AgentPermissionId).
	AskKindPermission AskKind = "permission"
)
