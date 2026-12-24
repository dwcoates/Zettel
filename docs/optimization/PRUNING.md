# Pruning: which Go tests go, and in what order

Area 2 of `PLAN.md`. The lead is workspace `test-pruning`. Its goals and results
are in `SCOREBOARD.md`; whether the measure can be trusted is in
[2026-12-23-test-redundancy-verdicts.md](../investigations/2026-12-23-test-redundancy-verdicts.md).

## How a test goes

1. `zettel test redundancy go` measures its package and proposes a kept set that
   still catches every fault and reaches every line the whole set did, each
   caught fault shown a second time by one kept test alone.
2. An Opus 5.6 agent at high effort reads each proposed test and the tests that
   catch its faults instead, listed in `removed.tsv`. It keeps a test that proves an ordering, a race, a
   scenario of several steps, or an input no fault models.
3. The tests go with `testrun redundancy prune`, which takes the helpers only
   they used too. The kept tests must still pass. The proof of step 1 covers any
   part of its proposal, so a package is measured again only as a sample.
4. An agent that did not make the change reviews it.

The reader's brief is `PRUNER-BRIEF.md`.

Integration tests are traced, never removed here. What each reaches that no unit
test catches goes to `test-tier-moves`.

## Where the tests are

Counted on 2026-12-23, `_test.go` lines and top-level tests:

| Module | Lines | Tests | Packages |
| --- | --- | --- | --- |
| daemon | 652,875 | 21,321 | 263 |
| shim-sidecar | 50,484 | 1,492 | 15 |
| testrun | 42,750 | 1,430 | 44 |
| shim-store | 35,654 | 1,174 | 9 |
| daemon/reposcans | 19,270 | 541 | 5 |
| logging/go | 8,271 | 274 | 23 |
| learn | 1,627 | 48 | 5 |
| the other small modules | 7,113 | 238 | 13 |

`e2e` and `e2e/kit` belong to `test-tier-moves`. testrun's count leaves out the
redundancy tool's own tests.

## What removal saves

Daemon unit tests, integration and builds apart, are about a tenth of the main
gate's CPU. So removing unit tests saves mostly lines to maintain and link time,
and CPU in a few packages. CPU-seconds are the main gates' over two days and 20
merges, read from the metrics store on 2026-12-23.

| Rank | Package | Test lines | Gate CPU-s | Why here |
| --- | --- | --- | --- | --- |
| 1 | `daemon/internal/wsm` | 64,346 | 826 | The most CPU of any unit package, most of it in tests that migrate a file or create one |
| 2 | `daemon/internal/merge` | 60,901 | 258 | Second in CPU, third in lines |
| 3 | `daemon/internal/workspace` | 69,200 | 36 | The most lines |
| 4 | `daemon/internal/server` | 57,638 | 142 | Many tests repeat a rule its callee already tests |
| 5 | `daemon/cmd/zettel` | 24,527 | 156 | Third in CPU, for command-line parsing |
| 6 | `daemon/internal/resolve/feed` | 46,167 | under 30 | Large tables |
| 7 | `daemon/internal/rollout`, `deploy`, `boot` | 35,736 | 143 | One subject over three packages |
| 8 | `daemon/internal/resolve/sidebar`, `footer`, `topbar` | 45,006 | 30 for `sidebar` | Large tables |
| 9 | `daemon/internal/promptqueue` | 27,046 | under 30 | Lines |
| 10 | shim-store `internal/db`, `internal/server` | 23,179 | 46 for `db` | A fresh database per test |
| 11 | shim-sidecar, its root and `internal/convert` | 24,549 | under 30 | Large tables |
| 12 | testrun | 42,750 | 94 for `internal/suites` | Lines |
| 13 | Every other package, largest first | the rest | | |

The first to be measured are small ones that judge the measure itself:
`deploy`, `sidebar` and `sessionwatcher`. The order below them holds only until
their numbers are in.

`wsm`'s tests of anything but the file share a schema built once. About 130 open a
new file and create its whole schema each time, which a copied file would save.
That fix does not wait for the measurement.
