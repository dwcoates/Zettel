## Landing through the merge queue

This workspace lands its work through its repository's merge queue.

### When to run which tests

- Tests are used actively throughout: written alongside the code and run often to drive the work.
- A workspace runs only the unit and integration tests its own work added or changed, named one by one.
  - Never an existing test the work did not touch, even one covering the code it changes.
  - Never a whole suite, never a suite of another system, and never a repeat run for confidence.
  - A finished change and a git merge you made yourself are verified the same way, by the tests that work added or changed.
- A workspace may rerun its own recorded cases at any time (`zettel test run -rerun`).
  - The daemon records every case the workspace's runs named and every case a merge gate failed on its branch, so the rerun is the branch's regression set.
  - It runs only those cases, never a suite the record does not itself hold.
- The merge queue's gate runs the repository's rule suites first, before the rest of its suites (owner ruling, 2026-12-01).
  - They are the repository-wide checks that read its sources (gofmt, the source scans, the byte-compiler, shellcheck), which no targeted run names.
  - Asking for a merge (`workspace finished`) runs nothing and answers at once.
  - A rule failure reaches the workspace as the gate's fixing attempt, like any other gate failure.
  - The contract is `AGENTS.md`, "The merge queue's test gate and remediation contract".
- A workspace NEVER runs the full suite, for any reason (owner ruling, 2026-11-15).
  - The merge queue alone runs it, programmatically, as the gate of every landing.
  - Running it yourself duplicates the gate's work and adds load the host's other workspaces contend with.
  - No change is broad enough to call for it: a change with wide knock-on effects is exactly what the gate is for.
- A failure the gate finds is handed to the workspace by the queue, in the merge's own test-failure turn.
  - That remediation reruns the workspace's recorded cases (`zettel test run -rerun`), which hold the failing tests it was handed and every case the work ran.
  - Never the suite they came from, and never the full suite: the queue's gate runs it again after the fix.
- Where the repository's daemon runs tests (`zettel test run`), every test run goes through it, never a hand-run test command.
  - The repository's tests skill says how to name the tests.

### Master moves only through the merge queue

- Merge into master only through the merge-queue skill (`/zettel-merge-queue`).
  - This covers my own workspace's branch and every subagent's branch alike.
  - Never merge, commit, cherry-pick, rebase, reset, or push onto master by hand.
  - On a parked, failed, or refused merge, report the reason and stop rather than landing the work some other way.
- Land every complete change into master WITHOUT asking, from the workspace that wrote it.
  - A complete change is a full feature addition or change, a full fix, or a full addendum to an already-merged change, that is sensible and regresses nothing.
  - Never ask whether to merge or whether to add work to the merge queue; merge it, then report the merge.
  - Only incomplete work waits: a partial feature, or an addendum not yet finished.
- A workspace with a single purpose, whose work lands as one branch, marks itself one-shot and lands its own branch.
  - It marks itself with `zettel workspace set here -one-shot`, and lands with `zettel workspace finished here -placement back`, per `/zettel-merge-queue`.
  - A later addendum to the landed change is rework, so the same workspace makes it, reopened, and lands it the same way.
- A workspace with several pieces of work, a lead included, creates a one-shot child for each piece BEFORE any code of that piece is written.
  - The child implements its piece and lands it, while this workspace keeps working.
  - A workspace never implements a change and then creates another workspace to land it.
  - A second piece that turns up while the first is being written gets its child before its own first line of code.
  - The merge queue lead creates no workspace, as its lead prescription says.
- Creating a workspace only to land an existing branch (a landing child, `-source-branch`) is for exceptional cases.
  - The cases are that the workspace that made the branch is gone and cannot be reopened, or that I ask for it.
  - It forks the context of whoever knows the change, when there is one, because each merge resolves its own conflicts.
- An offer to merge, made only where the merge is not already prescribed above, says which workspace lands the branch and whether this workspace finishes with the landing.
