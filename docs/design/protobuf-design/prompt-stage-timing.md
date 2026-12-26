# Timing a prompt's stages: protobuf design record

Objective: every stage between a person's send command and the first drawn
answer is readable from the metrics store. The stages inside the daemon's
`SubmitPrompt` need no contract; the three edges that cross a process do.
Decided in autonomous mode, under the owner's delegation of metrics contracts.

Assumptions, each read from the code on 2026-12-23:

- The runtime that sees an interaction end measures it, from an instant that
  rides the channel already carrying the interaction (`/zettel-metrics` step
  4, `docs/design/protobuf-design/runtime-metrics.md` entry 8).
- Every runtime of one Zettel runs on one host, so a wall-clock instant is
  comparable across them, as `prompt_echo` already takes it to be.
- The shim forwards each response fragment as the vendor emits it, and the
  store pushes each write to a live watch as its own line. Only a re-opened
  watch's replay coalesces a row's writes.

## Landed changes

### 1. The submit instant is the send command's start

- What: `zettel.v1.SubmitPromptRequest.submitted_at_unix_ms` is redefined. It
  was the instant the submission was built; it is the instant the send command
  began. No shape changes.
- Why: in 30 logged sends the submission was built 3 to 14 ms after the
  command began, and the goal the echo is judged against is 30 ms.
- Consequence: `prompt_echo` figures from before the change read 3 to 14 ms
  low, which `skills/zettel-metrics/CATALOG.md` states.

### 2. A held prompt's echo is an event and a latency of its own

- What: `zettel.v1.WatchWebWorkspaceResponse` gains the push arm
  `held_prompt_echo = 5` (`zettel.v1.WebWorkspaceHeldPromptEcho`), and
  `zettel.v1.ReportedLatencyKind` gains `HELD_PROMPT_ECHO = 9`.
- Why its own arm and not a flag on `prompt_echo`: the arm says which draw ends
  the measurement, the row or the card, so a page never decides it. A flag
  beside the turn would be a bool selecting how its neighbor is read.
- Why its own latency: a held prompt waits for a different path through the
  queue and is drawn by a different component; mixed into `prompt_echo`, a
  slow card would read as a slow row.
- Why the held item's push does not carry the instant: the held section is
  state, replayed to every page that opens, so an instant on it would be timed
  again by a reload.

### 3. The first text's receipt rides the fragment, then its frame

- What:
  - `conversation.v1.AgentResponseUpdate` gains `optional int64
    first_text_received_at_unix_ms = 2`, set by the shim on the one fragment
    that is the first response text of a prompt's turn.
  - `zettel.v1.WatchFeedResponse` gains `optional WatchFeedFirstText
    first_text = 9`, set on the live `row` frame that first draws that text.
  - `zettel.v1.ReportedLatencyKind` gains `FIRST_TEXT_DRAWN = 10`.
- Why the fragment and not `conversation.v1.ConversationPlace.at_ms`: a place
  is stated once per block, when the block opened. The time from there to the
  first text is the vendor's, not Zettel's.
- Why the frame and not `frontend.v1.FeedResponse`: a row is drawn again from
  a page, a re-open and a resumed watch. On the frame, live delivery is the
  only way to have the instant, so history cannot be timed by construction.
- Why one fragment and not every fragment of the block: a page measures one
  draw. The cost is a lost sample when that fragment is superseded before the
  daemon reads it (a store watch re-opened at that moment), never a wrong one.
- Why beside `row` rather than a frame of its own: two frames would have to be
  paired by the page, and the instant is said of that row.
- The page always draws the push carrying `first_text` itself. Where a feed
  replaces a push still waiting to be drawn by the row's newer one, the waiting
  push that carries `first_text` is a barrier: replaced, it would take the
  instant with it on exactly the pages that draw late, and the latency would
  leave out its slow cases. Later pushes of the row replace only each other.

All three are additive, so no consumer breaks.
