# Tier moves: the brief for whoever moves a group

You take one audited group (`audit-<group>.tsv`) and carry out its verdicts. Read
`../LEAD-BRIEF.md`, then `RULES.md` in full. Load `/zettel-tests` first.

1. **Check each verdict before acting on it.** The auditor read the code but ran
   nothing. Read the integration test and the bodies of the unit tests the row
   names. If you disagree, change the row and say why in its note.
2. **Write the missing unit tests** (`WRITE`), and give each `FOLD`ed assertion to
   the test it folds into.
3. **Prove the replacement.** For every test you delete, list the faults it
   catches, inject each one into the production code, one at a time, and see a
   named unit test fail. A fault no unit test catches needs an assertion first.
   Undo every injected fault, and check with `git diff` that none is left.
   - Run only the unit tests the fault should trip, through `zettel test run`.
   - Group faults that different tests catch into one run where you can.
   - If a fault can only be a missing connection in `cmd/zettel/graph.go`, make
     the constructor refuse the missing part by name and test that. If that is
     not possible, keep the test and say so in the row.
4. **Delete** the integration tests, the helpers, fixtures, daemon groups and
   test-only environment variables nothing uses any more, and update every
   document and scan that names them (`daemon/integration/SPEC.md`,
   `e2e/SPEC.md`, `e2e/SCENARIO-MATRIX.md`, code comments).
5. **Update the lists**: your rows in the audit table, and `STAY.tsv`.
6. **Review**: a subagent that wrote none of it (Opus, high effort) gets the diff
   and `RULES.md`, and looks for a lost assertion. Act on what it finds.
7. **Land** as one change. The commit message gives the tests removed, the tests
   added, and the faults injected with the test that caught each. Add your section to
   `../scoreboard/tier-moves.md`: tests before and after, and the CPU the removed tests cost
   in the gates (`zettel_test_cpu_seconds`, through `/zettel-metrics`).

Never weaken an assertion, raise a timeout or skip a test. A test you cannot
replace with proof stays.
