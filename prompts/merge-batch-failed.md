<!-- used by: daemon internal/merge/batchrun.go (sendBatchBack); placeholders: {{merges}}, {{step}}, {{why}}, {{attempt}}, {{max_attempts}}, {{kept}} -->
The merge queue's batch ({{merges}}) could not go on at its {{step}} step, so nothing landed:

{{why}}

Put it right in your worktree, with everything committed, then say so:

`zettel merge-queue batch -repaired`

Zettel then runs the batch again from its tests. {{kept}}

- A merge that cannot be landed correctly leaves the batch and the queue, and its workspace is told why: `zettel merge-queue batch -drop NAME -why "<why>"`.
- Do not finish this workspace, and do not merge into the main branch.

This is attempt {{attempt}} of {{max_attempts}}; past the last, the batch is taken apart and its merges land one at a time.
