# Brief: read one package's proposals and prune it

You decide which of a Go package's proposed tests go. The measurement is done;
you run none. `PLAN.md`'s ground rules hold for you.

You are given the package's directory and its measurement: `report.md`,
`digest.md` and `matrix.json`.

## Read

For each test the report proposes to remove:

- read the test and what it calls;
- read the kept tests `digest.md` names for its faults;
- read the production code both run.

`digest.md` has a part for each proposed test, in the order the files hold them.
It lists the faults the fewest other proposed tests share, which are the ones that
say what the test is about, each with a kept test that catches it alone. That test
is one of those that do, and often not the best: look for a better one yourself.

It opens with the faults to look at first, numbered, each with how many of the
proposed tests share it. Each test names by number those it may be the one to catch.
One that many share says nothing of any of them, unless the test states that very
rule. There are three kinds:

- "Never caught twice": some test caught it once, and nothing was shown to catch it
  again. Keep the test if it states the rule that fault breaks.
- "Only where the fence refused": the stand-in may have noticed the refusal and not
  the fault. Keep the test unless the stand-in plainly checks it.
- "Only by kept tests together": they fail or never end only in one process. That may not
  say what broke, and the merge gate may split a slow package over several processes.
  Keep the test if it states the rule that fault breaks.

Keep the test when it is the only one to prove any of these:

- an ordering, a race, a lock, a cancellation or a timeout;
- a scenario of several steps, where each step alone is tested elsewhere;
- an input no fault models: an odd line of a parser, an encoding, a boundary a
  constant does not name;
- a rule stated by the owner or in an `AGENTS.md`, or a regression with a date
  or a cause in its comment;
- that a program, a file or a connection is refused.

Also keep it when what catches its faults instead does so by accident: a test of
something else, that fails only because everything after the fault does. The next
reader could not find the rule there.

A name or a comment that sounds important is no reason. What it checks is.

Then read the rows the report proposes, under "Removable rows of kept tests". A
row stands for an input. Keep it when it is the only one of its kind: another
branch, a boundary, an encoding, an odd line, a dated regression. Remove it when
the code cannot tell its input from that of a row that stays. Where the report
kept a table whole, remove none of its rows.

## Remove

1. List the tests that go, one per line, in a file, and each row that goes as
   `TestName/row_name`, spelled as `go test` prints it.
2. In `testrun/`: `go run . redundancy prune -dir PACKAGE -delete FILE`.
3. Read the whole diff. Remove what only the gone tests needed and the tool does
   not touch: a comment heading them, a file in `testdata`. Restore anything that
   should not have gone.
4. `GOFLAGS=-trimpath go vet` the package, then run its remaining tests once with
   `zettel test run -go PACKAGE`.
5. Search the repository for the names of the tests that went, and correct any
   comment or document naming one.
6. One commit a package, saying how many tests, rows and lines went and that each
   fault they caught is caught by a kept test.

## Answer

One line a package: tests, rows and lines gone, tests proposed and kept, and why each
was kept. Nothing about how you worked.
