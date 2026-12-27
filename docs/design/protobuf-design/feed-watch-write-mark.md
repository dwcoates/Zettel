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
  statement deletes an `entry` row. Evidence: code. The witness rests on the
  FIRST row never being deleted: a rewrite of the store's file keeps every row's
  position, key and insertion time, and a purge of old conversations has to keep
  that row or give the witness another ground.
- A store build that meets a table it does not know takes the file as a foreign
  one and removes it. Evidence: code. This is why no table holds the database's
  identity: rolling the build back would cost the owner the record.

## Landed changes

One increment, in `src/proto/src/store/v1`.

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
  earlier frame's own write would claim lines still behind it. After the replay
  every frame states one, and one that is no write repeats the mark the watch
  has already come through.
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

A frame that is NO WRITE (a streamed fragment, an open block's start said again)
states the mark the watch has already come through: the reader takes any unmarked
frame after a resume for the start of the replay, and holds a conclusion until a
marked frame ends it.

## The daemon's own re-opens

The daemon opens `shim.v1.WatchAgent` again after its retry pause, after a
reconnect, for a replaced shim, and in the daemon a handover moved the workspace
to. It stated `known_through` alone, so it lost exactly what a cut tail lost: a
tool call that finished while a deploy replaced the shim stayed drawn as running
until something wrote its row again. The feed keeps its rows across every
bring-up but a bind, so nothing else repaired it.

### Landed changes

- `conversation.v1.HistoryWriteMark { string value }`: the store's mark as the
  daemon holds it, a message of its own for the reason a pointer has one.
- `shim.v1.WatchAgentRequest.updated_since = 6`: the mark, BESIDE
  `known_through` and not another arm. A refused mark needs the pointer to go
  back to, and only the daemon holds it once the shim was replaced.
- `shim.v1.WatchAgentResponse.restated = 4`: an entry the record already held
  when the watch opened.
- `shim.v1.WatchAgentResponse.written_through = 5`: the mark each frame brings
  the caller to, its page included.
- `shim.v1.WatchAgentResponse.caught_up = 6`: the mark moved on a write whose
  entry this caller is not sent, because the page already carried it as it
  stands. When that line is the
  one that states the replay's mark, dropping the frame dropped the mark, and
  the next open was told everything again. An arm of its own, because a frame
  with no arm is what a caller records as one it does not know. It is sent only
  to a caller that stated `updated_since`: one that did not may be a daemon
  older than the arm. Such a caller keeps the mark before the withheld line,
  which brings more on the next open and never less.
- `store.v1.OpenAgentSessionRequest.updated_since = 8` and
  `store.v1.WatchAgentSessionResponse.restated = 4`: the same pair at the store.

### One open, and the store says what is history

- THE PAGE IS THE CATCH-UP'S, UNCHANGED: what was first written since the
  pointer. The watch then begins at the mark. A line whose row the book held as
  of the page's own transaction is `restated`; one first written later is a
  `line`. The store is the one party that can tell them apart, because a pointer
  is opaque to everyone else.
- Two opens, one by the pointer and one by the mark, was the other shape. It
  leaves the two answers to be ordered against each other by a caller that can
  compare neither pointers nor marks.
- A line on the page is restated too, since the store keeps no memory of a page.
  The shim withholds it when it is unchanged.
- A gap wider than one page is closed by the same replay: what the page stopped
  short of is restated.

### Why a restated entry is not a live one

The watcher judges a live frame by what is happening now: a terminal closes the
turn it finds open, a prompt opens one, a context cut starts a new stretch of
the conversation. A frame that is months or seconds old may do none of that.
`sessionwatcher/restated.go` draws a restated entry by a PAGE's rules:

- It is always drawn, and it moves no pointer. The feed takes it as a page of one
  entry that leaves the running turn the one it was
  (`FeedSink.OnEntryRestated`): an old prompt drawn as a page's took the live
  turn's place in the feed, and the vendor process dying then ended the wrong
  turn.
- A terminal closes a turn only when its own stamp names an open one, so a
  missed terminal never ends a later turn.
- A prompt opens no turn, but one that says it was folded ends its own joining
  turn, restated or on the opening page. The shim writes a fold's row once and no
  terminal comes for a turn that never ran, so a fold missed while no watch stood
  left that turn in flight for good. It ends even when it already stands in
  flight, since the end of the turn it joined can be served first.
- A context cut is an edge the views missed only when its PLACE is later than
  where the conversation stood when this watcher first knew it
  (`watcher.beganAt`) and no watch served it. Otherwise, or when either place is
  unknown, it is only drawn. Not having seen an older cut proves nothing: a
  reader's page load draws cuts and routes none, and a watch resumed from another
  daemon's pointer does not know what that one drew. Taken for an edge, an old
  clear would drop the summary the workspace has since set.
- An activity reaches the footer, the sidebar and the topbar only when its stamp
  names an open turn. It never ends a standing `api_retrying`
  (`OnActivityRestated`), since it may be older than the call being retried. It
  does restart the footer's count of the vendor's silence: a call that returned
  unseen handed the turn back to the vendor, and the count from before the call
  would read `waiting` at once.
- An ask that was answered goes the live way, so an answered question is put
  away. One still open is drawn, with no second notification.

### The pointer and the mark travel together

`sessionwatcher.Held` is one watch's pointer and mark, and the only shape either
is kept, handed to the next watcher, or sealed into a handover's carry in. A
frame that states no mark leaves the one held, which is then older than it could
be: the next open is told more than it missed, never less. A frame whose arm the
daemon does not know leaves it too, since what the frame carried reached no view.

Where the conversation stood when a watcher began is no part of the pair, and is
in no carry. The first newest page a reader loads says it, and nothing raises it
after: a page a reader loads while no watch stands can hold a cut no watch served,
and a place raised past that cut would lose it. For the same reason the first page
says nothing while a pointer is held and no stream stands. What a watch serves
never says it, a row or a catch-up page, since an old row re-written and a row
written late are served as those rows. A cut on a catch-up page is judged by the
same place when both are known, and is the edge it always was when either is not.

### Versions that meet

| Pairing | What happens | Record |
|---|---|---|
| Old daemon, new shim | It states no mark, so it is sent no `restated` frame, and it skips the marks. | none: as before |
| New daemon, old shim | The field is ignored and the page states no mark. The daemon keeps its own. | `daemon.sessionwatcher.mark_unanswered`, INFO |
| New shim, old store | The answer is not the stated mark, so the pointer alone was used. | the shim's, INFO |
| A mark the database cannot resume from | The shim opens by the pointer alone. | the shim's, INFO |
| New daemon, a carry an old one wrote | Pointers without marks. | `daemon.sessionwatcher.reopened_without_mark`, INFO |
| Old daemon, a carry a new one wrote | The marks are fields of their own beside the pointers, which it reads as it always did. | none: as before |

### What a re-opened watch still does not carry

- A watch that was cut before it was ever served an entry holds no pointer, and
  opens on the tail alone.
- AN UPDATE BETWEEN A READER'S PAGE AND THE TAIL'S FIRST MARK. A watch that was
  served nothing takes its pointer from the newest page a reader loads and its
  mark from its own opening. An entry of that page updated after the page was
  read and before the tail stood is on neither, as before marks. The next write
  of that entry repairs it.
- The two cases under "What a resumed watch still does not carry".
