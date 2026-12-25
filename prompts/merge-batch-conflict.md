<!-- used by: daemon internal/merge/batchrun.go (sendBatchBack); placeholders: {{with}}, {{files}}, {{held}}, {{attempt}}, {{max_attempts}}, {{kept}} -->
Bringing the merge queue's batch together, `{{with}}` conflicted. The unfinished merge stands in your worktree, which already holds: {{held}}.

Conflicted files:

{{files}}

Resolve them yourself, keeping what both sides do, so the result builds. Then `git add` the files and commit the merge, and say so:

`zettel merge-queue batch -repaired`

Zettel then goes on with the rest of the batch and tests it. {{kept}}

- The merges' own workspaces do not repair it. When you cannot tell what a change means to do, ask its workspace and wait for the answer in this turn. Only when a repair truly needs its author, have that workspace make the change and bring the commit in yourself.
- Never drop part of a merge's work to make the conflict go away.
- A merge that cannot be landed correctly leaves the batch and the queue, and its workspace is told why: `zettel merge-queue batch -drop NAME -why "<why>"`.
- Do not finish this workspace, and do not merge into the main branch.

This is conflict {{attempt}} of at most {{max_attempts}} in this batch; past the last, the batch is taken apart and its merges land one at a time.
