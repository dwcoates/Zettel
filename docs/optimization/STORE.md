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
   startup. The times taken then are void.
3. **Write less per commit.** Indexes and the ledger are most of a commit's pages.
   - The unique index on `entry.write_id` is 14% and the ledger 30%.
   - The two run indexes are 9%. Only shell-run rows need the first, and no
     statement uses `entry_run_write_seq`.
   - **Measured again on 2026-12-26 and done**: "Checked: which index pages a commit
     touches" has the numbers and the one change that paid.
4. **Commit less often.** The last section has the design. One row is rewritten up to hundreds of times while it
   streams, and each rewrite is a commit of its own.
5. **Touch fewer scattered pages.** The copy is most of the writes, so an index on
   a hashed key costs more than its size says. Then raise the 1,000-page trigger:
   16,000 pages saves about 27% for a WAL of 64 MB.
   - Both are settled: the trigger is raised, and the two indexes on hashed keys are the
     two that every write is checked against, so they stay.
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
10. **Compress large frames.** Built on 2026-12-26. "Design: large frames are stored
    compressed" has it.
11. **A watch that is opened again can miss an update.** This is a fault, not a cost,
    and it was there before this work. After a broken link the daemon states the last
    line it holds, and the store serves only lines first written after that one
    (`pageWrittenAfterSQL`). A line it already held that was updated or withdrawn
    while no watch stood is served by neither the page nor the watch. A response that
    ended in that time never settles until its page is loaded again.
    - **This is built**, in `store-outage-feed-recovery`
      (`docs/protobuf-design/feed-watch-write-mark.md`). The frames of a watch state a
      write mark, and a watch that was cut is resumed by the last one, between the shim
      and the store and between the daemon and the shim.
    - **A frame that is no write** (a streamed fragment, or the start of an open block
      said again) repeats the mark its watch has already come through. So a frame without
      a mark means one thing: more of the replay follows.
    - **An open block's text reaches such a reader at the opening.** While the store
      holds the block, the watch is given its start with the text. Once the text is only
      in the row, after a planned restart or a quiet spell, the replay brings the row,
      because writing the text into the row moved the row's write number.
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

### Where it stands

Read on the live store on 2026-12-26, with the ledger, the checkpoints, the fragments and
the file rewrite deployed, and compression not yet.

**The first rewrite of the live file ran at 09:21 and worked at its first try.**

| What | Measured |
| --- | --- |
| The file | 5.30 GB before, 2.83 GB after |
| Ledger rows left behind | 8.2 million |
| The whole of it | 3 min 36 s: copy 93 s, indexes 9 s, `integrity_check` 16 s, comparison 98 s |
| Writes held | 31 ms |
| Reads held | 24 ms |
| The WAL at its largest | 61 MB |
| The look before it | 13 s, once: it measured the ledger and the retired indexes |

**What a streamed answer writes** is its start and its end, two commits, however long it
is. In the ten minutes before 09:19, 1,645 fragments reached their readers with no row and
no commit, and the text of the blocks still open was written into its rows once.

**A commit now writes 178 KB**, from 83 MB in 463 commits over the same ten minutes, two
starts of the store among them. It was 350 KB. A day's total is still to be read.

**The file is not at its goal.** Of the 2.83 GB:

- Entries are 2.09 GB, and 1.43 GB of that is in frames of 1 KB or more. By the table of
  the compression design, compressing them saves about 0.8 GB, which leaves the file at
  about 2.0 GB. That is an estimate.
  - It is 29% of the file, less than the third a rewrite used to ask for. So it counts as
    a saving for good, for which a fifth is enough.
  - The rewrite that does it runs once the old file has been kept its three days, on
    2026-12-29.
- The ledger is 0.34 GB, 1.32 million rows.
  - 391,000 rows are from before the batches were numbered and under a day old. The next
    rewrite may leave them behind.
  - 569,000 are the file plane's. The sweep keeps a file's rows until its cursor is 16 MB
    past them, and only 132 of 5,273 files are that long.
  - 363,000 are older rows of the stream plane whose entry the file plane has rewritten
    since.
- The rest is the indexes and the smaller tables. "Rows nobody can ask for" is the larger
  saving left, and waits for the owner.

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

A drop in the live file holds the writer throughout and leaves the file as large as it
was. So nothing is dropped there: the store writes a second, compact file and swaps it in.
Built in `agent-shim/shim-store/internal/db/rewrite*.go` and `readpool.go`.
Settled on 2026-12-24 with a prototype on a synthetic database of 531 MB. The live one was
never opened. Approved the same day with changes by `perf-store`, which are written in below.

### The copy

- **The second file is `events.db.rewrite`**, beside the live one. One connection of its
  own writes it and reads the live file, attached read-only. It is written with no journal
  and no flushes, because until the swap it is worth nothing and is deleted if anything
  fails.
- **It is copied in parts, each with a read snapshot of its own**, so the live WAL is held
  for one part and never for the whole copy. A part:
  1. takes the write slot, copies the last of the WAL into the file, takes the set of rows
     changed since the part before, opens its snapshot, and gives the slot back;
  2. brings every changed row it has already copied to what the snapshot says. It first
     removes all of them from the second file, across every table, and only then inserts
     any. Row by row, a unique value that moved from one row to another could clash;
  3. copies on in rowid order for about 2 s, commits, and lets the snapshot go.
- **Why the parts make one consistent database.** After every part, the second file equals
  the live one at that part's snapshot, for the rows copied so far. It holds for the first
  part, and each part keeps it: a row copied earlier either did not change since, or is in
  the set. The set and the snapshot are taken in one hold of the slot, so no commit falls
  between them. The second file is therefore never a mix of moments, and its unique
  indexes cannot meet a clash the live file did not have.
- **The other indexes are built after the tables**, with no snapshot held. Parts that copy
  nothing new then follow until one is small.
- **Any error while writing the second file ends the rewrite and deletes the file.** With no
  journal, a statement that fails halfway cannot be undone, so nothing is tried again on it.
- **Every table is copied**, one this build does not know included, with its rowids.
  `sqlite_sequence` is copied in every part, because SQLite does not report its own writes
  to it, and a position must never be given out twice.
- **A schema the copy cannot carry is refused** before anything is written: a table without
  a rowid, a virtual table, a trigger or a view. There is none today.

### What is left behind

- `entry_run_write_seq` and `write_ledger_upsert_key`, which no statement uses. They go
  from the schema too.
- A ledger row with no source file, **applied more than 24 hours before the rewrite
  began**, for which one of two things holds: a **stream-plane** entry names its id, or its
  entry is a concluded response or thinking block.
  - Older shims still send batches without numbers, and send one again when they lose the
    answer. Then the write's own ledger row may be all that stops the resend from landing
    over a newer write.
  - It happens to a conclusion the file plane has overtaken since. It also happens to a beat
    of progress, whose id nothing remembers once another write displaces it. The approved
    text set the age for the conclusion alone, and the review of the build found the second
    case.
  - The earlier text said any entry. That was wrong: `absorbedSQL` asks the entry for
    stream-plane writes alone, so a file-plane row left behind would absorb nothing.
    Every row with a source file is copied, and the sweep goes on removing those.
  - For a conclusion, the entry's stored frame decides, also for a row that was retired
    since: a retired row keeps the frame it last served. So a retirement during the copy
    changes nothing.
  - A conclusion that is undone during the copy ends the rewrite, because nothing says which
    rows were left behind for it. No commit of the store undoes one.

**Entries are copied before the ledger, and a left-behind row can come back.** The earlier
design missed this. A row is left out because an entry names its id. When a later write
displaces that id during the copy, `rememberDisplaced` finds the row already in the live
ledger and writes nothing, so no change is recorded and the second file never gets it. The
write could then be applied twice. The prototype lost 27 rows this way. So when a part
updates an entry, it first notes the id the second file's row named, then copies that id's
ledger row as well. With that, none were lost.

### 1. How long the swap holds reads and writes

The swap, in order:

1. Take the checkpoint's lock, copy most of the WAL, and wait for a moment without a read.
   Then take the write slot and copy the last changed rows.
2. Let go of the live file in the second file's connection, and flush the second file and
   the old one.
3. Stop new reads, wait for those in flight, and close the read and checkpoint pools.
4. Take the old file out of WAL mode under SQLite's exclusive lock, and keep the lock
   for as long as the old file is kept. Delete the journal that write leaves.
5. Close the second file. Check that nothing lies beside either file, give the old file a
   second name, `events.db.before-rewrite`, and flush the directory.
6. Rename the second file over the old one, and flush the directory again.
7. Open the pools on the new file, which puts it in WAL mode. Let reads and writes go on.

Writes wait from the end of step 1, reads from step 3. Seven runs on 2026-12-24, at a one-minute load
of 36 to 47:

| Load, by what it appends to the WAL | Writes held | Reads held |
| --- | --- | --- |
| About 2.6 MB a second, three times today's average (3 runs) | 90 to 128 ms | 23 to 47 ms |
| About 21 MB a second, 25 times today's (4 runs) | 279 to 990 ms | 100 to 341 ms |

- Most of it is flushing the new file, and copying a large WAL in step 4. Neither grows
  with the size of the database, because the bulk is flushed before the swap.
- So the swap starts only once a checkpoint has just run and a part found few changed rows.
- No run had a slow read in flight. One would add its own length to both, up to the bound
  in point 6.
- At a load of 138 to 162, a time that counts for little, writes were held up to 774 ms
  and reads up to 330 ms.

### 2. How far the WAL grows

Largest WAL while a 531 MB file was rewritten. The live file is eight times that, so one
snapshot would hold its WAL about eight times as long:

| | 2.6 MB a second | 21 MB a second |
| --- | --- | --- |
| One snapshot for the whole copy | 26 MB | 394 MB |
| Parts of 2 s | 24 MB | 317 MB |
| Parts of 2 s, each after a checkpoint in the slot | 6 MB | 148 MB |
| Parts of 0.5 s, the same | not run | 120 MB |

- **Parts alone are not enough.** SQLite restarts its log only when all of it is in the file
  and no reader still reads from it. Under constant writes that moment never came.
- **So the WAL is copied just before the slot is taken, and the last of it inside.** The
  snapshot then reads the file alone, and the next writer may restart the log while the
  part is still copying.
- **The one inside the slot is skipped when more pages wait than a part normally leaves.** A
  copy of 114 pages once took 3 s on a loaded host, and every write would wait for it.
- **The database file is flushed beside the writer first**, through a descriptor of the
  store's own. SQLite flushes it after a checkpoint only when no commit landed during the
  copy, so skipped flushes add up and fall on whoever copies last. Measured on 2026-12-24
  for the design of the checkpoints, the copy inside the slot took 440 ms without that flush
  and 4 ms with it.
- **A checkpoint outside the slot runs only after a reading under the writer found pages
  waiting**, and only one runs at a time. SQLite 3.51.2, the version the store runs, can
  corrupt a database when the log restarts as a checkpoint starts
  (`sqlite.org/wal.html`, section 11). While pages wait the log cannot restart, and nobody
  else can copy them. A checkpoint inside the slot is safe too, because no write runs. A
  test holds both.
- **It costs a short hold per part**: usually under 6 ms and at most 60 ms at the lower
  load, at most 211 ms at the higher one.
- With parts, the size follows the length of a part and not that of the database.

### 3. How changed rows are recorded

The pre-update hook on the one write connection notes the table and rowid of each row
written, in memory, only while a rewrite runs.

| Case | What happens |
| --- | --- |
| Rollback | The row stays noted. Noting too much is harmless: the part copies what the live file says |
| Delete | Noted by its rowid. The part removes it, finds nothing to copy, and it is gone |
| A changed text key | The rowid stays the same, so the whole row is copied again under it |
| A changed rowid | The driver cuts the new rowid to 32 bits. No statement moves one, and a test holds that. An update whose rowids differ ends the rewrite |
| `INSERT OR REPLACE` | The hook reports each row it removes, then the new one |
| `DELETE` with no `WHERE` | The hook reports every row |
| A table without a rowid | The hook reports 0 for every row. Such a schema is refused |
| The write connection is replaced | The hook would be gone. Each part, and the swap, checks that the connection is the one the hook was set on, and ends the rewrite if not |
| Another process writes to the file | The hook sees nothing. SQLite's `data_version` on the write connection moves for another connection's commit and not for its own. Each part, and the swap, reads it and ends the rewrite if it moved |
| The set reaches 200,000 rows | The hook stops noting, the set is dropped, and the rewrite ends. No write fails. The prototype held at most 3,401 |

### 4. Where it can be cut short

The swap never relies on the last close to clear the WAL. It takes the old file **out of
WAL mode** (`PRAGMA journal_mode=DELETE`), which copies the WAL in, deletes it and
rewrites the header. The connection is first told to keep its lock across writes
(`locking_mode=EXCLUSIVE`), so the exclusive lock that ends the WAL is held from there on.
A shell or the doctor script cannot start a new WAL in that time.

**The lock is kept after the swap, until the old file is deleted or the store ends.** SQLite
looks for a log by name. A process that opened the old file before the swap and first reads
it afterwards would find the new file's log beside the live name and mix the two, and its
own writes could take frames out of that log. With the lock it is told that the database is
locked. One case is left: the lock ends with the process, so such a process is not refused
once the store has restarted. Nothing in Zettel keeps the file open that long without
reading it.

**One journal has to be deleted by hand.** SQLite ends a write by deleting its rollback
journal, but while it keeps the lock it only zeroes the journal's header. The new file must
never be opened beside that file. So the swap deletes it, under the same lock, after
checking that the header is zeroed. The flush of the directory before the rename makes the
deletion last. A journal whose header is not zeroed ends the rewrite and is left to SQLite.

| The process dies | On disk | The next start |
| --- | --- | --- |
| During the copy, or in steps 1 to 3 of the swap | The live file with its WAL; half a second file | Deletes the second file, opens the live one |
| Step 4, while the old file leaves WAL mode | The live file with its WAL or a rollback journal, both its own | SQLite recovers it; the second file is deleted |
| Step 5 | The live file, whole, with nothing beside it; the second file | The same |
| Step 5, after the second name is given | The same, and `events.db.before-rewrite` is the live file itself | Removes that name, then the same |
| Step 6, after the rename | The new file, whole, with nothing beside it; the old one under its second name | Opens the new one |
| Step 7 | The new file with its own WAL | An ordinary start |

- The prototype was killed at six points of the swap. Each time the next open passed
  `integrity_check` with every entry, on the old file up to the rename and on the new one
  after it.
- The rename needs the `-wal`, `-shm` and `-journal` of both files to be gone. It checks,
  and ends the rewrite otherwise.
- **A power cut** can reorder what the disk keeps. So the new file is flushed in full
  before the swap and again in it, and the directory is flushed before the rename and
  after it, the second time before the new file can get a WAL.
- **The change to WAL mode is flushed in full before the log has a frame**, at every start
  and in step 7 (`makeWALModeLast`). A power cut that kept the frames and lost the mode
  would leave a log that the next start takes for another database's.
- **Each is a full flush** (`F_FULLFSYNC`), which on macOS is the only kind that reaches the
  disk itself. Go's `File.Sync` does that there. An ordinary `fsync` would not.
- **A kill proves nothing about a power cut.** The flushes and their order are argued here,
  and a test pins the order and the kind. Nothing measured them.
- **The old file is kept for three days** as `events.db.before-rewrite`. Nothing reads it:
  it is there for a person to repair from. The daily look then deletes it, and no rewrite
  starts while it exists.
- The start deletes the second file only while it holds the store's lock on the database,
  and only beside a live file that is not empty. No step of the swap leaves the live name
  without its file. When somebody has removed that file, the second one may be the last
  whole copy, so the start is refused and deletes nothing.
- **The old file gets a full flush too, before its WAL is deleted** in step 4. SQLite
  flushes only what its last copy of the WAL writes, and most of the WAL is copied before.
  What that last copy does write is flushed in full as well (`checkpoint_fullfsync`).
- **A start never replaces the live file by an empty one because of something that passes.**
  Before this change a start that met a full disk or a lock deleted the database, and the
  daily look would then have deleted the kept one. Now only a file SQLite calls damaged or
  no database, or one with a foreign schema, leaves its place. It is set aside, never
  deleted, and not even that while the old file is kept: then the start fails and names the
  file to repair from. It also fails when the live file is missing or has no tables beside
  a kept file, because `sqlite3` leaves an empty file where it finds none. A version this
  binary superseded is still deleted, and takes the old file along.
- **A log is never lost for want of its database.** SQLite deletes a log it finds beside a
  missing or empty database, so the start looks first (`logalone.go`) and fails when that
  log holds frames. It fails too when the database beside the log has left WAL mode, as
  the kept file has: SQLite would write the live file's log into it.

### 5. Disk space

Before it starts, the free space must hold the live file's used pages (the most the second
file can need), 1 GB for the WAL and other growth, and a tenth of the file. Otherwise it
does not start, and one INFO record gives both numbers. The old file gives nothing back for
three days, so the check never counts on its space: what is free must be enough beside it.
The same goes for a database that was set aside (`events.db.set-aside-*`), which nothing
deletes by itself: it never stops a rewrite by being there, and the record gives its size.

### 6. Reads, watches and the checkpoint

- **Every read takes a lease on the read pool** and gives it back when its rows are closed.
  The swap stops new leases, waits for those out, then changes the pool. A waiting read
  starts on the new file and sees no error, only the wait.
- **The wait has a bound of 4 s**, about three times the slowest read on record (1.4 s at a
  load of 151). It must be rare, so the swap waits for a moment without a read first.
- **No code waits for the write slot, or for a second lease, while it holds one.** The swap
  holds the slot while it waits for the leases, so both would stand still for the whole
  bound. A check of the source holds it.
- **Watches hold no connection.** They follow `write_seq` and positions, which are copied as
  they are.
- **The checkpoint and the swap share one lock**, so neither runs inside the other.
- **The store's own two descriptors move to the new file.** Closing one drops every lock
  SQLite holds on that file in this process, so each is closed only once no connection is
  left on it: the `-shm` one when the last connection has left the WAL, the one on the
  database file with the lock on the old file, when that file is deleted.
- **If anything fails before the rename**, the store carries on with the old file. When
  another process has it open, nothing about it changed, and only the pools are opened
  again. After any other failure every connection and both descriptors are closed and the
  file is opened as at a start, because which locks and settings a connection still holds
  depends on where it failed. In the prototype an outside `sqlite3` was noticed in 0.1 ms
  and the live file stayed whole.
- **Both of these get three tries, a minute apart.** Reads and writes go on in between, and
  parts keep the second file up to date. A failed try is one INFO record with its cause.
  Only the third is a failure, recorded at ERROR.
- **Once the new file has the name there is no way back in the process.** If it cannot be
  opened then, the store stops with an error and the next start opens it.

### 7. Rollback

The build before opens the new file. Its startup compares tables, not indexes, and adds
only its own four lineage indexes. No statement in it names either retired index. It must
be the build with numbered batches, since only that one asks the entry about an id, so this
lands after `store-ledger-numbers` has deployed. A rollback in the middle of a copy leaves
`events.db.rewrite` on disk until this build returns.

### 8. When it runs

- It looks 10 minutes after a start and once a day after that.
- **It runs when at least a third of the file would go, or a fifth that would never
  come back.** Free pages are filled again by the rows to come, and are read from the
  header. Three things go for good: retired indexes, ledger rows nobody asks about, and
  what long frames shed by being compressed.
  - The frames are judged by 4,000 rows, each compressed as a rewrite would. A row that
    is compressed already, or does not shrink, counts for nothing.
  - Only while a retired index is present does it also measure the ledger and that
    index, and judge from a sample of ledger rows how many would stay.
- **A finished second file goes in however little it saved** (2026-12-26). It used to be
  deleted when it was not a third smaller, and then the same look would have led to the
  same rewrite every day. One that saved nothing at all is a failure, because the look
  was wrong. Both files are measured once the second is whole, since the live one grows
  while it is copied.
- One goroutine runs it, so there are never two.
- **Not within 24 hours of a failure**, across restarts. `events.db.rewrite-attempt` is
  written before the copy and removed on success or an orderly stop, so an attempt that
  killed the store counts as a failure too.

### 9. The second file is proven before the swap

The rewrite replaces the only copy of the conversations, so it proves the second file first:

- **SQLite's own `integrity_check`**, which also sets every index against its table. It
  holds no snapshot.
- **Every row of every table is compared**, in parts again. Such a part first brings the
  changed rows up to date, as any part does, then compares the next rows under the same
  snapshot. A row the second file has and the live one lacks is a difference too.
- **Every ledger row that is missing is checked against the rules above.** This half is
  timed on its own.
- **A changed row is compared as it is copied**, from then on and in the swap itself, so no
  row reaches the new file unproven.
- **It compares what a row says, not how it is stored.** Each column can state how it is
  written and how it is read back. An entry's frame is the one that does.

A difference ends the rewrite and is a failure. In the prototype the copied rows took 1.8 to
5.7 s, with no hold beyond that of a part.

### Measured on synthetic databases

By the store's own code on 2026-12-24, on an M4 Max at a load of 27 to 50, while the
database was written and read. The databases were 420 to 590 MB.

| What | 50 writes of 6 KB a second | about 170 writes of 40 KB a second |
| --- | --- | --- |
| Pages a part finds waiting for the slot, the most | 118 (57 parts) | 2,711 (21 parts, 90% under 341) |
| The longest a part held the slot | 6.6 ms | 65 ms |
| The full flush beside the writer before each part | 43 ms at most | 69 ms at most |
| The largest the WAL grew | 17 MB | 486 MB |

- **`PartPages` stays 256**, 2.2 times the 118. Under the heavier load some parts find
  more, so they leave the copy to the next one and the WAL starts again less often. The
  private copy of the live store took about two stream writes a second.
- **One rewrite reached the swap**, 450 to 261 MB in 44 s and at the first try. Writes were
  held 91 ms and reads 79 ms.
- **The full flush in WAL mode** (`makeWALModeLast`) was 10 ms of that. At a start it took 8
  to 59 ms after an orderly close, and 114 ms on 590 MB that nothing had flushed.

### Not measured

- Anything at the live file's size. The first real run is the measurement, so its times,
  its held time and its largest WAL go to the log and the metrics.
- The cost of judging how much would go (point 8), and the time of the missing-row half of the
  comparison (point 9).

### What it leaves

About 1.7 GB before frames are compressed, short of the goal. Entries are 1,275 MB of that, 980 MB of it frames. More
than half of the frame bytes are in the 7% of rows over 4 KB, so compressing large frames
is the step that reaches the goal.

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
  batch of fragments alone makes no commit, and takes the write slot only to read a
  block back from its row, which should also make streamed text arrive sooner while
  the disk is busy.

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
  sent them. One lock covers the held text and the hand-out of lines, and nothing
  slow. A transaction hands its lines out under it before it gives the write slot
  back, so watchers get transactions in the order they committed.
- **The handoff from page to live.** A watch opens under that same lock: it joins the
  live lines and copies the text of the book's open blocks in one step. It then
  serves the replay, each open block's start with its text, and the live lines. A
  copied start is dropped if its row is no longer a start, so a block that closed
  meanwhile is never opened again.
- **The window after a commit and before its hand-out.** A watch does not wait for the
  write slot, so it can open while a row is closed on disk, its block is still held
  as open, and its line is still to be handed out. A reader there reads the memory
  first and the rows second.
  - The settled row wins over the held text. A page lays the text over a start only.
    A watch reads the row of each copied block after the replay. The replay alone
    is not enough: a page read in the same window has pinned the closing write, so
    the replay after it is empty.
  - No line comes twice. The replay already read the commit, and a live write at or
    below the replay's newest `write_seq` is dropped.
  - Nothing is missed when the snapshot was taken just before the commit. The watch
    joined before it read, so the hand-out that follows reaches it, above the
    replay's newest `write_seq`.
- **A closed block stays closed**, whichever plane closed it. A fragment, the 10 s
  write and the shim's start with all its text each look at the row first, the two
  writes in their own transaction, and do nothing to a closed one.
- **A resend delivers once.** The batch's number answers, kept in memory for a batch
  that commits nothing. After a store crash the position catches it.
- **Memory is bounded.** A block's text leaves memory when it closes, or once it is in
  the row and nothing more has arrived for an interval. A later fragment reads it
  back from the row.
- **A block read back is started again.** A watch opened while nobody held the block
  was given no start, so its reader may have less text than the row. The store hands
  out the block's start with the row's text just before that fragment. The first
  fragment after a restart of the store goes the same way.
  - Both go out in one step under the lock, so no watch joins between them.
  - The write slot is held from the read of the row to the hand-out. No close can
    commit in between, and none is still waiting to be handed out, so a closed block
    is seen closed. Without the slot, a page could show a close that is committed and
    not handed out, and its watch would then get the block's start and never the
    close. A batch takes the slot this way once per quiet spell of a block, once per
    restart of the store, and when its fragments trail a close the sidecar wrote
    first.
  - A batch that writes rows too can carry a block's fragments and its close. A page
    read between its commit and its hand-out shows the close already, so those
    fragments name the close beside them, and that page's watch is not sent them.
  - A watch resumed by its write mark while the block is not held gets the row from its
    replay, text and all. A write of the text takes a new write number for this alone:
    no line is handed out for it.
  - A watch opened by a line alone, which only a side older than the marks still does,
    gets the text with the next fragment, not before. Until then its reader keeps what
    it had.
  - After a crash the row may say less than a watcher holds. A start never shortens a
    text, and a fragment past the row's text is a mismatch the shim answers.
- **Builds of different ages work together.**
  - An old shim with the new store sends fragments without a position. The store
    records those as it does today, and holds no text of such a block.
  - An old daemon with a new shim: it would clear what it has drawn at a start said
    again. So the daemon says on each watch that it places fragments, and the shim
    states positions only in blocks that open under such a daemon.
  - A new shim with an old store: the store does not know the position and records the
    fragment as today, with the field kept, since it stores the message whole. It
    never asks for the whole text. A daemon that opens in the middle of a block sees
    fragments at positions past what it holds, records one ERROR for the block, and
    its bubble stands until the block's next start or its closing frame.
  - An old store keeps a start's text without knowing it, and serves it.
  - The row of a withheld block open across the upgrade is its last token estimate,
    which the old store kept as the row. It is an open block with no text: a watch of
    it is given no start, and the estimates after it.
  - A rollback finds rows that are starts, some with text, and nothing else new. A
    block that was open loses the text held in memory unless the stop was orderly,
    until its closing frame.
- **Only text and thinking.** A withheld thinking block sends a token estimate, which
  is delivered and not kept: the next one replaces it. A subagent's update carries
  running totals that a page opened later needs, so it is stored as today. So are
  the "still running" beats, 4% of the stream writes: the feed's tool rows read the
  last beat's time (`toolcall.go`, `sendmessage.go`).

### In the daemon

From `perf-webapp-feed`'s review. A block can now start more than once, and its start
can carry text:

- **A fragment is placed, not appended.** One that begins at the end of the text is
  added; one already covered is dropped. A fragment without a position, from an old
  shim, is appended as today.
- **A gap is a broken guarantee**: the store hands out a block's start before any
  fragment a reader could miss the text of. The bubble stands as it is until the
  block's next start or its closing frame.
  - It is one ERROR per block per gap, not one per fragment. A start that brings more
    text ends the gap.
  - The book is not opened again. A start with the whole text reaches every reader
    before any fragment it could miss, so a gap is a fault to be found and not one to
    be worked around, and the closing frame repairs the bubble.
  - A page's row that is a fragment with a position was written by an old store. No
    row holds the text before it, so it is recorded at INFO and draws nothing.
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
- **A standing API retry** is not answered by a start that carries text
  (`ladder.RetryAnswered`): the store says that one again, not the vendor.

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
  spends time decompressing. "Timed on pages of real shape" has the numbers, and why the
  threshold is 1 KB. If the median of `zettel_store_rpc_seconds` for the page calls
  rises once this is deployed, the threshold goes up.
- Nothing else that opens the database reads what a frame says: the debug skill's
  queries and the scripts read the other columns alone. The skill says how to tell the
  two forms apart, and that `length(frame)` is the size as stored.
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

### Timed on pages of real shape

Measured 2026-12-26 on an M4 Max at a load of 15 to 20, on 24,000 rows of 60
conversations written in turns, with the sizes of the first table above and the text of
this repository. One call opens the newest page, 50 lines. Medians of 300 calls, the
databases taken in turns. "Not in memory" drops the file from the system's cache before
each call.

| Compressed from | Frames | Page in memory | Page not in memory |
| --- | --- | --- | --- |
| Never | 100% | 0.20 ms | 8.4 ms |
| 4 KB | 62% | 0.29 ms | 7.5 ms |
| 2 KB | 53% | 0.33 ms | 6.9 ms |
| **1 KB** | 49% | 0.37 ms | 6.5 ms |
| 512 B | 45% | 0.43 ms | not taken |

- **A page in memory costs 0.17 ms more, and one read from the disk 1.9 ms less.** The
  live store's page calls are mostly the second kind: over two days `ReadHistoryPage`
  took 3.3 ms at the median, far more than any page in memory. A call gains as soon as
  one page in ten comes from the disk.
- **A page's lines are decoded four at a time**, which took the rise in memory from 0.24
  to 0.17 ms.
- 12,000 such rows took 39.5 MB plain and 22.2 MB compressed from 1 KB. The shares of
  frames above, and the row for 512 B, are of those rows too.

## Checked: which index pages a commit touches

Measured 2026-12-26 on 100,000 rows of 200 conversations, by reading the log of 3,180
commits of one row each: starts and results in turns, a third of the calls a shell run,
an eighth of the commits from the file plane with a cursor. The numbered batches and the
fragments that are no longer stored are both in. "Copied" counts the 16 KB groups that
one checkpoint of all of it writes.

| Tree | Pages logged per commit | Copied |
| --- | --- | --- |
| `entry` with its overflow pages | 1.8 | 298 |
| unique `write_id` | 1.65 | 1,144 |
| `entry_book_position` | 1.17 | 102 |
| `entry_book_write_seq` | 1.17 | 103 |
| `entry_run_position` | 1.14 | 14 |
| `entry_write_seq` | 1.06 | 11 |
| `entry_place` with its index | 1.54 | 124 |
| `sqlite_sequence` | 1.00 | 1 |
| `batch_writer` | 0.87 | 1 |
| unique `upsert_key` | 0.83 | 1,001 |
| the ledger with its indexes | 1.66 | 64 |
| Everything | 14.9 | 2,452 |

A commit wrote about 73 KB: 61 KB to the log and 12 KB copied.

- **`entry_run_position` paid.** It held every row, and only shell runs are looked up in
  it. Cut to those rows, a commit logs 0.7 pages less, about 3 KB. A new database has it
  so and an old one gets it from its next rewrite, because building it in place would
  read the whole table while a start waits.
- **The two unique indexes are nearly all of what is copied, and both stay.** Every write
  is checked against each: `upsert_key` finds the row it replaces, and `write_id` absorbs
  a write sent again.
- **`entry_write_seq` stays**: every batch and every opening asks it for the newest write.
- **`entry_book_position` and `entry_book_write_seq` stay**: a watch opened again reads by
  the first when it states a line and by the second when it states a write mark.
- Nothing is reordered: each of these is already led by the column its statements seek by.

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
- **A copy is judged by its size.** On the live store on 2026-12-26 the 73 growth
  copies between 06:00 and 13:12 took 306 ms at the median and 860 at the 90th
  percentile, and 47 passed the 250 ms every statement had. No write waits for them,
  and none held the writer. The budget is now 250 ms and 100 us a page, counting the
  pages earlier copies left unsynced: a short copy of 7 to 350 pages took 308 to
  1,389 ms where it synced the 16,000 before it. The copy at the bound is judged by
  how long it holds the writer, against 250 ms.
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
