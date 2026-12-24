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

| Suite | Tests | Stay | State |
| --- | --- | --- | --- |
| daemon/integration | 275 | 31 | Moved. |
| e2e steps | 59 | 6 | Moved. The kept steps are listed in `STAY.tsv`; its perf measurements, outside the gate, stay too. |
| store | 188 | 10 | Moved. |
| sidecar | 134 | 4 | Published. |
| learn | 3 | 1 | Moved. |

In a published suite, a test that is not in `STAY.tsv` is leaving: do not convert
it, share its setup or tune its waits.

## At work since 2026-12-24, without waiting for the queue

All of it is built on `deploy-tests-to-units`, which joins the first five groups,
and lands behind it.

| Work | Workspace |
| --- | --- |
| The sidecar's tests, from `audit-store-sidecar.tsv`, around the new loop of `sidecar-kernel-events` | `e2e-tests-to-units` |
| The two tests that wait for `internal/turnpath`; `TestAStandingFinishIsCarriedOutOnceItsChildFinishes`; the test-only variables nothing sets any more; the daemon's exit order as one declared list in `cmd/zettel`, with a test | `merge-tests-to-units` |
| The daemon's 41 in-process boot tests on in-memory state, from `audit-realtest-and-processes.tsv` | `merge-tests-to-units` |
| That audit's rows for `gitclient`, `zettel-wsm-probe` and the elisp driver's tests | `test-pruning` |
| The boundaries in `GAPS.md` | `test-tier-moves` |
| A deploy that never installs its own `lifecycle.yaml`, found by the audit of untested boundaries: the config moves into the daemon's binary, and the build's facts into one shared file | `deploy-config-in-binary` |
| A session's feed that stays silent, or waits 10 seconds, when the store cannot serve its watch, found the same way; and an update or a retirement written while no watch stood, which no re-open serves (a `store.v1` addition: a write-order mark) | `store-outage-feed-recovery` |
| What the second reading of `STAY.tsv` across suites found (2026-12-24): tests that assert less than their row says, tests that can share a boot, and boundaries no kept test crosses | `test-tier-moves` |

After the landings: the CPU of the tests that stay, measured in the gates, and
the scoreboard. Their mean before, over three days of merge gates, was about 36
CPU-seconds a gate for the daemon's.
