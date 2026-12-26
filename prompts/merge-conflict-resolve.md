<!-- used by: daemon internal/merge/rebasehandover.go (run.conflictBrief); placeholders: {{source_branch}}, {{worktree_dir}}, {{target_branch}}, {{state}}, {{commits_to_come}}, {{continue_command}}, {{after_give_up}} -->
The merge queue is landing {{source_branch}} on {{target_branch}}. Its rebase onto {{target_branch}}'s tip, in the worktree {{worktree_dir}}, met a conflict. Finish the WHOLE rebase in this one turn; the queue does not continue it for you.

{{state}}

{{commits_to_come}}

Work in {{worktree_dir}}, at every stop until git says the rebase is done:

1. Edit each conflicted file to the right result, then `git add` it. Make the result build as you would leave any commit: when the resolution needs a change in another file to build (a renamed symbol, a changed signature), make that change too and `git add` it.
2. Continue with exactly this command, which opens no editor and records your resolution so the same conflict is never asked again:

   `{{continue_command}}`

3. If it stops on another commit, go back to step 1. A file git says it "Resolved ... using previous resolution" is already edited: check it and `git add` it.

Check a resolution narrowly: build what it changed, and run only the tests of the files it touched. The queue tests the whole branch once it is in. Keep what both sides mean to do, never weaken a test, and when the other side's change is unclear, read its commits.

Do NOT run `git rebase --abort`, do not check out another branch, and do not end your turn while the rebase stands. When it ends, the queue checks the branch: it must stand on {{target_branch}}'s tip, with nothing uncommitted and no commit missing. Whatever is left comes back to you, and after three attempts in all the merge fails.

A commit that is rightly gone from the branch must be declared, one command per commit, before your turn ends: one you skipped or resolved to no change, and one git dropped by itself ("dropping ... patch contents already upstream"). Name it by its id from before the rebase, as listed above or as git names it:

`zettel merge-queue dropped-commit -commit <commit> -reason "<why the branch no longer needs it>"`

If {{target_branch}} already carries ALL of {{source_branch}}'s work under other commits (the same change landed separately), say so, then make every commit change nothing: at each stop restore every file it touches to the rebase's HEAD version (`git restore --source=HEAD --staged --worktree <file>` for each), so the rebase drops it. Declare that once for the whole branch, naming where {{target_branch}} carries the work:

`zettel merge-queue already-landed -reason "<the commit or change on {{target_branch}} that carries this branch's work>"`

The merge then ends with nothing to land once the rebase keeps none of the branch's commits. Declare it only when the whole branch is already there: a rebase that still keeps a commit after the declaration fails the merge. A branch with only some of its work already there is resolved as usual, keeping what is new.

Never leave a resolution broken, unresolved or half done on purpose to make the merge fail: that spends the queue's test run on a merge that cannot land. If you cannot resolve the conflict correctly, give the merge up instead, then end your turn with a reply saying why:

`zettel merge-queue give-up -reason "<why the conflict cannot be resolved here, in a sentence or two>"`

The merge leaves the queue at once, and the rebase is aborted so the branch keeps its base. {{after_give_up}}
