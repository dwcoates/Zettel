# A write answers the page opened after it

Request of the Zettel Optimization program, 2026-12-24: the shim takes a turn
sooner. A turn's start writes the prompt's row, waits for it to be durable, then
reads the page the daemon asked for. The two are separate calls to the store.

## Evidence

- Measured 2026-12-24 on a private store, 100 rounds, load average about 150:
  the write took 23 ms at the median, the read 11 ms, and the pair 49 ms at the
  median and 247 ms at p90. The read serves one row, so most of its cost is the
  round trip.
- The daemon draws the page (`sessionwatcher` `OnTurnOpened`), so it cannot be
  dropped.
- A page opened with `tail_only` is always the empty page at the floor, so the
  shim answers that one itself and asks nothing. The change below is for the
  others.

## Assumptions

- The page must hold the prompt's row, so the read stays after the commit.
- Either program may be the older one for a while during a deploy.

## Landed changes

### `store.v1.WriteBatchRequest.then_open`, `store.v1.WriteBatchSuccess.opened`

- WHAT: `optional store.v1.OpenAgentSessionRequest then_open = 6` and
  `optional store.v1.OpenAgentSessionResponse opened = 3`. Additive.
- WHY THE WHOLE REQUEST AND THE WHOLE RESPONSE: the act is that verb, so its
  own messages say it. A narrower copy would restate the openings and the
  refusals, and every later change to them would have to be made twice.
- The open never decides the write. Its refusal arrives inside the success of a
  durable batch, so no caller can mistake a refused page for a lost row.
- No rule limits which batches may state it: the open is defined after the
  write is durable, whatever class wrote it.
- `opened` unset although asked for is a store older than the field. The shim
  then reads the page with its own call, as it did before.
- Tag 5 of the request is left for `writer_batch`, which the unlanded branch
  `store-ledger-numbers` adds.
- A resend of a batch that already landed performs its open all the same: the
  first answer, page included, was never seen.

## Measured after

2026-12-24, the branch's own store and shim, 200 rounds of each taken in turn.

| Load average | Write then read, p50 and p90 | The one call, p50 and p90 |
| --- | --- | --- |
| about 120 | 15.9 ms, 98.7 ms | 6.0 ms, 28.4 ms |
| about 126 | 42.2 ms, 173.2 ms | 17.3 ms, 102.4 ms |

## Considered and refused

- Reading the page at the same time as the write: the page could then miss the
  prompt's row, by timing alone.
- Reading it after the prompt is submitted: the page could then hold rows of
  the answer, by timing alone. The opening page holds the prompt's row and
  nothing the turn did (R15).
