# The merge record

Where a merge stands is one record, and every surface draws that record. The
design is `docs/design/merge-bubble/README.md`.

## The parts

- `daemon/internal/mergerecord`: the history and its projection. It holds no
  clock and no storage.
  - `History` is a record's events in order: `Join`, `Mediate`, `Enter`,
    `Came` (how a step's run came out), `Hold`, `End`. Each answers the event
    to append, or false when it changes nothing.
  - `Project(id, history)` answers the `frontend.v1.MergeRecord`.
  - `WordOf`, `LabelOf`, `Progress`, `Repairing`, `CurrentStepStartedMS`.
  - Its step table is the only wording of a merge step.
- `daemon/internal/wsm/mergerecords.go`: the histories, one row per event
  (`merge_record_events`). A second writer of one number is refused.
- `daemon/internal/merge/record.go`: the one writer. It is called from the
  funnel every surface is told through (`surface`), so a step is recorded
  before the surfaces or the work see it, and it reconciles the live records at
  boot (`reconcileRecords`).
- `daemon/internal/merge/leadrecord.go`: the record of a merge queue lead's
  landing.
- `webapp/src/merge-record.ts`: what the page reads off a record, and the
  out-of-date mark.

## Ids

A record's id is its merge's ledger lease, `batch-<mediator>` for a batch,
`record-<workspace>-<ms>` for a merge with no lease, and
`landing-<workspace>-<ms>` for a lead's landing. A record that ended and whose
merge goes on continues as `<id>~2`.

## Adding a step

1. A `Step` and its row in `mergerecord`'s table (tab, subtab label, word,
   progress).
2. Its `MergeStep` arm in `proto/src/frontend/v1/merge_record.proto`.
3. The `mergefacts.MergeStep` that maps to it (`RecordStep`).
4. Its case in the generated-history tests.

No surface changes: each draws the record's word.
