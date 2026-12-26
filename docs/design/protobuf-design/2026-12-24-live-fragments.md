# A streamed fragment says where it begins, and a start can carry the text so far

A piece of streamed text or thinking is about 80% of the rows the record store writes, and the stored row never holds the text, only the last piece. If a fragment says where in its block it begins, and a block's start can say everything that has arrived, the store can hold an open block's text in memory, hand fragments to readers without writing them, and serve the whole text to a reader that arrives in the middle.

Designed autonomously (no co-design was asked for). The behavior on every side is `docs/optimization/STORE.md`, "Design: a streamed fragment is delivered, not stored".

## Assumptions

- Objective: a reader that opens a book in the middle of a block gets the text so far, a fragment costs the store no commit, and a gap in a block's text is always noticed and always filled.
- Systems: the shim, which counts and states positions and answers a misplaced fragment; the store, which holds the text; the daemon, which places fragments and takes a start's text. The sidecar writes no fragments. The webapp sees neither message.
- The change is additive. No package version goes up and the store's schema version does not move.
- One shim writes a block's fragments, one batch at a time, in order.
- A block's text only grows, so every text any side holds for it is a beginning of the same whole. That is what lets "the longer one stands" settle every disagreement.

## Iteration sequence

1. Where a fragment begins, on both kinds of block.
2. The text so far, on both kinds of start.
3. The store's answer when a fragment does not follow what it holds.

## Landed changes

### conversation.v1.AgentResponseUpdate.begins_at_byte (3) and conversation.v1.AgentThinkingTextDelta.begins_at_byte (2)

- WHAT: the length of the block's text before the fragment, in UTF-8 bytes. Optional.
- WHY A POSITION, NOT A COUNTER: a position says whether the fragment is missing, covered or next against any text a reader holds, however the reader got it. A counter says so only to a reader that has seen every fragment.
- WHY UTF-8 BYTES: the wire is UTF-8, the store and the daemon measure a string in bytes at no cost, and the shim, whose strings are UTF-16, keeps a running count. The unit is stated by the proto because the two sides count differently on their own.
- WHY OPTIONAL: zero is a real position (the first fragment), so a missing one must be told apart from it. Unset is a shim older than the field, and the store then records the fragment as it always did.
- WHY NOT ON THE WITHHELD ARM: an estimate has no text and each one replaces the last, so it has no place in anything.

### conversation.v1.AgentResponseStart.markdown_so_far and conversation.v1.AgentThinkingStart.text_so_far

- WHAT: everything that has arrived in the block. Optional, unset for a block that has opened and is silent.
- WHY ON THE START AND NOT A NEW ARM: an older reader that meets a new arm draws nothing, while one that meets a start it knows opens the block as it always did. The start already means "this stream now carries this block", and the text is where the block stands as it says so.
- WHAT IT CHANGES: a start may now be served more than once. The comments on both `oneof`s said to expect exactly one, and the comments on both starts said they were empty on purpose. Both now state the new rule.
- WHY A START NEVER SHORTENS A TEXT: after a crash of the store its row can hold less than a reader does.

### store.v1.WriteBatchSuccess.misplaced (4) and store.v1.WriteBatchMisplacedFragment

- WHAT: the blocks whose fragment the store could not place, each once, by `conversation.v1.AgentActivityId`, with an account for the log.
- WHY IN THE SUCCESS: the rest of the batch landed, and sending the batch again could not help. It is the same shape as `skipped` and `unplaced`.
- WHY THE ACTIVITY ID AND NOT THE UPSERT KEY: the producer answers from the text it holds per block, which it keeps by activity id. The upsert key is the store's own spelling of the same thing.
- WHY NO TEXT OR LENGTH TO ACT ON: the producer always answers with the whole text, so a number would only invite sending a part. The two positions are in the account.
- `store.v1.WriteBatchSuccess`'s own comment said the whole batch is durable. It now says which entries are not, and what bounds the loss.

### shim.v1.WatchAgentRequest.places_fragments (7)

- WHAT: the daemon says, on each watch it opens, that it reads a start's text and places fragments. The shim states positions only in a block that opened while the last watch said so.
- WHY: a daemon older than this change takes every start for an empty one and CLEARS what it has drawn. The store says a block's start again after a quiet spell, a restart or a cut watch, so such a daemon would lose text on screen until the terminal frame. With no position stated, the store records each fragment and says no start again, and that daemon sees what it always saw.
- WHY PER BLOCK: a daemon is replaced under a running session, and a block that changed over in the middle would have pieces the store cannot join.
- WHY NOT IN THE STORE'S READS TOO: a block without positions is a row in every read, so the one flag settles the pages as well.

### store.v1.WatchAgentSessionResponse

- No field changed. Its comment says which frames are no write: an open block's start with its text, and a placed fragment.
- WHEN SUCH A START IS SERVED: as the stream begins, and again just before the first fragment of a block the store reads back from its row. A reader that joined while the store held no text of the block was given no start, so without the second one it could meet a fragment past its text.
- WHY A READER WITH A GAP DOES NOT OPEN THE BOOK AGAIN: a start with the whole text comes before every fragment a reader could miss the text of, so a gap is a fault to be found, not one to be worked around. It costs one bubble's text until its terminal frame.
- A TEXT WRITTEN INTO THE ROW TAKES A NEW WRITE NUMBER, and no line is handed out for it. So a watch cut before that write and resumed by its mark is given the row by its replay, also when nobody holds the block any more. Without the number it would wait for the block's next fragment, and a block that went quiet would stand short until its terminal frame.

## Old and new sides together

- A NEW SHIM WITH AN OLD STORE: the store keeps the unknown fields inside the frame and stores every fragment as before, so a reader is given what it was given before plus positions. It never answers `misplaced`. A page opened mid-block serves the last fragment, whose position is past an empty text. The reader records the gap once and its bubble stands until the block's next start or its terminal frame.
- AN OLD SHIM WITH A NEW STORE: no fragment states a position, so each is stored as before and nothing is held in memory. Its reader appends each one, as before.
- AN OLD DAEMON WITH A NEW SHIM, whichever store: it does not state `places_fragments`, so the shim states no positions and everything is as before. Only a block that opened under a new daemon and is met by an old one, which takes a rollback in the middle of the block, can be cleared on screen until its terminal frame.
- A NEW DAEMON WITH AN OLD SHIM: nothing states a position or carries a text, so it appends, as before.
- A WATCH CUT AS THE STORE IS REPLACED, resumed by its mark: a new store serves the open block's start with its text. An old store coming back serves the row the new one left, a start with the text, and records the fragments that follow as rows.
- ROLLING THE STORE BACK: a row holding a start with text is served as a start by the older build, unknown field and all, so a new daemon still reads the text and an old one draws an empty bubble until the terminal.
- ROLLING THE SHIM BACK: a block belongs to one shim process unless it is handed over, and two builds whose carried state differs never hand over.

## Vetting

- That a generated Go and TypeScript binding keeps an unknown field through decode and encode: relied on for the two mixed cases above. Pinned by a store test that stores and serves a frame with an unknown field.

## Meeting the write mark

`store.v1.WatchAgentSessionResponse.written_through` came from
`store-outage-feed-recovery`. This change adds no field to it.

THE MARK SAYS WHICH WRITES HAVE BEEN SENT ON THIS WATCH, and that stays true of a
frame that is no write: its caller still stands where it stood. So every frame
after the replay states a mark.

- A line states its own write.
- A restated start or a fragment states again the mark the watch has come
  through: the handoff's `through` at first, then the last line's.
- The replay's last frame states the replay's newest write, and no earlier frame
  of the replay states any. So an unmarked frame of a new store means one thing, a
  replay with more to come.

With an open block and nothing to replay, the restated start carries the mark the
watch was resumed by. That ends the resume in the shim, whose code does not change:
it already takes a restated mark as no progress.

How the store does it:

- The watch's current mark is kept in the one place that sends, so no path sends a
  frame after the replay without it.
- A mark costs a digest, so the minted one is reused while the write number is
  unchanged.

A field saying "this frame is no write" was considered and refused: "unmarked" would
then have two meanings that the field exists to tell apart.

The rule for whoever reads a mark is stated on `written_through` itself.

Tests, in the store:

- a resume with an open block and nothing to replay marks the restated start with
  the mark resumed by;
- with a replay, only its last frame and what follows are marked;
- a fragment repeats the last line's mark.

In the shim: a resume whose first frame is a restated start holds no conclusion back.
