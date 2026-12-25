# Brief: read one package's proposals and prune it

You decide which of a Go package's proposed tests go. The measurement is done;
you run none. `PLAN.md`'s ground rules hold for you.

You are given the package's directory and its measurement: `report.md`,
`matrix.json` and `removed.tsv`.

## Read

For each test the report proposes to remove:

- read the test and what it calls;
- read the kept tests `removed.tsv` names for its faults;
- read the production code both run.

`removed.tsv` marks two kinds of row to look at first. "Never caught twice" is a
fault the test caught once and no test caught again: keep the test if it states
the rule that fault breaks. "Only where the fence refused" is a stand-in that may
have noticed the refusal and not the fault: keep the test unless the stand-in
plainly checks it.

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

Then look past the proposals. A table may hold rows that differ in nothing the
code branches on. Propose those in your answer with the branch each one repeats,
and remove none: the measurement did not cover them.

## Remove

1. List the tests that go, one per line, in a file.
2. In `testrun/`: `go run . redundancy prune -dir PACKAGE -delete FILE`.
3. Read the whole diff. Remove what only the gone tests needed and the tool does
   not touch: a comment heading them, a file in `testdata`. Restore anything that
   should not have gone.
4. `GOFLAGS=-trimpath go vet` the package, then run its remaining tests once with
   `zettel test run -go PACKAGE`.
5. Search the repository for the names of the tests that went, and correct any
   comment or document naming one.
6. One commit a package, saying how many tests and lines went and that each
   fault they caught is caught by a kept test.

## Answer

One line a package: tests and lines gone, tests proposed and kept, and why each
was kept. Nothing about how you worked.
