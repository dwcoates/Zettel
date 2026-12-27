# The merge record

Where a merge stands is one record, and every surface draws that record. The
design is `docs/design/merge-bubble/README.md`.

## The parts

- `src/daemon/internal/mergerecord`: the history and its projection. It holds no
  clock and no storage.
  - `History` is a record's events in order: `Join`, `Mediate`, `Enter`,
    `Came` (how a step's run came out), `Hold`, `End`. Each answers the event
    to append, or false when it changes nothing.
  - `Project(id, history)` answers the `frontend.v1.MergeRecord`.
  - `WordOf`, `LabelOf`, `Progress`, `Repairing`, `CurrentStepStartedMS`.
  - Its step table is the only wording of a merge step.
- `src/daemon/internal/wsm/mergerecords.go`: the histories, one row per event
  (`merge_record_events`). A second writer of one number is refused.
- `src/daemon/internal/merge/record.go`: the one writer. It is called from the
  funnel every surface is told through (`surface`), so a step is recorded
  before the surfaces or the work see it, and it reconciles the live records at
  boot (`reconcileRecords`).
- `src/daemon/internal/merge/leadrecord.go`: the record of a merge queue lead's
  landing. Its finish's facts never move that record.
- `src/daemon/internal/merge/leadbubble.go`: the bubble of a lead's landing and of a
  deploy, and the hot reload under every deploying step.
- `src/daemon/internal/merge/stepstamp.go`: which step each detail row is under.
- `src/webapp/src/feed/merge/record-tabs.ts` and `merge-body.ts`: the bubble's tabs,
  read off the record, over the shown step's detail rows.
- `src/webapp/src/merge-record.ts`: what the page reads off a record, and the
  out-of-date mark.

## Ids

A record's id is its merge's ledger lease, `batch-<mediator>` for a batch,
`record-<workspace>-<ms>` for a merge with no lease, and
`landing-<workspace>-<ms>` for a lead's landing. A record that ended and whose
merge goes on continues as `<id>~2`.

A landing's bubble is keyed by its record's id, and a deploy that carries no
landing by `deploy-<lead>-<ms>`, whose record is read off its hot reload and
never stored.

## Detail

A detail row (`FeedMergeTab`) names its step and states nothing of the merge.

| Step | Detail | Opens to |
| --- | --- | --- |
| waiting | the queue's line, dragged to reorder | |
| rebasing | its progress and its commits | a commit's narration and files (`ReadMergeCommitFiles`) |
| resolving conflicts | the files and the agent's work | |
| running tests | suites, the log | a suite's tests, a test's failure (`ReadMergeTestsRunTests`) |
| fixing tests | the failures given, the agent's work, the commits made | a commit's files |
| deploying | the deploy's services, the deploy hook's log | a service's steps and copies |

What opens replaces its list under one path (`src/webapp/src/feed/merge/drill-path.ts`),
and the page remembers what was open.

## Adding a step

1. A `Step` and its row in `mergerecord`'s table (tab, subtab label, word,
   progress).
2. Its `MergeStep` arm in `src/proto/src/frontend/v1/merge_record.proto`.
3. The `mergefacts.MergeStep` that maps to it (`RecordStep`).
4. Its case in the generated-history tests.
5. The rows it is detailed by, in `tabCanBeOf` (`merge/stepstamp.go`).

No surface changes: each draws the record's word.
