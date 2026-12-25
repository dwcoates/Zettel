# A waiting merge says it waits for a workspace another daemon serves

While two daemons run side by side in a deploy, a merge whose own workspace, or
a workspace its landing closes, is still served by the other daemon is passed
over until this daemon serves that workspace. The merges behind it run first.
The `merge-queue status` answer said only "waiting", so a reader could not tell
such a merge from one whose turn had not come. This change says which workspace
it waits for and which daemon serves it.

Design mode: autonomous.

## Assumptions

- ASSUMPTION: one waited-for workspace is enough. A merge touches its own
  workspace and at most one it closes, and the daemon names the first that is
  served elsewhere; the next is named once that one has arrived. Evidence tier:
  observed (`wsm.MergeQueueEntry.Touches`).
- ASSUMPTION: the daemon can name the serving daemon only in words. It knows an
  instance id, or an address, or neither. Evidence tier: observed
  (`rollout.Controller.WhoServes`).
- Involved systems: the daemon (merge, server, queuesummary) and the `zettel`
  command line, which prints the answer as it is. No frontend component: the
  queue tab is a different message and stays as it is.
- Non-additive changes: none.

## Iteration sequence

One increment: the reason on the waiting stage, with its cause.

## Landed changes

### `passed_over` on MergeQueueStatusEntryStageWaiting (tag 1)

- WHAT: `optional MergeQueueStatusEntryStageWaitingPassedOver passed_over = 1`,
  whose `cause` oneof has one arm, `served_elsewhere`, carrying the workspace,
  its name and the serving daemon in words.
- WHY on the waiting stage: only a merge that has not started waits this way,
  so no other stage can carry it.
- WHY a oneof of one arm: a merge is also passed over at its cold gate and while
  it is held behind another. Those are said elsewhere today; a later change can
  add an arm for one without a second field that could be set beside this one.
- WHY NOT a new stage arm: the merge is still waiting. A reader that switches on
  the stage and knows no reason stays right.
- WHY the daemon as prose (`daemon_description`): it is for an agent to report,
  never to call, and what is known of it differs from case to case.
- WHY the name beside the reference: the answer is read by people and agents who
  know a workspace by its name, and no entry of the queue need carry it.
- Consequences:
  - Only the status read fills it. A queue subscription tells the queue's
    changes, and a workspace moving between daemons is not one.
  - The plain-text summary says the same in one mark on the merge's line.
