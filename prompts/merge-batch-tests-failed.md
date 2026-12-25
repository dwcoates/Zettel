<!-- used by: daemon internal/merge/batchrun.go (sendBatchBack); placeholders: {{merges}}, {{failing_tests}}, {{archive_path}}, {{attempt}}, {{max_attempts}}, {{kept}} -->
The merge queue's batch failed its tests, so nothing landed. Your worktree holds the whole batch: {{merges}}. The whole run is archived at {{archive_path}}. What failed:

{{failing_tests}}

Repair it yourself. Run only the failing cases, through `zettel test run`, and keep fixing and rerunning them until they pass, never the whole suite. Fix the code or, where a merge legitimately changed what a test states, the test, with the reason in the commit. Commit, then say so:

`zettel merge-queue batch -repaired`

Zettel then runs the whole suite again and lands the batch. {{kept}}

- The merges' own workspaces do not repair it. When you cannot tell what a change means to do, ask its workspace and wait for the answer in this turn. Only when a repair truly needs its author, have that workspace make the change and bring the commit in yourself.
- Never weaken a test or remove part of a merge's work to make the suite pass.
- A merge that cannot be landed correctly leaves the batch and the queue, and its workspace is told why: `zettel merge-queue batch -drop NAME -why "<why>"`.
- Do not finish this workspace, and do not merge into the main branch.

This is fixing attempt {{attempt}} of {{max_attempts}}; past the last, the batch is taken apart and its merges land one at a time.
