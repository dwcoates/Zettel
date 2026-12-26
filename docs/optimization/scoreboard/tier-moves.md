# 5. Tier moves: results

## All groups together

Workspace `test-tier-moves`.

**Goals.** Daemon integration tests: from 274 to 31, each naming what only it proves
(`tier-moves/STAY.tsv`). Their CPU per gate: from about 400 CPU-s to under 100. The e2e
steps from 59 to 6, the store from 188 to 10, the sidecar from 138 to 4. No test goes
before a fault injected in the code it guards fails a named unit test.

**Landed.** Every group, by 2026-12-26: the sections below. Each count reached its goal;
the daemon's stands at 33 with two tests master gained since (`tier-moves/README.md`).

**Measured.** CPU-seconds of a gate that runs every test: the sum of each top-level
test's mean over the passing merge gates (`zettel_test_cpu_seconds`). Before is the two
days to 2026-12-24 00:00, after seven hours on the morning of 2026-12-26.
`daemon/integration`: 386 to 45 (405 on 2026-12-23, 50 of them in the tests that stay).
The after figure still counts 12 tests that left during those hours; the 33 that stand
took 29 of it, read once more at 08:16, and the 30 of them that stood before took 38
then. e2e without its perf phase: 68 to 8. The daemon's unit tests: 146 to 117, so they
did not get dearer as tests moved into them. `cheap-test-harness` (area 3) landed on
2026-12-26 too and lowers the after figures, so its savings and these must not be added.
Read again over the hour to 09:05 the same morning, with few runs a test:
`daemon/integration` 35, e2e 6, the daemon's unit tests 114. The sidecar's integration
tests 6.6 to 0.3, the store's 7.0 to 0.5, learn's 0.14 to 0.06. Unit tests that took
cases in: the sidecar's 1.6 to 5.3, the store's 7.8 to 18.3, most of it new tests of the
database rewrite. One of them, `internal/db.TestWritesAndReadsGoOnThroughARewrite`,
costs 4.4 a run by itself, and is for the store's team to look at.

## Feed and streams

Workspace `feed-tests-to-units`.

**Goals.** Its 60 daemon integration tests: from 60 to 12, three of the 12 left with
later changes.

**Landed.** 48 integration tests removed; 11 unit tests added and 6 turned into tables
over what they proved.

**Measured.** Before, 2026-12-23, mean over the gates of 3 days
(`zettel_test_cpu_seconds`, passing merge gates): 38.5 CPU-s a gate in the 47 removed
tests macOS runs. After: "All groups together".

## Daemon merge and workspace group

**Goals.** Move every test of the group that needs no running daemon down to unit tests,
each replacement proven by injected faults.

**Landed.** 34 of the group's 40 integration tests removed, from 2026-12-23 on.

**Measured.** Integration tests in the group: 40 before, 6 after. The 34 removed cost
59.5 CPU-seconds per merge gate that ran them (each test's median passing
`zettel_test_cpu_seconds` over the 7 days to 2026-12-23, summed).

## The daemon's last two

Workspace `merge-tests-to-units`.

**Goals.** What was left of the daemon's integration tier: the vendor block hold and the
row's bring-up walk, proven on the turn path (`internal/turnpath`). The exit's order as
one declared list. The test-only variables nothing sets, gone from production.

**Landed.** Audited integration tests: 34 before, 32 after, and 31 once the held-prompt
ingress's case joined the handover test, each in `tier-moves/STAY.tsv`.

**Measured.** The 2 removed cost 1.39 CPU-seconds per merge gate that ran them (each
test's median passing `zettel_test_cpu_seconds` over the 7 days to 2026-12-24, summed).

## Daemon deploy, handover and session group

Workspace `deploy-tests-to-units`.

**Goals.** Move every test of the group that needs no running daemon down to unit tests,
each replacement proven by injected faults.

**Landed.** 53 of 62 integration tests and one e2e step removed; 9 stay.

**Measured.** Before, 2026-12-23, mean over two days of gates
(`zettel_test_cpu_seconds`): 92.7 CPU-s per gate in the 53 removed, 12.9 in the 9 that
stay. After: "All groups together"; the 9 now carry the folded cases.

## Boot and lifecycle

Workspace `boot-tests-to-units`.

**Goals.** Its 55 daemon integration tests: from 55 to 9, three of the 9 left with other
movers' changes.

**Landed.** 48 integration tests removed, one of them the feed group's, and one added
that joins two of the 48; 16 unit tests added, 12 given more to assert, and 6 harness
self-tests moved or rewritten into the harness package. 107 injected faults, each caught
by a named test.

**Measured.** Before, 2026-12-23, mean over the merge gates of 3 days
(`zettel_test_cpu_seconds`, passing): 57.3 CPU-s a gate in the 48 removed tests. After:
"All groups together".

## Prompt, footer, restore and concurrency

Workspace `prompt-tests-to-units`.

**Goals.** The prompt, footer, restore and concurrency tests of `daemon/integration`
proven by unit tests (`tier-moves/audit-prompt-footer.tsv`, 59 tests)

**Landed.** 56 tests replaced; of the 3 that stayed then, 1 still does.

**Measured.** Top-level tests in `daemon/integration`: 275 to 219. The 56 cost 62 CPU-s
in a gate that runs them all (the sum of each test's mean `zettel_test_cpu_seconds` over
the 7 days to 2026-12-23), and 1,389 CPU-s over that week's gates, 17% of the 8,236 the
package's tests cost.

## e2e

Workspace `e2e-tests-to-units`.

**Goals.** From 59 e2e steps to 6, each naming the crossing only it proves
(`tier-moves/STAY.tsv`). No step goes before a fault injected in the code it guards
fails a named unit test.

**Landed.** 53 steps deleted or folded, seven new vendor goldens that all three systems'
unit tests read, and the harness's own tests moved beside the helpers they test.

**Measured.** Before, 2026-12-23, mean of 24 samples over two days of gates
(`zettel_test_cpu_seconds`): 65 CPU-s in the suite's tests, 10 of them in the 6 steps
that stay. The kept landing step now also drives the page, which cost 4 to 5 in a world
of its own. After: "All groups together".

## Sidecar

Workspace `e2e-tests-to-units`.

**Goals.** From 138 integration tests to the 4 that need a real process or socket
(`tier-moves/STAY.tsv`), and the harness's own unit tests. No test goes before a fault
injected in the code it guards fails a named unit test.

**Landed.** 117 tests replaced, folded or gone with a helper nobody used; 17 harness
self-tests stay beside their helpers. The program's flags are parsed by `parseOptions`,
which a test can call.

**Measured.** Before, 2026-12-24, mean over the passing merge gates of 7 days
(`zettel_test_cpu_seconds`): 6.7 CPU-s a gate in the package's tests, 0.2 of them in the
19 that stay. After: "All groups together". The first run of every test this changed,
2026-12-26: 1.1 s in the five units of unit tests and 0.6 s in the package that stays,
wall.

## Store and learn

Workspace `prompt-tests-to-units`.

**Goals.** The store's 188 integration tests and the learn service's 3 proven by unit
tests (`tier-moves/audit-store-sidecar.tsv`): 10 and 1 stay.

**Landed.** 178 and 2 integration tests removed; the staying store tests share one store
process wherever their subject allows. The store's unit tests now fail on any error
record they did not expect.

**Measured.** Before, 2026-12-24, mean over the 11 passing merge gates of 7 days
(`zettel_test_cpu_seconds`): 8.3 CPU-s a gate in the store's integration tests, 7.7 of
them in the removed ones; 7.9 in `internal/db`'s unit tests, 0.2 in `internal/server`'s,
0.1 in learn's integration tests. After: "All groups together".
