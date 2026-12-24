# Can the redundancy tool's verdicts be trusted? (2026-12-23)

The Zettel Optimization program wants every test gone that adds nothing to what
the others catch. That stands on `zettel test redundancy`, so this is what its
first version could and could not say, and what replaced it for Go.

The first version and its pilot:
[2026-10-14-test-redundancy-measure-qsp.md](2026-10-14-test-redundancy-measure-qsp.md).

## Verdict

- Not safe to act on. A test it called removable could be the only one catching
  a kind of bug the tool never tried.
- Not able to scale. It ran one process at a time, each case under each fault it
  reached, and its exact search for the cheapest kept set grows past use at a
  whole package's thousands of faults.
- Not safe to run. A faulted process had the full rights of the user who
  started the measurement.

## What its faults could not express

It swapped operators, dropped call statements, flipped `true` and `false`, and
turned a returned error into nil. It could not break:

- an assignment, a struct field, or a value stored, passed or returned;
- a plain condition such as `if ok`;
- the text of a query;
- a log record's message, fields or level, which it handled by keeping every
  test that called a named helper;
- one of several results.

A test whose only job is one of these caught nothing the tool could see, so it
read as redundant.

## What replaced it, for Go

- `gofault` breaks all of the above, still in one build per module.
- A test runs only under faults that changed something in its own trace. Faults
  run in groups of 32 and a failing group is halved until its fault is found.
- The kept set comes from a weighted greedy cover, then a proof: every caught
  fault must be caught a second time, by one kept test running alone. A removed
  test goes back when no kept one does. A fault nothing catches twice is named
  in the report, and one test that caught it stays.
- A test that fails for no fault's sake would seem to catch many. Each test a
  proof names runs once under a fault it does not reach, and one that fails
  there proves nothing and stays. One whose catches did not all repeat must
  repeat each it proves three times more.
- A test no fault changes is kept, since the measure has nothing to say of it.
  What starts every process, such as a package variable, does not count.
- A process that dies is not always the running test's doing. A fault no blamed
  test catches again is tried on every test whose verdict that process hid. Where
  tests fail the process only together, all of them stay.
- Packages are measured dependencies first. A fault a package's own kept tests
  miss is asked of the packages that use it, so a test there that alone catches
  it stays.
- Every faulted process is fenced by the kernel. The need was shown, not
  supposed: an unfenced run of `internal/heldingress` blanked a path and wrote
  two files into the source tree.

## The first package

`daemon/internal/heldingress`, before the fence, on a busy host:

| What | Number |
| --- | --- |
| Tests, and proposed for removal | 40, 13 |
| Test lines, and proposed for removal | 932, 301 |
| Faults killed, hung, survived, unchanged, unreached | 325, 12, 137, 8, 50 |
| Wall, CPU | 1m39s, 32s |

How much a choice misses, by leaving one kind of fault out of the choice and
counting what it then loses:

| Kind left out | Caught by the whole set | Lost |
| --- | --- | --- |
| values | 204 | 33 |
| statements | 44 | 1 |
| conditions | 28 | 0 |
| operators | 49 | 0 |

So a choice made without value faults, most of which the first version did not
have, loses one caught value bug in six on this package. That estimates its
error; its own verdicts were not re-measured.

## What no version sees

A reader must decide these, which is why the tool proposes and never removes:

- Races and ordering. No fault reorders two events.
- A scenario of several steps. Each fault breaks one site, and a smaller test
  often catches that one too.
- An input no fault models, such as a parser's odd line.
- Two faults of one group hiding each other. Those that only a group cleared are
  dealt into other groups against the tests that go, which bounds it.
- What a test notices only because the fence refused something. Such a catch is
  used only where there is no other, and the report counts it. It is known by
  its output saying "operation not permitted", so a test that hides the error
  hides this too.
- A test that fails rarely, once in many runs, whatever is broken.
- A test asserting that a program or a connection fails. Inside the fence it
  passes because the fence refused, so it may catch nothing and read as
  redundant.
- A fault of a package no program is built from is asked of its own tests alone.
- A dependency's tests that changed after a package was measured. The package is
  not asked again until its own inputs change.
