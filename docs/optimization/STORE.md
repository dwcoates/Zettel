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

## The list

1. **Stop the ledger's growth.** Record only what the entry row cannot answer, and
   keep a replaced progress write only as long as its producer can resend it.
2. **Shrink the file through the store's own code.** On a copy, removing the
   stream rows and rewriting the file left 1,566 MB. It took 23 s to copy the kept
   rows, 61 s to drop the table and 47 s to rewrite, so it cannot be one step at
   startup.
3. **Write less per commit.** Indexes and the ledger are most of a commit's pages.
   - The unique index on `entry.write_id` is 14% and the ledger 30%.
   - The two run indexes are 9%. Only shell-run rows need the first, and no
     statement uses `entry_run_write_seq`.
4. **Commit less often.** One row is rewritten up to hundreds of times while it
   streams, and each rewrite is a commit of its own.
5. **Checkpoint less.** A page rewritten many times is copied once per checkpoint.
   Judge the 1,000-page and 2-second triggers against what they copy.
6. **Bound the WAL under constant load**, so that the log restarts without waiting
   for a quiet moment.
7. **Measure the store itself**: requests and latency by method, queue wait,
   commits, pages written, checkpoints, ledger rows. This lands first or with
   item 1, so that every later claim is read from the metrics store.
8. **Opening a feed**: measure it once item 7 is in, then set its goal.

## Goals

| What | From | Goal |
| --- | --- | --- |
| Database | 3.6 GB | under 1.2 GB |
| Ledger | 7.6 million rows, 2.1 GB | under 100,000 rows, 20 MB |
| Written to disk | 10.5 GB a day | under 1 GB a day |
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
- **A numbered batch puts nothing in the ledger when a write lands.** The write goes
  in only when another write replaces it, in the replacing transaction.
- **A replaced progress write of a numbered batch goes in nowhere.** Progress is the
  `update` arm of a response, a thinking block or a subagent. Every one of those ids
  comes from the vendor message's own uuid, so no restarted shim mints it again.
- **Every other replaced stream write is kept**, because a restarted shim can mint
  its id again. These were about 0.1% of the newest 300,000 stream rows.
- **A batch without a number is recorded as today**, each write as it lands. That is
  every file-plane batch and every shim started before the change. A replaced write
  that is already in the ledger stays as it is.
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

Why numbers, and not "a later batch has landed": the shim's store client speaks
HTTP/1.1, so requests do not share one ordered connection. An attempt the shim
gave up on could still reach the store after its next batch. With numbers that
attempt is absorbed whatever the timing.

A batch refused as malformed is sent again one row at a time. The refused batch
committed nothing, and each single row takes a number of its own.

A handover between shims flushes first and is refused while the store lacks a row,
so the next shim can start a writer of its own at 1.

Moving the live database over is its own problem. On a copy, on a loaded machine,
dropping `write_ledger_upsert_key` alone held the writer for 56 s, so neither a
`DROP` nor a rewrite of the file can run in one step while the store serves.
Deleting in small batches took about 1 s each under the same load, for few rows.
Both need timing again on a quiet machine before one is chosen.
