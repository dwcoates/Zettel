# Tier moves: where it stands

Which Go integration and e2e tests stay, and where the rest went. Led by
`test-tier-moves`. Every group is on master as of 2026-12-26.

- `STAY.tsv`: the tests that stay, with the component each proves.
- `audit-<group>.tsv`: every audited test, its verdict and why. A note may name a
  test of another group as it stood when the row was written; whether that test
  still stands is `STAY.tsv`'s to say.
- `audit-gained-tests.tsv` holds the tests master gained after the audit of
  2026-12-23, judged on 2026-12-26.
- `GAPS.md`: what no kept test crosses.
- `DESIGN-CAUSES.md`: the production code that forced tests to this tier, and who
  fixes it.
- `RULES.md`: how a test is judged. `MOVER-BRIEF.md`: how a group is moved.

## What stands

Counted from the tree on 2026-12-26. Every test counted has its row in
`STAY.tsv`, and every row its test.

| Suite | Tests on 2026-12-23 | On 2026-12-26 | What they are |
| --- | --- | --- | --- |
| daemon/integration | 274 | 33 | 30 of the 274, one that joins two of them (`TestATestsDaemonIsProfiledAndCountedUnderItsTest`), and two master gained since: the real Watcher's, written for `GAPS.md`, and a boot beside a living daemon. |
| e2e steps | 59 | 6 | The steps of four scenarios. |
| The page's half of the e2e steps | 18 | 3 | Run by the e2e deploy step. The files of the other 15 were deleted on 2026-12-26, as the owner approved. |
| e2e measurements | 10 | 10 | 6 Go tests and the page's 4, in the perf phase, outside the merge gate. |
| store | 188 | 10 | |
| sidecar | 138 | 21 | 4 run the sidecar. 17 are unit tests of its harness, beside the helpers they test. Four of the 138 came after 2026-12-23. |
| learn | 3 | 1 | |

A Go integration test or e2e step with no row in `STAY.tsv` is one nobody has
judged. Judge it by `RULES.md` before sharing its setup or tuning its waits.

What the moves saved is in `../scoreboard/tier-moves.md`.

## What is not this area's

The rows of `audit-realtest-and-processes.tsv` are not tests of this tier. The
unit tests there that start processes (`gitclient`, `zettel-wsm-probe`, the elisp
driver's and others) are left to `test-pruning`.

## The realtests are removed

The realtests drove the owner's real Emacs.app by hand. All of them were removed
on the user's ruling, 2026-12-26, with everything that existed only for them.
No test proves these since:

- real key delivery through macOS to the editor;
- that a cold launch takes no focus;
- real drawing in the app.
