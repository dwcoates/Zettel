# Tier moves: where it stands

Which Go integration and e2e tests stay, and where the rest go. Led by
`test-tier-moves`.

- `STAY.tsv`: the tests that stay, with the component each proves. Work on these.
- `audit-<group>.tsv`: every audited test, its verdict and why. A note may name a
  test of another group as it stood when the row was written; whether that test
  still stands is `STAY.tsv`'s to say.
- `DESIGN-CAUSES.md`: the production code that forced tests to this tier, and who
  fixes it.
- `RULES.md`: how a test is judged. `MOVER-BRIEF.md`: how a group is moved.

| Suite | Tests audited | Stay | Gained since, not audited | State on 2026-12-25 |
| --- | --- | --- | --- | --- |
| daemon/integration | 274 | 31 | 7 | Moved. The feed and boot groups are on master. The merge, prompt and deploy groups are in `deploy-tests-to-units`, queued at the front; what was left is in `merge-tests-to-units`, which lands behind it. |
| e2e steps | 59 | 6 | 0 | Moved, in `deploy-tests-to-units`. The kept steps are listed in `STAY.tsv`; its perf measurements, outside the gate, stay too. |
| store | 188 | 10 | 0 | Moved. |
| sidecar | 134 | 4 | 0 | Published. `e2e-tests-to-units` has it, and it waits for `sidecar-kernel-events`, which is queued. |
| learn | 3 | 1 | 0 | Moved. |

In a published suite, a test that is not in `STAY.tsv` is leaving: do not convert
it, share its setup or tune its waits. A `not-audited` row there is a test master
gained after the audit of 2026-12-23: it stands, and nobody has judged yet
whether it needs a running program.

## What is not on master yet

| Work | Workspace | On 2026-12-25 |
| --- | --- | --- |
| The merge, prompt and deploy groups of the daemon's tests, and the e2e steps | `deploy-tests-to-units` | Queued, at the front |
| The two tests that waited for `internal/turnpath`; `TestAStandingFinishIsCarriedOutOnceItsChildFinishes`; the test-only variables nothing sets any more; the daemon's exit order as one declared list in `cmd/zettel`, with a test; the daemon's in-process boot tests on in-memory state, from `audit-realtest-and-processes.tsv` | `merge-tests-to-units` | Built; lands behind `deploy-tests-to-units` |
| What the second reading of `STAY.tsv` across suites found (2026-12-24): tests that asserted less than their row says, tests that can share a boot, and the first of the boundaries in `GAPS.md` | `merge-tests-to-units`, which carries `test-tier-moves`' commits | Built, in the same landing |
| The sidecar's tests, from `audit-store-sidecar.tsv`, around the new loop of `sidecar-kernel-events` | `e2e-tests-to-units` | Waits for that loop, which is queued |
| The rows of `audit-realtest-and-processes.tsv` for `gitclient`, `zettel-wsm-probe` and the elisp driver's tests | `test-pruning` | Not in this branch |
| A deploy that never installs its own `lifecycle.yaml`, found by the audit of untested boundaries: the config moves into the daemon's binary, and the build's facts into one shared file | `deploy-config-in-binary` | Queued |
| A session's feed that stays silent, or waits 10 seconds, when the store cannot serve its watch, found the same way; and an update or a retirement written while no watch stood, which no re-open serves (a `store.v1` addition: a write-order mark) | `store-outage-feed-recovery` | Queued, behind `store-outage-first-piece` |

After the landings: an audit of the `not-audited` rows, the CPU of the tests that
stay, measured in the gates, and the scoreboard. Their mean before, over three
days of merge gates, was about 36 CPU-seconds a gate for the daemon's.
