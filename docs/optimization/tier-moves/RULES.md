# Tier moves: how a test is judged

Area 5 of the Zettel Optimization program, led by `test-tier-moves`. Auditors
judge by this file and implementers move tests by it. The tier rule itself is
`AGENTS.md`, "A test lives at the cheapest tier that can prove it". This file
applies it more strictly: the owner wants drastically fewer integration tests.

## The verdicts

- `STAY`: the test needs several real components together, and the row names
  what it proves that no unit test can. Only these are reasons:
  - `process`: a real process's start, signal, exit status, children or lock.
  - `successor`: what one daemon process leaves for the next one, where the
    subject is the handing over itself and not a database read.
  - `wire`: framing, ordering or concurrency on a real socket between two
    programs.
  - `kernel`: real file or kernel behavior the code relies on.
  - `wiring`: the ONE test of its family that proves the program connects the
    parts the unit tests cover. The row names the family.
- `FOLD`: it needs the tier, but another `STAY` test already pays for the same
  setup and act. The row names that test, which gains the assertion.
- `COVERED`: unit tests that stand today already fail on every fault this test
  would catch. The row names them. The integration test is then deleted.
- `WRITE`: a unit test can prove it but does not exist, or misses an assertion.
  The row says which package and what it must assert.
- `BLOCKED`: a unit test could prove it once production code changes. The row
  names the function or type in the way and the change that frees it.

## What a published list adds

`STAY.tsv` is the list the other areas work from: `file`, `test`, `component`,
`reason`, `proves`. A test not on it, in a group marked published, is leaving, so
nobody should convert it. The component is one of: `feed`, `footer-topbar`,
`sidebar`, `prompt-queue`, `sessions`, `merge-queue`, `deploy-handover`,
`notifications`, `server`, `boot`.

## How to judge

- Read the whole test and its helpers, then the production code it reaches. List
  every fault it would catch: each assertion, and each wait that would time out.
- `COVERED` needs the body of each named unit test read, not its name. If one
  assertion has no unit test, the verdict is `WRITE` for that assertion.
- "It goes through the real daemon" is not a reason. Say which connection is
  proven, and check that no other `STAY` test proves the same one.
- A log record, a refusal, a projected row, a database round trip and a decision
  are never reasons to stay.
- A test of the harness or a fake is a unit test of that harness.
- When unsure, say so in the note and choose the verdict you would defend. Do not
  default to `STAY`.

## The tables

One tab-separated file per group in this directory, one row per test function or
e2e step, with a header row:

    file  test  verdict  reason  proves  unit_tests  note

- `reason`: for `STAY`, one of the five words above; otherwise empty.
- `proves`: for `STAY`, what no unit test can prove, in one sentence. For the
  rest, the faults it catches, in short.
- `unit_tests`: for `COVERED`, each as `package.TestName`. For `WRITE`, the
  package where the test belongs and the assertion it needs. For `FOLD`, the test
  it folds into.
- `note`: for `BLOCKED`, the production symbol in the way and the change.
  Otherwise anything a mover must know, such as a document that names the test.

## Moving a test

- Before deleting, list the faults the integration test catches, and inject each
  into the production code in the worktree. The unit test must fail on each one.
  Undo every injected fault. The commit message names the faults.
- Put the unit test beside the code it proves. Drive that code directly, with
  fakes for its neighbors. Booting the whole daemon in the test process is not a
  unit test of anything but the boot.
- A fake of a neighbor that several packages need goes in a test package beside
  that neighbor, as `internal/sessionwatcher/watchtest` does. Prefer faking the
  small interface the package declares over importing the neighbor.
- Add no test import of `cmd/zettel`, `internal/server` or `internal/workspace`
  to a package without one. It would rerun on nearly every daemon commit.
- A test of the order between the prompt queue, the session watcher and the view
  resolvers goes in `internal/turnpath`, which composes the real ones, and only
  when it needs two or more of them.
- Names pinned by `e2e/SPEC.md`, `e2e/SCENARIO-MATRIX.md` or a scan are updated
  in the same change.
- A helper that no test uses any more goes with the tests.

A sidecar replacement drives a read directly (`pollOnce`, `pollAll`, or the tailer
and converter). It never starts `Run` and never depends on `PollInterval` or a
ticker, because `test-waits` is replacing the poll loop with file events.
- A test that needs time takes `clocktest.Fake` (`NewFake`, `NewElapsing`,
  `AwaitArmed`, `Advance`). `clocktest.Scripted` and `clocktest.Manual` are
  going, and a rule will refuse any clock written by hand, in tests too
  (`one-fake-clock`, 2026-12-24).
