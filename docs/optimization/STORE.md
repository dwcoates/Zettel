# The record store: what is slow or heavy, ranked

Led by `perf-store`, under area 9 (`PRODUCTION-PERFORMANCE.md`). Read on
2026-12-23 from the metrics store, the store's log, and private copies of the
database and its write-ahead log (WAL). No profile session was used.

## What was measured

| What | Measured |
| --- | --- |
| Database | 3,617 MB in 925,823 pages, none free |
| Write ledger with its three indexes | 2,069 MB, 7,626,050 rows |
| Entries, without their indexes | 1,231 MB, 689,768 rows |
| Ledger rows of the live stream (no source file) | 7,209,581, which is 94.5% |
| Written to disk | 10.6 GB in the last 6 hours; 10.5 GB a day over the 7 days before |
| Of that, checkpoints | 2.9 to 12.6 GB a day over 2026-12-20 to 2026-12-22 |
| Checkpoints | 11,173 in four days: 7,836 because the writer went quiet, 3,337 because the log grew |
| One commit | 25 pages on average, from 123 commits in one WAL |
| Footprint over 6 hours | 215 MB on average, 321 MB at most |

- The footprint read between 94 and 463 MB in samples over the 60 hours before,
  so the 0.93 GB average in the area's list is not reproduced. Memory is not
  ranked below.
- The WAL reached 788 MB at 20:39 while 72 conversations were active, then fell
  back to 16 MB at 20:41. Every sampled checkpoint in that stretch had copied the
  whole log.
- That stretch was live traffic, not a re-read of old transcripts: all 3,336
  cursors were on the current conversion and none was healing.

## Why the ledger never shrinks

- The sweep removes a row by its distance behind its file's cursor. A stream
  write has no file, so its row is kept forever, by design.
- The shim sends one batch at a time, in order, and resends only the batch at the
  front of its queue. Once a later batch of the same shim lands, no earlier one is
  sent again.
- Of the newest stream rows, 94% name a write that a later write of the same row
  has already replaced, nearly all of them updates of an activity in progress.
- Most of the rest name the write the entry holds now. `entry.write_id` records
  that one too, under a unique index, so the ledger row repeats it.
- Some shim write ids are fixed names that a restarted shim can mint again, such
  as `lost:<run>` and the boot sweep's closings. A rule that drops ledger rows must
  keep absorbing those.

## What the disk writes are made of

Read on 2026-12-24 from the metrics store, the newest 60,000 ledger rows, and one
copy of the live WAL.

| Day | 12-14 | 12-15 | 12-16 | 12-17 | 12-18 | 12-19 | 12-20 | 12-21 | 12-22 | 12-23 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| GB written | 0.9 | 19.9 | 13.2 | 0.03 | 1.2 | 4.1 | 7.2 | 8.5 | 35.4 | 8.4 |

- The middle day is about 8 GB. The last 24 hours wrote 67 GB, and 32 GB was read.
- The 67 GB is load, not a fault of one build: commits an hour rose from about
  2,500 to 47,000 at 20:00 on 12-23, and the GB an hour from 1 to between 15 and 20.
  Each commit cost about 350 KB before the rise and after it.
- **A scattered 4 KB page costs 16 KB on this disk.** 1,500 scattered pages written
  to a test file cost 16 KB for each distinct 16 KB group they touched, and 64 MB
  written in order cost 64 MB.
- One commit appends 32 pages to the WAL, 128 KB in order. The checkpoint then
  copies them to scattered places, which costs about 310 KB more. The copy is about
  70% of what the store writes.
- A larger checkpoint copies a repeated page once. Per page logged, log and copy
  together cost 13.7 KB at 1,000 pages a checkpoint, 11.9 at 4,000 and 10.0 at
  16,000. That is one WAL of 26,030 pages.
- A larger database page is not the answer: every WAL frame would grow with it.
- 55% of the commits hold only streamed fragments, though 78% of the rows are
  fragments. A shell command makes most of the rest: two commits, its start and its
  result, and never more.
- The database grew from 3.79 to 4.29 GB in about five hours.

## Rows nobody can ask for

Counted on 2026-12-24 from the store's own index, the daemon's records and the
transcripts on disk. The sizes are from a sample of 55,000 rows.

| Whose conversation | Conversations | Rows | Frames |
| --- | --- | --- | --- |
| A workspace the daemon still holds | 265 | 106,315 | 415 MB |
| No workspace, but its transcript is on disk | 187 | 94,038 | 221 MB |
| Only a fork reads it | 2 | 2,230 | 5 MB |
| **Nobody: no workspace, no fork, no transcript** | 956 | 209,798 | 489 MB |

- Rows the store never serves in a page (session updates and residue) are another
  343,388 rows and 170 MB.
- The store has no call that deletes a conversation. The daemon's purge of a
  finished workspace deletes its transcripts and its record, and leaves its rows
  here forever.

## The list

1. **Stop the ledger's growth.** Record only what the entry row cannot answer, and
   keep a replaced progress write only as long as its producer can resend it.
2. **Shrink the file through the store's own code.** On a copy, removing the
   stream rows and rewriting the file left 1,566 MB. It cannot be one step at
   startup. The times taken are void (see the rewrite's design).
3. **Write less per commit.** Indexes and the ledger are most of a commit's pages.
   - The unique index on `entry.write_id` is 14% and the ledger 30%.
   - The two run indexes are 9%. Only shell-run rows need the first, and no
     statement uses `entry_run_write_seq`.
4. **Commit less often.** The last section has the design. One row is rewritten up to hundreds of times while it
   streams, and each rewrite is a commit of its own.
5. **Touch fewer scattered pages.** The copy is most of the writes, so an index on
   a hashed key costs more than its size says. Then raise the 1,000-page trigger:
   16,000 pages saves about 27% for a WAL of 64 MB.
6. **Bound the WAL under constant load**, so that the log restarts without waiting
   for a quiet moment.
7. **Measure the store itself**: requests and latency by method, queue wait,
   commits, pages written, checkpoints, ledger rows. This lands first or with
   item 1, so that every later claim is read from the metrics store.
8. **Opening a feed**, and the 32 GB read a day: measure both once item 7 is in,
   then set their goals.
9. **Delete a purged workspace's conversations**, as a step of the daemon's purge.
   The purge is already owed until every step is done, so a store that is down
   delays it and loses nothing.
10. **Compress large frames.** "Design: large frames are stored compressed" has it.
11. **A watch that is opened again can miss an update.** This is a fault, not a cost,
    and it was there before this work. After a broken link the daemon states the last
    line it holds, and the store serves only lines first written after that one
    (`pageWrittenAfterSQL`). A line it already held that was updated or withdrawn
    while no watch stood is served by neither the page nor the watch. A response that
    ended in that time never settles until its page is loaded again.
    - After `store-live-fragments` one more case has the same cause. An open block whose
      text is only in its row, after a store restart or a quiet spell, is brought up to
      date for such a reader by the next fragment, and not by the opening itself.
    - **Between the shim and the store this is built**, in `store-outage-feed-recovery`
      (`docs/protobuf-design/feed-watch-write-mark.md` on that branch). Each frame of a
      watch states a write mark, and a watch that was cut is resumed by the last one. It
      lands before `store-live-fragments`.
    - **A frame that is no write** (a streamed fragment, or the start of an open block
      said again) repeats the mark its watch has already come through. So a frame without
      a mark means one thing: more of the replay follows. `store-live-fragments` does
      this when it merges that branch.
    - **What is left** is the daemon opening its watch on the shim again. It still states
      only a line, so `shim.v1` and the daemon have to carry the mark too.
12. **The record ends some runs that still run.** A fault, not a cost. The store takes
    the settle of a call for the ending of the run that the call started
    (`closeDetachedByOrigin`). The live database shows it, read on 2026-12-24:
    - All 303 subagents that a `SendMessage` resumed were closed within a second of
      their announcement, by the send's own settle. So none was among the live work
      while it ran.
    - A shell call that a stop cuts settles too, although the shell it launched may go
      on. Read from the code: no such row is in the live database.
    - The rule: a cut call ends no run, and a result the vendor returned does. Three
      shell runs in the record have such a result as their only ending, and their
      transcripts show that it was right.
    - The end of a resumed run is already on record: the shim writes it in a row of its
      own, after the announcement, in all 303. So the send's settle will end no run
      either, and that row will.
    - The shim's part of this deploys before the store's. Until then an old shim could
      write a lost subagent over the message that was sent.
      `sidecar-run-endings` builds the store's part.
13. **Answer without gzip.** Every client reaches the store over a local socket, yet
    the answers to its producers and to the daemon were compressed.
    - Before, on the live store (one approved profile, 2026-12-24): 24% of all it had
      ever allocated, 18 of its 61 MB of live heap, and 4.4% of its CPU time.
    - After: no answer of either service is gzip, by construction. The metrics
      listener still compresses for a scraper that asks, and the numbers above may
      hold a share of that. The store's footprint and CPU are to be read from the
      metrics store once this is deployed.

## Goals

| What | From | Goal |
| --- | --- | --- |
| Database | 3.6 GB | under 1.2 GB |
| Ledger | 7.6 million rows, 2.1 GB | under 100,000 rows, 20 MB |
| Written per commit | 350 KB | under 100 KB |
| Written on an ordinary day | 8 GB | under 1 GB |
| Written on a day as busy as 12-24 | 67 GB | under 7 GB |
| WAL at its largest | 788 MB | under 64 MB |

## Design: the ledger holds only what the entry row cannot answer

What the ledger guarantees today, and must go on guaranteeing: a write that was
applied once is never applied again, even after a newer write replaced it.

- **A row's current write is absorbed by `entry.write_id`**, which is unique and
  never expires. It needs no ledger row.
- **A shim's batches are numbered.** Each batch names its writer (one random id per
  shim process) and its number, counted from 1 and unchanged on a resend. In the
  batch's own transaction the store keeps the writer's highest committed number and
  the answer it gave. A batch at that number is answered with the stored answer, and
  a lower one with success. Neither applies anything.
- **The number answers before the content is judged.** A batch at or below its
  writer's highest number gets its answer whatever validation now says of it, and
  only a wrong writer id or number is refused outright. A batch can commit under one
  build of the store, lose its reply to that build's replacement, and be resent to a
  build with stricter validation. Refused there, the shim would send its rows again
  under new numbers, and a replaced progress write would be applied twice. The
  lookup needs no write slot: two builds never hold the database at once, and within
  one build the same bytes validate the same way.
- **A numbered batch puts nothing in the ledger when a write lands.** The write goes
  in only when another write replaces it, in the replacing transaction.
- **A replaced progress write of a numbered batch goes in nowhere.** Progress is the
  `update` arm of a response, a thinking block or a subagent, and the `progress` arm
  of any tool (the vendor's per-call beat). Every one of those ids comes from the
  vendor message's own uuid, so no restarted shim mints it again. A shell run's
  output (`AgentBash.tail`) is not progress.
  - One case is kept: progress that a write of the SAME batch replaces, when that
    write is neither progress nor the unit's end. All of the batch's progress in
    that row is kept, not only the last. The store build before this one does not
    know numbers, so after a rollback it judges a resent batch write by write, and
    forgotten progress would take the row back from the newer write.
- **Every other replaced stream write is kept**, because a restarted shim can mint
  its id again. These were about 0.1% of the newest 300,000 stream rows.
- **A batch without a number is recorded as today**, each write as it lands. That is
  every file-plane batch and every shim started before the change. A replaced write
  that is already in the ledger stays as it is.
- **A file-plane write is recorded as it lands, numbered or not**, because only the
  batch that lands it says which file and offset it came from, and the sweep needs
  both. So `entry.write_id` is asked for stream-plane writes alone. Asked for a
  file-plane write whose ledger row was swept, it would absorb a re-read that is a
  restamp today.
- **File-plane rows stay under the existing sweep.** They were 416,469 of the 7.6
  million. Recording them only on replacement would need each entry's own source
  file, which the row does not hold: a row can be replaced from another file.

Two cases a simpler version gets wrong, each needing its own test:

- One batch can hold two writes of the same row. If its reply is lost, the whole
  batch comes again, and the first of the two must still be absorbed. The batch's
  number does that.
- When a late write lands after a unit's conclusion, the store writes the
  conclusion again (`concludedAfter`). The row then names the conclusion's write,
  so the late write's own id has to go in the ledger.

What the build showed:

- No code deletes an entry row. A retirement and the hook sweep both leave the row
  naming its write, and a restamp replaces one file-plane id with another. Taking
  over a row and concluding a unit again are the only two ways an id is dropped.
- The writer table grows by one small row per shim process, and nothing removes
  them. Each holds an id, a number and one answer, which is nearly always empty.
- **A failed deploy would have deleted the live database, so this lands in two.** A
  deploy that fails after its store restart puts the previous store build back, and
  that build read any table it did not know as another shape and recreated the
  database. Every table added in place before this one carried that risk.
  - First, the store keeps a database at its own schema version that holds tables
    it does not know, and names them in its log. It also asks `entry.write_id` when
    absorbing, and records a replaced write the ledger lacks, while still recording
    every write as it lands. That build adds no table, so rolling it back is safe.
  - Second, once that build has deployed, the writer table and the numbered batches.
    A rollback then lands on a build that keeps the file and absorbs what this one
    left out of the ledger.
- **One rollback case is accepted.** A tool call's row can go back from its start to
  an older beat, until the next beat or the conclusion replaces it. The start stays
  in the ledger, and a beat over a start is that row's ordinary state. It takes
  three things together:
  - this build is rolled back;
  - the reply to a shim's batch holding the beat is lost at that moment;
  - the sidecar lands the call's start before the shim resends the batch.
- What a rolled-back build writes is all in the ledger, so the numbers it did not
  see need no repair when this build returns.

Why numbers, and not "a later batch has landed": the shim's store client speaks
HTTP/1.1, so requests do not share one ordered connection. An attempt the shim
gave up on could still reach the store after its next batch. With numbers that
attempt is absorbed whatever the timing.

A batch refused as malformed is sent again one row at a time. The refused batch
committed nothing, and each single row takes a number of its own.

A handover between shims flushes first and is refused while the store lacks a row,
so the next shim can start a writer of its own at 1.

The rows already in the ledger stay readable and are absorbed as before. Clearing
them is the next section's work.

## Design: the store rewrites its own file while it serves

Tried on a private copy, 2026-12-23, the file read into memory first. **The times are
void**: the machine was overloaded between 20:35 and 21:20. Take them again on a
quiet one. The sizes and row counts stand.

| Step | Time |
| --- | --- |
| Drop `write_ledger_upsert_key`, 397 MB | 1.3 s |
| Drop `write_ledger_source` and `entry_run_write_seq` | 0.4 s each |
| Copy the ledger rows worth keeping, 421,669 of 7.6 million | 15 s |
| Drop the old ledger | 3.3 s |
| `VACUUM INTO` a new file, 1,688 MB | 41 s |

An earlier drop of the first index, without reading the file in first, took 56 s,
also void. Whatever the times, a drop holds the writer throughout, and dropping
alone leaves the file at 3.6 GB. So nothing is dropped in the live file:

- **Build a second file from a read snapshot**, beside the live one, with no hold on
  the writer. Tables are copied in key order and indexes are built after, and only
  what is worth keeping is copied.
- **Leave behind** `entry_run_write_seq` and `write_ledger_upsert_key`, which nothing
  reads, and two kinds of ledger row. Every other ledger row is copied.
  - A row whose id an entry names, because the entry absorbs it.
  - A row with no source file whose entry is a concluded response or thinking block.
    The shim takes all of those ids from vendor message uuids, and the sidecar's
    batches without a cursor hold only closings of lost runs. Should a shim older
    than batch numbers still resend one, `concludedAfter` keeps the block concluded.
- **It needs the numbered batches first**: until an entry's own `write_id` absorbs a
  resend, its ledger row cannot be left behind.
- **Record what changes meanwhile.** From the moment of the snapshot the one write
  connection notes the key of each row it inserts, updates or deletes, in memory,
  through SQLite's pre-update hook. Rounds then copy those rows until a round is
  small.
- **Swap under the write slot.** Reads are paused, the last round is copied, the new
  file is flushed, every connection to the old file is closed so that SQLite
  checkpoints and removes its WAL, and the new file is renamed over the old one. A
  WAL of the old file must never sit beside the new one: the rename happens only
  once that WAL is gone, so a crash at any point leaves one whole database.
- **A rewrite cut short leaves nothing behind.** The half-built file is deleted at
  the next start, and the live one was never touched.
- **When it runs**: when the file would shrink by at least a third, judged from free
  pages and from the retired tables and indexes still in it. That is once for the
  live database, and again only if it is ever needed.

To settle before it is built: how long the swap holds reads and writes on a copy,
and how far the WAL grows behind the snapshot, since it cannot restart until the
copy ends.

What is left after it is about 1.7 GB, short of the goal. Entries are 1,275 MB of
that, 980 MB of it frames. More than half of the frame bytes are in the 7% of rows over
4 KB, so compressing large frames is the step that reaches the goal.

## Design: a streamed fragment is delivered, not stored

Of the newest 376,000 stream writes, over 55 hours on the private copy:

| What a later write of the same row had replaced | Writes |
| --- | --- |
| Thinking blocks | 279,194 |
| Responses | 62,858 |
| Shell calls, nearly all "still running" beats | 14,298 |
| Subagents | 787 |

- Text and thinking are 91% of the writes. Of 103,306 instants at which the store
  committed, 75,151 (73%) held nothing else.
- The stored row gains nothing from them. A fragment is only what was added since
  the one before, so a row holds the last few words of a block, never its text. The
  contract already says a lost fragment is not recovered and that the closing frame
  carries the whole text.
- So the store hands a fragment to the watchers of its book and writes nothing. A
  batch of fragments alone takes no write slot and no commit, which should also make
  streamed text arrive sooner while the disk is busy.

### Who holds the text of an open block

Today nobody can replay it. The row holds the last fragment alone, so a page read in
the middle of a block shows a few words, and a daemon that already gathered the text
adds them a second time. A crash of the shim leaves the row with those few words.

After this change the store holds the whole text of each open block in memory, and
the block's row serves it:

- **A start says what has arrived so far.** The start of a response and of a thinking
  block each gain an optional text: everything up to now. A reader that gets a start
  sets its text to that, so a start can be served again at any time. This replaces
  the special rule for the daemon that an earlier version of this design needed.
- **A fragment says where it begins**: the length of the block's text before it, in
  UTF-8 bytes, a unit the proto states because the shim counts UTF-16 on its own. The
  store adds it to the text it holds and hands it to the watchers.
- **Short blocks never touch the disk between their start and their end.** Of 403
  blocks, half were open under 2.7 s and nine in ten under 7.1 s. The store writes
  the text of a block into its row, as such a start, once it has been open 10 s and
  every 10 s after while text arrives. All blocks due are written in one commit.

| What happens in the middle of a block | What the reader gets |
| --- | --- |
| A page is opened, or opened again | The start with the text so far, then the fragments after it |
| The daemon hands over or crashes | The same: its successor opens the book and starts from the store's text |
| The store restarts as planned | It writes every open block's text into its row before it exits |
| The store crashes | The next fragment's position does not match the row. The store says so in its answer, and the shim writes a start with all the text it holds |
| The shim crashes or restarts | The store still holds the text, and the 10 s write puts it in the row |
| The user stops the turn, or it fails | The shim closes the block with the text that arrived, as today |
| The whole machine goes down | The text up to the last write, at most 10 s old. Today: the last fragment |

### What has to hold

- **Order.** Fragments and commits of one book reach a watcher in the order the shim
  sent them, under the lock that already covers a commit and its publish.
- **The handoff from page to live.** A watch opens under that same lock: it joins the
  live lines and copies the text of the book's open blocks in one step. It then
  serves the replay, each open block's start with its text, and the live lines. A
  copied start is dropped if the replay holds a newer write of the same row, so a
  block that closed meanwhile is never opened again.
- **A closed block stays closed**, whichever plane closed it. A fragment, the 10 s
  write and the shim's start with all its text each look at the row first, the two
  writes in their own transaction, and do nothing to a closed one.
- **A resend delivers once.** The batch's number answers, kept in memory for a batch
  that commits nothing. After a store crash the position catches it.
- **Memory is bounded.** A block's text leaves memory when it closes, or once it is in
  the row and nothing more has arrived for an interval. A later fragment reads it
  back from the row.
- **An old shim** sends fragments without a position. The store records those as it
  does today.
- **Only text and thinking.** A withheld thinking block sends a token estimate, which
  is delivered and not kept: the next one replaces it. A subagent's update carries
  running totals that a page opened later needs, so it is stored as today. So are
  the "still running" beats, 4% of the stream writes: the feed's tool rows read the
  last beat's time (`toolcall.go`, `sendmessage.go`).

### In the daemon

From `perf-webapp-feed`'s review. A block can now start more than once, and its start
can carry text:

- **A fragment is placed, not appended.** One that begins at the end of the text is
  added; one already covered is dropped. A gap is a broken guarantee: it is logged at
  ERROR and the book is opened again, which brings a start with the whole text. A
  fragment without a position, from an old shim, is appended as today.
- **A start for a settled block draws nothing**, as a late fragment does today.
- **A start never shortens a text.** After a store crash the row can hold less than the
  daemon does, until the shim sends its start. A start whose text is a beginning of
  the held text leaves it as it is.
- **One block under two ids** (`settledWholeContaining`, `reconcileDivergentProse`): a
  start with text asks too. The checks go on matching the end of the whole. A late
  reader now holds a block's text from its beginning, exactly as a reader who was
  there all along, whose text matches once it is complete. So no rule for a matching
  beginning is added: one word at the start of a block could match another block of
  the turn, and the wrong bubble would go.
- **The learned speed** counts from the length of the text at the first fragment after
  a start with text. A start that only repeats what is held does not reset it.
- **The reveal.** A start's text drawn into an empty block carries no pace, so the page
  draws it whole. When the block already held a part of it, the pace is sent as usual.
- **Thinking** draws nothing for an empty start, so a withheld block never flashes a
  card, and draws when the start has text.
- **The footer** (`chips.go`, `applyResponse`) takes only an empty start as the
  beginning of the wait for the first token.
- **The stall watch** does not take a start served again as a sign of life.

### In the shim

From `perf-shim`'s review:

- **The text stays in the converter**, in `unsettled`, which gathers thinking text too.
  The writer does not reach into it. `createPersistence` is handed a function that
  answers a block's start entry with all its text, by activity id, and the writer
  calls it when the store reports a position that does not match.
- **A block that has closed answers nothing**, and the writer then sends nothing, never
  an empty start: its closing frame is already on the way. A block held at a
  `message_stop` until the turn's end still has its text in `#heldForTurn`, so it is
  answered from there.
- **That start may be ahead of the queue.** It holds fragments the writer has not sent
  yet. When those arrive the store finds them covered and drops them, which is not a
  mismatch: only a fragment that begins past the end of the held text is one.
- **The length is a running count** per block, in UTF-8 bytes, never measured again
  from the whole text.

Every row of the table and every rule above gets a test.

Files outside this team: `convert/stream-events.ts` (`perf-shim`), which must also
gather thinking text as it does a response's, and `response.go` and `thinking.go` in
the daemon's feed resolver (`perf-webapp-feed`), with the footer's `chips.go`. Each
team reviews its part. The proto comments that say a start is empty on purpose and a
lost fragment is not recovered change with it.

## Design: large frames are stored compressed

Measured on 9,000 rows picked at random, with deflate at its middle level:

| Frames of at least | Share of rows | Saved, of all frame bytes |
| --- | --- | --- |
| 256 B | 96% | 58% |
| 1 KB | 43% | 54% |
| 4 KB | 16% | 42% |

A frame of 1 KB or more is compressed. That leaves about 0.55 GB of the frames'
1.2 GB, and brings the rewritten file from about 1.7 GB to about 1.05 GB. The code
chosen below leaves 2 to 3 points more than deflate, about 0.03 GB.

- **What a stored frame is says so itself.** A compressed frame starts with a zero
  byte, then its plain length, then the compressed bytes. No protobuf message
  starts with a zero byte, since field number 0 does not exist, so a stored frame
  can never be read as the other kind. There is no new column.
- **One function reads a stored frame and one writes it.** Every
  `proto.Unmarshal` of an `entry.frame` goes through the reader, and a source check
  refuses another. A frame that does not decompress to its stated length is the
  same loud failure a damaged frame is today.
- **The reader lands and deploys first.** A build that cannot read a compressed
  frame would fail every page holding one, and a deploy can be rolled back by one
  build. The writer lands after the build with the reader is the one a rollback
  returns to.
- **The writer uses the encoder's `EncodeAll`.** The reader holds the stated length
  to the size the compressed bytes claim before it allocates, and the encoder's
  streaming form claims none, so the reader refuses what that form writes.
- **New rows are compressed as they are written**, outside the write slot, since the
  frame is built before the slot is taken. A row that is replaced within seconds is
  not worth it; once fragments are no longer stored there are few of those.
- **Old rows are compressed by the file rewrite**, which already copies every row,
  so the live file never pays for a separate pass.
- **Opening a feed must not get slower.** A page reads fewer overflow pages and
  spends time decompressing. The reader is timed on pages of real shape before the
  writer lands, by `zettel_store_rpc_seconds` for the page call. If the page call's
  median rises, the threshold goes up or a faster code is used.
- Anything else that opens the database and reads frames, such as the debug skill's
  queries, learns the same form in the writer's change.
- **The code is zstd** (`github.com/klauspost/compress/zstd`, default level), not
  the standard library's deflate. It reads a frame in about half the time at every
  size and writes one in about a third of it, for 2 to 3 points more space.
  - Medians, measured 2026-12-24 over 200 pieces of this repository's documents and
    source at each size, the two codes taken in turns, at load averages above 80.
  - A zstd frame ends with a checksum, so a changed byte is refused as well as a
    wrong length.
  - The bytes 1 to 7 begin no message either. A later form can take one, so there
    is no separate byte naming the code.

| Plain size | Left, deflate | Left, zstd | Read, deflate | Read, zstd | Write, deflate | Write, zstd |
| --- | --- | --- | --- | --- | --- | --- |
| 1 KB | 52.9% | 56.1% | 6.4 us | 4.0 us | 26 us | 8 us |
| 2 KB | 46.9% | 49.7% | 10.3 us | 5.1 us | 34 us | 12 us |
| 4 KB | 42.7% | 45.3% | 17.4 us | 7.3 us | 51 us | 20 us |
| 10 KB | 38.0% | 40.1% | 38.1 us | 16.5 us | 124 us | 49 us |
| 40 KB | 33.4% | 35.4% | 143.9 us | 67.1 us | 782 us | 233 us |

## Design: fewer checkpoints, and a log that restarts

- **The growth trigger goes from 1,000 to 16,000 pages**, 64 MB of log. On one live
  WAL that takes log and copy together from 13.7 to 10.0 KB a page logged.
- **The idle trigger goes from 2 seconds to 60.** Most checkpoints of an ordinary
  day are idle ones, and each copies again the pages the next burst rewrites. The
  log is durable without the copy, so waiting risks nothing.
- **Why the log grows under load.** It restarts only when a write begins with every
  page copied. Under constant load new commits arrive during each copy, so that
  moment never comes: 155 MB was seen on 12-24 and 788 MB the evening before.
- **The copy is followed by short ones.** When a growth checkpoint ends and pages
  are waiting again, another starts at once, at most three. Each copies only what
  arrived during the one before, so the last one ends between two commits and the
  next write restarts the log. None of them holds the writer.
  They stop early at a copy that moved nothing, because a reader holds the log.
- **The bound.** At four times the trigger, 256 MB, the last of these copies holds
  the writer, so the log restarts unless a reader still pins it. That is the one
  case in which a write waits for a copy, and it is recorded at INFO with the
  frames copied and the time the writer was held.
  - It holds the writer only when the copy before it left nothing it saw behind.
    Otherwise a reader's backlog, seconds of copying, would be copied with every
    write waiting. The next growth checkpoint tries again.
  - The database file is synced before the writer is taken. SQLite syncs it after a
    copy only when no commit landed during that copy, so the earlier copies leave
    their pages unsynced and the last one would sync them all while every write
    waits: 436 and 443 ms with 65,365 frames copied before it. Synced first, beside
    the writer, for 614 and 444 ms, the writer was held 4 and 1 ms. No write landed
    during those syncs. What does land is copied while the writer is held.
  - A sync that fails is an error record, and the writer is not taken that time.
- **Every copy starts from its own reading under the writer, and is skipped when
  nothing waits.** That keeps out the WAL-reset bug of the bundled SQLite 3.51.2
  (https://www.sqlite.org/wal.html, section 11), in which a commit restarts the log
  as a checkpoint starts and a later checkpoint skips pages. The log restarts only
  when every frame is copied, and only this job copies them, so nothing else may
  checkpoint the database beside it. A writer outside the store is not covered: a
  `sqlite3` shell that writes checkpoints by itself past 1,000 pages, so the live
  database is opened from outside read-only. The short copies end at one that
  reached the log's end, since the next write then restarts the log by itself.
- **Growth is counted by the log's salt.** The job told a restarted log only by its
  frame count having fallen. A new log already past the old mark was counted from
  that mark, so its checkpoint came at up to twice the trigger.
- A reader that pins the log is reported as today, about a minute after the first
  checkpoint that finds nothing it can copy. A checkpoint that a reader cut short,
  or that copied nothing, has a check of its own a minute on, which writes do not
  put off. On a store written to at least once a minute, the first checkpoint is a
  growth one, so the log can reach 64 MB before the pin is seen.
- A read in progress when a write begins also keeps the log from restarting at that
  write. The next complete copy gives it another chance.
- Opening the store after a crash reads the whole log once: 25 to 76 ms at 64 MB,
  and 121 to 185 ms at 256 MB. It is not felt, so the trigger stands.
- **An orderly stop pays more.** SQLite copies what still waits when the store
  closes: 352 to 368 ms at 16,000 pages, against 27 to 33 ms at 1,000. A copy
  beside the writer takes 376 to 645 ms.
- All of these were measured on 2026-12-24 on a synthetic 1 GB database whose
  writes touch pages at random, at load averages of 40 to 80, with the files in the
  system's cache. The live file is four times that size.

## Design: a purged workspace's conversations are deleted

**Waits for the owner**: see `OWNER-TODO.md`. The owner ruled on 2026-10-27 that
the daemon only reads the store.

- **What may go** is a conversation that no workspace the daemon holds names, that
  no fork's lineage names, and whose transcript is gone. A fork reads its parent's
  conversation from the store after the parent is purged, so a book a fork names
  stays until the last such fork is purged.
- **Who decides**: the daemon alone knows workspaces and forks. It answers from one
  read of its own records, and names the conversations to delete, never the ones to
  keep. A mistake in the list then keeps rows, and does not delete them.
- **How it reaches the store**: a service of its own on a socket of its own, with
  one call that deletes one conversation. The daemon still cannot write or change a
  line of any conversation, and the read-only service stays read-only.
- **When**: a step of the purge, before the transcripts are deleted and before the
  record is forgotten. A purge is owed until every step is done, so a store that is
  down delays it and loses nothing. Deleting a conversation twice does nothing.
- **What goes with it**: the rows of its book and of every agent below it, their
  places, ask, turn and delivery lines, the agent, workflow, detached work and task
  rows, and the ledger rows. Its files' cursors go once the transcripts are deleted.
- **How much at once**: small batches through the bulk tier, so that no turn waits.
- **The write marks must survive it.** A mark proves which database it came from by
  the first `entry` row, which nothing deletes today (`internal/db/writemark.go` on
  `store-outage-feed-recovery`). Deleting the conversation that holds that row would
  make the store refuse every open watch's mark, and each would go back to resuming by
  its last line. So the proof has to move to something no deletion touches first.
- **The 956 already orphaned** go through the same call, once, from the same
  question asked of every conversation in the store.

## Checked: SQLite's WAL-reset bug

SQLite 3.51.2, which every module bundles, can corrupt a database when a commit
restarts the log just as a checkpoint starts (sqlite.org/wal.html, section 11).

- **The store cannot meet it.** Its one checkpoint job starts only when a reading
  under the writer found frames waiting, and the log restarts only once all of them
  are copied. Every checkpoint path added later must keep both rules.
  `internal/db/checkpoint_test.go` pins them: a checkpoint with nothing waiting is
  skipped whether or not it holds the writer, a commit that lands after the reading
  is added to the same log, and only one statement in the store checkpoints.
- The daemon's and the learn service's databases have one writing connection each, so
  one process cannot meet it. Two daemons share a database for a moment during a
  rollout. That case was not examined.
- The fix is in SQLite 3.51.3, `modernc.org/sqlite` v1.46.2, which needs Go 1.25. The
  repository builds with 1.24. It should come with the next toolchain upgrade.
