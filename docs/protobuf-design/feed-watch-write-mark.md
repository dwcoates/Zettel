# The write mark a cut feed watch is resumed by

A session's feed is a standing `store.v1.WatchAgentSession` the shim follows and
relays to the daemon. When that watch was cut (the store restarted, dropped it
for falling behind, or crashed), the shim opened the book again by the last
pointer it had served. A pointer names a line's position, which never changes,
so the catch-up carries only lines FIRST WRITTEN after it. A line at or below
it that was updated or retired while no watch stood was on no page, and before
every new watch's pin. A tool call that finished in that gap stayed drawn as
running for good.

Mode: autonomous. The change was approved with its shape ("an opaque
store-minted write mark", no table, no schema change) and left open to
correction on merit.

## Assumptions, and the evidence each rests on

- Every insert, update and retirement of a line takes the next global
  `write_seq`, and `WatchAgentSession` replays `LinesSince(pinSeq)`, updates and
  retirements included. Evidence: code (`internal/db/write.go`, `read.go`). So
  the store already had everything a lossless resume needs, except a way for
  the caller to name a write.
- `entry.position`, `upsert_key` and `first_inserted_at_ms` never change, and no
  statement deletes an `entry` row. Evidence: code.
- A store build that meets a table it does not know takes the file as a foreign
  one and removes it. Evidence: code. This is why no table holds the database's
  identity: rolling the build back would cost the owner the record.

## Landed changes

One increment, in `proto/src/store/v1`.

- `store.v1.StoreWriteMark { string value }`: how far through ONE BOOK'S WRITES
  a watch has come. Opaque. A message of its own, not a
  `store.v1.StoreItemPointer`, because a pointer names an item and a mark names
  a write, and neither can stand for the other.
- `store.v1.OpenAgentSessionRequest.opening`, arm `written_through = 7`: resume a
  cut watch. The page is empty and the token is pinned at the mark, so the
  watch's own replay carries every line written, updated or retired since, each
  once, as it stands now.
- `store.v1.OpenAgentSessionSuccess.written_through = 4`: the mark the tail
  begins at.
- `store.v1.WatchAgentSessionResponse.written_through = 3`: the mark this frame
  comes through. A live frame states its own write. THE REPLAY'S FRAMES COME IN
  PLACE ORDER, so only its LAST one states a mark, the replay's newest: an
  earlier frame's own write would claim lines still behind it. A frame that is
  no write states none.
- `store.v1.OpenAgentSessionFailure.stale_write_mark = 6`: this database cannot
  resume from the mark.

Both `written_through` answers are `optional`: unset is what a store older than
marks says, and a reader never has to guess.

## What a mark holds, and when it is refused

`swm1-<life>-<witness>-<write ordinal>` (`internal/db/writemark.go`).

- The LIFE is a random id drawn each time the database is opened. A mark of this
  life is good up to the newest write. A mark of an earlier life is good up to
  the newest write THIS life opened with, which refuses a database put back to
  an earlier state even after it has grown past the mark.
- The WITNESS is a digest of the book and the database's first row. It refuses
  another book's mark, and a mark from a database this one replaced.
- An ordinal of zero is before every write of every database, so it resumes
  anywhere.
- A malformed mark, or one stated on a `page_only` open, is `invalid_request`.

One case is not caught: a database restored by hand from a backup, whose store
restarts AGAIN after growing past the mark, with the shim never having opened in
between. The later life opened past the mark, and nothing in the file says it
was restored. Closing it needs a stored identity, which the rule above on
unknown tables forbids for now.

## What a resumed watch still does not carry

- A HOOK'S LINE. It is delivered live and never kept (`kindHookDropped`), so one
  written while no watch stood is on no replay, as it is on no page.
- A REPLACED DATABASE'S PAST. It refuses the mark, and then the shim's pointer
  as well (`stale_pointer`), which ends the tail as a failure that is no outage,
  as it did before marks. If the new book happens to hold a line at that
  position, the pointer is taken, and what the new book holds below it is not
  served. A database put BACK to an earlier state still holds the pointer's
  line, and there the pointer carries the tail on.

## Versions that meet during a deploy

- NEW SHIM, OLD STORE: the store states no mark, so the shim never uses the
  arm. A store put BACK under a shim that holds a mark ignores the arm it does
  not know, reads the opening as a repaint, and answers with no mark. The shim
  takes the missing mark as that answer and opens again by its last pointer.
  The token of the answer it did not use stays unspent in that store until it
  restarts: one for each live tail.
- OLD SHIM, NEW STORE: the shim ignores the fields it does not know and opens
  by `known_through`, which is unchanged.

Every return to the pointer is recorded at INFO, naming what may be missed.

## What the shim does with it

`agent-shim/claude/shim/AGENTS.md`, "A cut tail is resumed by its write mark".

Whoever adds frames that are NO WRITE to the watch (a live fragment, a restated
block start) states no mark on them, and has the reader tell them from a
replay's: it takes any unmarked frame after a resume for the start of the
replay, and holds a conclusion until a marked frame ends it.

## What is left: the daemon's own re-opens

The daemon opens `shim.v1.WatchAgent` again after its retry pause, after a
reconnect, for a replaced shim, and in the daemon a handover moved the workspace
to. Each states `known_through`, the newest pointer FIRST served
(`daemon/internal/sessionwatcher/route.go`, `noteServedLocked`). Read, not
reproduced, 2026-12-24:

- THE SAME DAEMON OPENING AGAIN LOSES THE UPDATE. The feed keeps its rows across
  every bring-up but a bind, and a reader already on the feed is sent only what
  the watch brings, so a row updated in the gap keeps its old state there until
  something writes it again. Opening the feed anew reads the newest page again
  once a live entry has come (`resolve/feed/book.go`, `planOpening`), and an
  older page not even then. This is the pause after a store outage longer than
  the shim's own retry schedule, a reconnect, and a replaced shim.
- A HANDOVER'S SUCCESSOR MOSTLY REPAINTS. Its feed starts with no rows and reads
  them from the store when a reader asks. It loses an update only of a page read
  before its watch stood.
- `shim.v1.StartTurn` LOSES NOTHING of its own: the main watch stands beside its
  page and serves the same writes.

Carrying the mark through is a second change, not a field:

- `shim.v1.WatchAgentRequest` has to state the mark BESIDE `known_through`, not
  as another arm: a refused mark needs the pointer to go back to, and only the
  daemon holds it once the shim was replaced. Every frame of
  `shim.v1.WatchAgentResponse` has to state its mark.
- The reader's openings, the deferred book and `engine/turn.ts` have to take a
  mark from a caller.
- The daemon has to hold a mark per watch, in `sessionwatcher.Pointers`, and in
  `rollout.CarriedPointers`, read by both the older and the newer daemon.
- WHAT WAS MISSED WOULD COME AS LIVE FRAMES INSTEAD OF A PAGE, and the watcher
  judges the two differently: a terminal on a page closes a turn only when its
  own stamp names an open one, and a context cut on a page is routed as caught
  up. The replay needs those page rules, so the frames have to say they are one.
