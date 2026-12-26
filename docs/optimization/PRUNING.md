# Pruning: which Go tests go, and in what order

Area 2 of `PLAN.md`. The lead is workspace `test-pruning`. Its goals and results
are in `scoreboard/pruning.md`; whether the measure can be trusted is in
[2026-12-23-test-redundancy-verdicts.md](../investigations/2026-12-23-test-redundancy-verdicts.md).

## How a test goes

1. `zettel test redundancy go` measures its package and proposes a kept set that
   still catches every fault and reaches every line the whole set did, each
   caught fault shown a second time by one kept test alone, or by the kept tests
   together ([below](#what-only-several-tests-catch)).
2. An Opus 5.6 agent at high effort reads each proposed test and the tests that
   catch its faults instead, named in `digest.md`. It keeps a test that proves an ordering, a race, a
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
`deploy`, `sidebar` (pruned, see "Packages pruned") and `sessionwatcher`. The
order below them holds only until their numbers are in.

`wsm`'s tests of anything but the file share a schema built once. About 130 open a
new file and create its whole schema each time, which a copied file would save.
That fix does not wait for the measurement.

## Packages pruned

What the tool proposed is measured. What went is what a reader and a reviewer
left of it.

| Package | Measured | Before | Proposed | Gone |
| --- | --- | --- | --- | --- |
| `daemon/internal/resolve/sidebar` | 2026-12-24, 4h45m of CPU | 666 tests, 16,059 lines, 6.4 s | 251 tests, 4,894 lines, 1.5 s; and 119 rows, 312 lines | 128 tests, 2,270 lines, 0.7 s; and 52 rows, 130 lines; 2,622 lines with the helpers and comments only they had |

In `sidebar` 123 of the proposed tests and 67 of the rows stayed:

- Most of them alone state a rule. Their faults are caught by tests of something
  else, which fail only because the row or the push they read is wrong. The test
  a report names for a fault is often such a one.
- No fault changes the order of statements or of cases. So the numbers say
  nothing about which of two statuses wins when both stand, which list a workspace
  belongs in when two would take it, or that something does not happen.
- Twins are proposed together. When two tests check one rule, both can go by the
  numbers, because each fault is caught by accident elsewhere. The reader keeps
  one.
- Judged one by one, several tests can each name a stand-in and still lose a rule
  together. The reviewer put back 15 tests and 7 rows, most of them because their
  stand-ins leaned on each other or checked half of the rule. So check a finished
  list once more as a whole, by rule.
- Master changed parts of the package after the measurement. A test whose rule
  lives in a changed function stayed, unless a kept test plainly checks the rule.

## What the measure cannot do yet

### Which rows of a table are needed

The measure keeps or removes whole top-level tests. A quarter of the daemon's
tests, 40% of their lines, are tables. In `sidebar` it proposed 119 rows of 51
tables, 312 lines.

The step follows the proof (`testrun/internal/redundancy/measure/rows.go`), for
each kept test with more than one subtest:

1. Its faults are those the proof gave to it. Each fault has one prover, so
   what one table must catch never depends on another table's rows.
2. Each row runs alone in the trace, the others left out of the run. A row that
   does not pass without the others keeps the table whole.
3. The proving run already said which rows failed under each fault. A greedy
   cover picks the rows, by lines, so that each fault keeps one, and so does
   each line no other kept test reaches. This is only a guess: `go test` leaves
   a row's body out of a run, but the test still builds the row, and may go by
   how many it holds.
4. So the other rows are really deleted. `redundancy prune` takes the rows of
   every table out of a copy of the sources, with the locals, helpers and
   imports only they used, and one more binary is built from that. A table that
   does not compile so stays whole.
5. On that binary the table must pass, hold exactly the rows that were to stay,
   reach every line no other kept test does, and catch each of its faults
   alone. If not, it stays whole.
6. The report names the rows that may go. The reader judges them as they judge
   a test: a row stands for an input, and an input no fault models stays. Then
   the same command deletes them, so what is committed is what was measured.

A row is found by its name: one element of a list in the test's body, or one
call, that holds the name as a string. Two places of one name are not told
apart, and a name made on the way stands nowhere, so those rows always stay.
Rows that are not subtests keep their table whole. So does a fault that nobody
saw the table catch alone.

An earlier version read the source to show that a row left out of a run did
nothing. Its reviewer kept finding ways to fool it (a local only one row uses,
data that leaves the loop without a call), and each would have deleted a row
that was needed. A real deletion cannot be fooled that way: a wrong guess about
the source costs a saving, never coverage.

### What only several tests catch

Some faults fail no test alone. In `sidebar`, two put the page's clock at zero
(`page.go:493:80` and `page.go:495:25`, `value -> zero`), and a process of many tests
then ran into its timeout. The measure used to put back every test that had shared
such a process: 51 tests, 1,339 lines.

Now, once every fault one test catches has its proof, the kept tests whose run such
a fault changes run together in one process:

1. That process must fail or never end twice, never refused anything by the fence.
   The second time it has ten minutes, go test's own default timeout, and one that
   ends well in that time was only slow. THE TEN MINUTES ARE A CHOICE: the merge gate
   may end a package sooner, for example for over five times the CPU it always used. A
   fault that shows only so is not counted as caught, and is listed (point 6).
2. After each of the two, the same tests must pass together under a fault none of
   them reaches. Tests that fail beside each other whatever is broken would seem to
   catch every fault. Where every fault is reached there is no such run, and so no
   such proof. A group seen to fail so once proves nothing for any fault.
3. Tests that fail for no fault's sake do not count. One found later to be such
   voids the proof, which is then sought again without it. A test that does not
   always catch the fault alone does count, beside others. Where one of them is
   unsteady, they must catch the fault three times more.
4. Where the kept tests do not catch it, all the tests it changes run together,
   those that would go among them. If those catch it twice, up to four of the ones
   that would go come back, as few as make the kept tests catch it, and the proof is
   made with them. If four are not enough, every one stays. Catching it once and not
   again in four more runs is chance. A timeout at work in the first run, and an end
   in the second, is no catch (point 1), but a timeout that stood still is.
5. Where all of them pass, three times over with ten minutes each, the timeouts may
   have been its slowness. Then each group of tests that ran into one runs again with
   ten minutes. If all end well, no test stays for having shared such a process, but
   the one test a timeout found running stays. That holds only if no process of any tests
   under the fault alone ever failed, ended early, or stood still, and no test was
   left out by point 3. A process stood still if it used no more CPU than its tests
   cost with nothing broken, or no more than a quarter of the time it had.
6. Otherwise each group of tests that ever failed, ended early or stood still under
   the fault alone runs again, up to four times, and each that ran into a timeout at
   work runs once, with ten minutes: that all of them pass together says nothing of
   fewer. If a group does not end well, all its tests stay. That holds for a fault no
   test was blamed for too, where a process failed though its tests all passed.
   One test that caught the fault once stays as well, and each that shared a process
   some test failed when the fault was asked about again, but for one that failed only
   by point 4's chance. In both cases the fault is listed as never caught again,
   unless no test was blamed for it and no group fell again.

The archived journal says that `sidebar`'s two are of the fifth kind, or nearly: their
processes were ended at another test each time, never standing still. Only a
measurement can tell whether they end within ten minutes. If they do, the 51 tests
need not stay for them. If they do not, the kept tests or up to four more prove them,
or else every one stays.

The proof names each test it rests on. A kept test never goes afterwards, so tests
put back later take nothing from it. The tables among them are narrowed like any
other, and then all of them together must catch the fault again twice, in a binary
that holds exactly the rows that will stay. If they do not, each keeps every row. If
they then turn out to fail with nothing broken, the whole tests are asked again, and
where they prove nothing either, the proof is void. The fault is then listed as never
caught again, and the proof's tests stay whole, as does every test the fault changes
if all of them together still fail or never end, or were known to do so at times. If
they pass, point 6's groups run again.

A test that a fault never let run stays whatever the others catch together, because
nothing is known of it. A fault only several tests catch is still asked of the
packages that use this one.

Two things this proof does not say. The merge gate may split a slow package over
several processes, and the tests a fault needs may then be parted; the tests the old
rule kept had the same weakness. And a process is ended as failed once its heap holds
2 GiB, which the gate does not do.

An unfinished measurement's journal stays valid: it holds how processes ended, and
the new proof only asks for more of them. A finished one is read back as it is,
which is as sound but may keep more. To measure it again, remove its `matrix.json`.

### What a reader is given

`digest.md` stands in place of `removed.tsv`, which named every fault of every
proposed test: 611,000 lines, 100 MB, for `sidebar`. For each proposed test it shows
up to ten faults, those the fewest other proposed tests share. The faults whose
stand-in is in doubt it lists all, once, and each test names by number those that
concern it. Of the other faults it only gives the number. `report.md` orders its "Caught by" column the same way. Which test proves
each fault is in `matrix.json`, under `Proof`.

### A cheaper search

A fault first runs alone against its cheapest tests, 400ms of them and at least
one. What that does not catch runs against 2s more of its tests in groups of 8
faults, then against the rest in groups of 32. One clean run clears a whole
group. A group that fails is halved until the faults to blame stand alone.

These numbers were taken with the old search, which had a second lone run in
place of the groups of 8. On `sidebar` that run took 1h30m of the 3h07m of CPU
and caught 770 of 6,186 faults (12%), so most of it only showed that nothing
fails.

The new search should be about 1.5 times cheaper. That is an estimate from those
records, until a package is measured with the new search. It may find other
killers first and so propose another set, as sound as the old one: the proof
still runs every caught fault alone.

Two faults never share a group where one replaces text that holds the other,
since only the outer one would take effect. A Go fault says for that which bytes
it replaces.

## Costly unit tests found by the tier audit

`test-tier-moves` found four groups on 2026-12-24. The gates' tests used 62,086
CPU-seconds in the seven days before, and that is what each is judged against.

| Tests | Gate CPU a week | Verdict |
| --- | --- | --- |
| `daemon/internal/gitclient`: about 250 tests start `/bin/sh` and the test binary for every fake git call | 50 | Do it, once new workspaces may start. The gates save under 0.1%, but a fault measurement repeats each start thousands of times. The client gets a field that runs the child. The fixture table answers it in process. The tests in `run_test.go` and `fetchlock_test.go` about a real child (signals, cancellation, pid, held output, failed start, environment, directory) keep theirs. |
| `daemon/cmd/zettel-wsm-probe` `TestAHandoverBetweenTwoRunsOfOneBuild` | 68 for the package | Not worth a redesign: 0.1%, for seams in a program whose command line is a contract between builds. The measurement says whether it goes. |
| `testrun/internal/suites/ertdriver_test.go`: 17 starts of a batch Emacs | about 33 | Not worth doing: 0.05%, and the cases would share one Emacs. |
| `suites` and `gomeasure`: three tests that list whole modules | about 27 | Not worth doing: 0.04%. They are the tests that the real roster parses and plans. |
