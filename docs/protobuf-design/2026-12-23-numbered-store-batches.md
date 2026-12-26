# A batch names its writer and its number

The record store keeps one ledger row for every write it has ever applied from a live stream, because it cannot tell when a shim can no longer resend one. That is 7.2 million rows and most of the database. If a batch says which batch of which writer it is, the store can tell a resend from a new write without a row per write.

Designed autonomously (no co-design was asked for). The store's side of the design is `docs/optimization/STORE.md`, "Design: the ledger holds only what the entry row cannot answer".

## Assumptions

- Objective: a resent batch is recognized whole, whatever its rows hold and however late it arrives.
- Systems: the shim, which numbers its batches, and the store, which reads the number. The sidecar sends no number and is unchanged. The daemon and the webapp do not see `store.v1`.
- The change is additive: no field or arm is changed or removed. A shim that states no number and a store that does not know the field both go on working as they did.
- A shim sends one batch at a time and resends only the batch at the head of its queue (`agent-shim/claude/shim/src/store/writer.ts`), which is what makes a lower number always a finished batch.

## Iteration sequence

1. The batch's name: one message on the request, holding the writer and the number.

## Landed changes

### store.v1.WriteBatchRequest.writer_batch and store.v1.WriterBatch

- WHAT: an optional message naming the writer (a random id, one per producer process) and the batch's number (from 1, unchanged on a resend).
- WHY ONE MESSAGE: neither value means anything without the other, so an optional message makes "a number with no writer" impossible to send by leaving a field out. An empty value inside it is refused.
- WHY A RANDOM ID, NOT `producer`: a restarted shim for the same conversation has the same producer name and counts from 1 again, so a number under that name would call its new batches old.
- WHY A NUMBER, NOT "a later batch has landed": the shim speaks HTTP/1.1 to the store, so an attempt it gave up on can still arrive after its next batch.
- WHY IT IS REFUSED ON A BULK BATCH: a bulk batch commits in several transactions, so one number could not say which of them landed.
- WHY A GAP IS LEGAL: a batch the store refuses as malformed is never committed, so its number is never recorded, and its rows are sent again under numbers of their own.
- THE ANSWER IS THE ONE FIRST GIVEN: `store.v1.WriteBatchSuccess.skipped` and `unplaced` say what was not stored, so a resend answered with an empty success would hide a lost row from the producer.

## Vetting

Nothing rests on an unverified assumption about an outside system, so there is no vetting register.
