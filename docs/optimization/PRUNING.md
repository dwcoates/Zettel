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

## What the measure cannot do yet

`resolve/sidebar` is the first package measured. Its numbers are from the
journal of 2026-12-24, whose last stage had not ended: 666 tests, 15,846 lines
of them, 14,259 faults run, 5,642 of them caught.

### Which rows of a table are needed

The measure keeps or removes whole top-level tests. A quarter of the daemon's
tests, 40% of their lines, are tables. In `sidebar` a cover of the faults caught
so far keeps 129 tables with 593 rows, and 287 of those rows would catch every
fault their table stands for. Cutting the rest saves about 1,900 lines, 12% of
the package's tests, beyond the tests that go whole.

The step follows the proof (`testrun/internal/redundancy/measure/rows.go`), for
each kept test with more than one subtest:

1. Its faults are those the proof gave to it. Each fault has one prover, so
   what one table must catch never depends on another table's rows.
2. The source must show that a row left out of the run is as good as gone: the
   test still holds its data. So each row is an element of a table that only a
   loop of `t.Run` reads, or a `t.Run` of its own, and the loop runs nothing
   else. A row built by a call of the module's code always stays.
3. Each row runs alone in the trace. A row that does not pass without the
   others keeps the table whole.
4. The proving run already said which rows failed under each fault. A greedy
   cover picks the rows, by lines, so that each fault keeps one, and so does
   each line no other kept test reaches.
5. The table runs with only those rows, once in the trace and once under each
   of its faults, alone. If it does not do all the whole table did, it stays
   whole.
6. The report names the rows that may go. The reader judges them as they judge
   a test: a row stands for an input, and an input no fault models stays.

Rows that are not subtests cannot be told apart, so their table stays whole. So
does one whose rows share a name or have one made on the way, and one kept for a
fault that nobody saw it catch alone.

On 2026-12-24 the sources of 4,915 of the daemon's 5,250 unit tests with more
than one subtest passed step 2, with 19,804 rows. 3,526 of those rows stay
because a call builds them. The other rows take 39,000 lines.

### A cheaper search

The search for what catches a fault took most of `sidebar`'s 3h07m of CPU. A
fault first runs alone against its cheapest tests, 400ms of them, then alone
against 2s more, then in groups of 32. The second lone run took 1h30m and caught
770 of 6,186 faults (12%), so most of it only showed that nothing fails.
Groups of 8 in its place would make the search about 1.5 times cheaper. It may find
other killers first and so propose another set, as sound as this one: the proof
still runs every caught fault alone.

## Costly unit tests found by the tier audit

`test-tier-moves` found four groups on 2026-12-24. The gates' tests used 62,086
CPU-seconds in the seven days before, and that is what each is judged against.

| Tests | Gate CPU a week | Verdict |
| --- | --- | --- |
| `daemon/internal/gitclient`: about 250 tests start `/bin/sh` and the test binary for every fake git call | 50 | Do it, once new workspaces may start. The gates save under 0.1%, but a fault measurement repeats each start thousands of times. The client gets a field that runs the child. The fixture table answers it in process. The tests in `run_test.go` and `fetchlock_test.go` about a real child (signals, cancellation, pid, held output, failed start, environment, directory) keep theirs. |
| `daemon/cmd/zettel-wsm-probe` `TestAHandoverBetweenTwoRunsOfOneBuild` | 68 for the package | Not worth a redesign: 0.1%, for seams in a program whose command line is a contract between builds. The measurement says whether it goes. |
| `testrun/internal/suites/ertdriver_test.go`: 17 starts of a batch Emacs | about 33 | Not worth doing: 0.05%, and the cases would share one Emacs. |
| `suites` and `gomeasure`: three tests that list whole modules | about 27 | Not worth doing: 0.04%. They are the tests that the real roster parses and plans. |
