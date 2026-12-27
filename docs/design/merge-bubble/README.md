# One merge, one record, one bubble

The design the user approved from the interactive demo beside this file
(`demo.html`, 2026-12-26). Where the demo and this text differ, this text wins.

## Why

Four records said where a merge was (the queue's badge, the run's step, the
ledger's rounds, the bubble's tab spans), written at different places, so the
surfaces disagreed: "merging" beside "testing", two word tables, a tests tab
live while fixing was live, a live tab left of a finished one. A batch's
bubble was layered on a single merge's, and a merge queue lead's landing was a
third form.

## The record (piece 1, built)

- Each merge, or batch, has one durable append-only history of steps. A merge
  is in exactly one step at every instant: one write ends a step and begins
  the next, at one instant.
- Every status any surface draws is one projection of that history and the
  queue's hold.
- A step is recorded before its work starts, and the record is reconciled with
  what runs at boot, handover and recovery.
- Only the daemon that owns the merge serves its record; its revision carries
  over a handover.
- Each surface's own stream carries the record whole (`frontend.v1.MergeRecord`
  on `FooterStatus.merge`, `RosterRow.merge`, `FeedMergeHead.record`), named by
  `MergeRef`. No separate stream was needed: every surface already has one.
- Detail loads by step id, which is stable. No detail states a merge's status.

## Tabs and steps (model built in piece 1, drawn in piece 2, built)

Top tabs, strictly chronological: waiting, updating, testing, landing. The last
tab and its last step are current. A finished tab never starts again: going
back opens a new tab to the right, so no two adjacent tabs share a name. Tabs
carry no numbers. The subtab row shows only when a tab has more than one. A
tab's time is how long it ran; the head shows the total time in queue; tabs sum
to the total and subtabs to their tab. Held or paused time counts in the step it
held. A batch's clock starts when its earliest merge joined. The testing tab is
marked passed or failed by its last run.

Where each step sits:

| Tab | Steps |
| --- | --- |
| waiting | in line, waiting for the workspace to fall free, finish-stage hooks (finishing), GitHub's merge queue |
| updating | pre-deploy hooks, rebasing, resolving conflicts |
| testing | running, fixing (a remediation's test run included) |
| landing | committing, deploying (waiting behind earlier deploys and a remediation's redeploy included), post-deploy hooks |

## Status rules (piece 1, built)

- The word is the current step's, in its most specific form ("testing",
  "fixing tests", "resolving conflicts"), identical in the sidebar, footer and
  bubble head. The footer shows it while an agent turn runs too.
- A paused merge keeps its word, with a paused mark.
- All three say deploying until the deploy ends, then merged.
- In the sidebar only a batch's mediator shows merge status; its members keep
  their dot.
- A merge queue lead's landing has a record too.
- A disconnected page marks what it shows as out of date.
- "Evicted" stays the sidebar's word for an evicted member, and a waiting
  member's row shows its place alone. The queue space header's deploy words are
  the queue's, not a merge's.

## The bubble (piece 2, built)

- Every workspace of a batch, mediator included, shows the same bubble, whose
  head lists the batch's merges. While a merge's own workspace resolves its
  conflict, its bubble also shows its agent's work, and every bubble's subtab
  reads "resolving conflicts" with that workspace's name.
- Workspace names are canonical merge purple and open their workspace.
- The view follows the current step until the reader picks another; old tabs
  fold behind "+N earlier".
- Steps open to their detail, loaded by (merge, step): each suite's counts are
  computed from the tests its list shows, and every item has a stable id. A
  failed test shows its own failure, and its group's output, labeled as the
  group's, when it printed none.
- The bubble is always expanded and cannot be folded (`FeedMergeFold`,
  `mergefold.go` and its rpc go), and it sizes and scrolls as the demo does.
- `frontend.v1.FeedLanding` is retired for this bubble. A deploy that carries no
  landing of the lead's draws one too, of its one deploying step.

## Carrying over

- Merges queued at the deploy get a record at the first boot that sees them; a
  record that did not see its merge from the start says so
  (`MergeRecord.history_missing`) rather than inventing it.
- A handover's successor reads the same store, so the record and its revision
  carry over.
- A page on the old build is told to reload when it connects to a daemon
  serving another webapp build. Until it has, it may draw no status word, since
  the fields it read are gone.
- Bubbles already stored keep drawing: a stored head gains the record when its
  merge's record changes, and a bubble with none lists its rows and says so.
- A stored landing of the lead's reads as a merge bubble of the steps it stored.
  Its gates' output and its reload stay in the store and are not drawn.

## So it cannot drift

- Rule tests (`src/daemon/reposcans/daemonrules/internal_mergerecord_rules_test.go`,
  `src/webapp/rules/merge-step-words.rules.test.ts`) fail a step worded outside
  `internal/mergerecord` and a surface stating a merge's status outside the
  record.
- Property tests over generated histories, restarts included
  (`internal/mergerecord/project_test.go`).
- `src/daemon/integration/merge_record_test.go` drives a batch through a conflict
  and a failing test on the running daemon and compares all three surfaces at
  each step, and the bubble every merge of the batch opens, its current step's
  detail included. It sits in the daemon's
  integration tier, not `tests/e2e/`, because all three surfaces are one system's
  pushes (`tests/e2e/AGENTS.md`: what one system can prove goes to its tier).
