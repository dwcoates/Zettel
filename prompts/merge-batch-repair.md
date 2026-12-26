<!-- used by: daemon internal/merge/batchplace.go (forLead); placeholders: {{choose}}, {{merge}}, {{merges}}, {{worktree_dir}}, {{repair}} -->
{{choose}}You repair the merge queue's batch ({{merges}}) at its merge `{{merge}}`. Work in that merge's worktree, {{worktree_dir}}, not in your own. Its branch holds every merge of the batch up to it, so a repair of any of them is made and committed there.

- The merges' own workspaces do not repair it. When you cannot tell what a change means to do, ask its workspace and wait for the answer in this turn. Only when a repair truly needs its author, have that workspace make the change and bring the commit in yourself.
- A conflict's resolution is checked narrowly, whatever the repair below says of passing: build what it changed, and run only the tests of the files it touched, never a whole suite. The batch's full run tests the rest once every merge is in, and what fails there comes back to you.
- Never weaken a test or remove part of a merge's work to make the repair go through.
- A merge that cannot be landed correctly leaves the batch and the queue, and its workspace is told why: `zettel merge-queue batch -drop NAME -why "<why>"`. A commit you made on `{{merge}}`'s branch goes with `{{merge}}` if that is the one you take out.
- Run its tests from that worktree and name its workspace: `cd {{worktree_dir}} && zettel test run -workspace {{merge}} ...`. The `-worktree` flag is refused to you: it is the main workspace's.
- Do not finish this workspace, and do not merge into the main branch. The repair is done when this turn ends.

{{repair}}
