# The feed's open carries the names its text links

A page linked the workspace names in its text only when the mention stream
first pushed, which was after the feed's first rows were drawn, so it drew
most of its first texts twice. The `.proto` files are the contract. This file
records what changed, why, and what the schema does not say.

## Evidence

- Observed live, 2026-12-26: 107 page loads spent 74 ms each, on average, on
  mention pushes in their first minute.
- Observed on the bench, 2026-12-26: the names were applied 117 to 130 ms after
  the rows were placed, and 6 of the 9 texts drawn by then were drawn again.

## Assumptions, settled without a question

- The change is additive: one optional field on an answer, its type imported
  whole from the frontend package.
- The daemon and the webapp are the only systems involved. Emacs opens no feed.

## Landed changes

### 1. `zettel.v1.OpenFeedSuccess.mentions`

- WHAT: the open answers the viewer's `frontend.v1.WorkspaceMentionTargets` on a
  first open of the workspace's own root feed.
- WHY: a page that holds the names before it places a row draws each text once.
  Opening the mention stream sooner would only make the double draw rarer.
- CONSEQUENCES:
  - The open waits for the sidebar's queued changes to apply, because
    `sidebar.Resolver.MergedRows()` does. The wait is `mentions_ms` on
    `daemon.server.open_feed`.
  - The stream's first push repeats the set. It names no change, so the page
    draws nothing for it.
  - A page that holds a set of the stream's keeps it. The answer may be the
    older of the two, and the stream never sends a set twice.
  - A daemon older than the field leaves it unset, and the page links the names
    when the stream brings them, as before.
- REJECTED: placing the rows only once the stream has pushed. The first paint
  would wait on a second round trip.
