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
| daemon/integration | 275 | 32 | Moved: all five groups. Two more are in the tree and wait (item 2 below). |
| e2e steps | 59 | 6 | Moved. The kept steps are listed in `STAY.tsv`; its perf measurements, outside the gate, stay too. |
| store | 185 | 10 | Published. |
| sidecar | 134 | 4 | Published. |
| learn | 3 | 1 | Published. |

In a published suite, a test that is not in `STAY.tsv` is leaving: do not convert
it, share its setup or tune its waits.

## Once the first two joint landings are on master

1. The store and the sidecar movers, from `audit-store-sidecar.tsv`.
2. The tests that wait for `internal/turnpath`: the vendor block hold
   (`TestAPromptDuringAUsageLimit...`) and the roster's bring-up walk
   (`TestRosterBringUpWalkIsMonotoneFromAColdSubmit`).
3. The order of the daemon's shutdown as one list with a test, agreed with
   `daemon-decomposition`.
4. The three variables of `daemon/internal/cachelapse` that no harness sets any
   more, `ZETTEL_TEST_KEEPALIVE_INTERVAL`, `ZETTEL_TEST_KEEPALIVE_RUN_CAP` and
   `ZETTEL_TEST_SMALL_CONTEXT_TOKENS`,
   and `ZETTEL_HOLDOUT_WARN_EVERY` of `daemon/cmd/zettel/graph.go`, which no
   harness sets either. Removing one removes its refusal of a malformed value.
5. The CPU of the tests that stay, measured in the gates, and the scoreboard.
