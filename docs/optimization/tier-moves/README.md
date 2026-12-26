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

| Suite | Tests audited | Stay | Gained since, not audited | State on 2026-12-26 |
| --- | --- | --- | --- | --- |
| daemon/integration | 274 | 31 | 10 | Moved. |
| e2e steps | 59 | 6 | 0 | Moved. The kept steps are listed in `STAY.tsv`; its perf measurements, outside the gate, stay too. |
| store | 188 | 10 | 0 | Moved. |
| sidecar | 134 | 4 | 0 | Published. `e2e-tests-to-units` has it, and it is queued. |
| learn | 3 | 1 | 0 | Moved. |

In a published suite, a test that is not in `STAY.tsv` is leaving: do not convert
it, share its setup or tune its waits. A `not-audited` row there is a test master
gained after the audit of 2026-12-23: it stands, and nobody has judged yet
whether it needs a running program.

## What is not on master yet

| Work | Workspace | On 2026-12-26 |
| --- | --- | --- |
| The sidecar's tests, from `audit-store-sidecar.tsv`, around the loop `sidecar-kernel-events` landed | `e2e-tests-to-units` | Queued |
| The rows of `audit-realtest-and-processes.tsv` for `gitclient`, `zettel-wsm-probe` and the elisp driver's tests | `test-pruning` | Not in this branch |

After the landings: an audit of the `not-audited` rows, the CPU of the tests that
stay, measured in the gates, and the scoreboard. Their mean before, over three
days of merge gates, was about 36 CPU-seconds a gate for the daemon's.
