# Each failed test's own failure message

The merge bubble lets the user open a test, and no test said why it failed: a
unit is a group of tests and only the unit kept output. Designed autonomously.

## Assumptions

- The reader is the merge bubble (another workspace). It reads the run's typed
  events, so the text belongs on the test's result.
- The change is additive: old readers ignore the new fields and the new event,
  and stored event files read with both new oneofs of `TestRunTestFailed` unset.

## Iteration sequence

One package, one stage: the failed arm, then the per-test event.

## Landed changes

### `TestRunTestFailed` carries the failure

- WHAT: a oneof of the text (bounded, whole or cut with the bytes omitted) and
  an unattributed reason; a second oneof saying whether the test reported its
  own failure or was cut off.
- WHY: a test with no text must say so explicitly, never borrow another's.
  Cut off is its own fact: such a test may have failed for another test's doing,
  so the daemon's race findings must not take it for a test that failed by
  itself.
- CONSEQUENCES: the runner reads each framework's output per test. A unit's
  total failure text is bounded too, because one event is read with protodelim's
  4 MiB default limit, which old readers cannot raise.

### `test_ended` reports each test as it ends

- WHAT: a new event arm naming the unit, the suite and the result.
- WHY: an open suite in the bubble updates from it. Every suite kind already
  writes a line per finished test, so reading the output as it grows costs no
  unit any work; no kind is left out.
- CONSEQUENCES: events per run grow by one per test. `zettel test run` does not
  print them, since `unit_ended` states the same and each line costs the agent
  reading it.
