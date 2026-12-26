# The Go redundancy measurement's request follows its new tool (2026-12-23)

## What changed

- `testrun.v1.RedundancyGo` lost three settings: the pin-calls list, the
  estimate switch and the hang bound. Their field numbers and names are
  reserved, and the pin-calls message is gone.
- `testrun.v1.RedundancyGo` gained `jobs`, how many test processes run at once.
  Unset keeps the tool's default, as every optional setting there does.
- `testrun.v1.RedundancyGoSuite` lost its kept and module fields, both reserved.
- The settings of the shared `testrun.v1.RedundancyMeasurement` that only the
  vitest tool reads (universe, coverage drop, baseline, deletion set, overhead)
  say so. They did not move to the vitest message.

## Why

- The Go tool was rebuilt. It breaks log records itself, so a test that asserts
  one is measured rather than pinned by the name of a helper it calls.
- It bounds every process by that test's own traced time, so a caller has no
  hang bound to choose.
- It proposes a kept set and never verifies a caller's deletion set, so there is
  nothing to estimate, and a suite has no kept tier to name.
- It measures one module, so a suite names no module of its own.

## Assumptions and rulings

- The daemon and the `zettel` command always come from one build, so no older
  caller sends a retired field. They are reserved all the same, so a number is
  never read as something else.
- The vitest-only settings stay in the shared message because moving them would
  renumber a contract for no behavior. The command line refuses them for Go.

## Consequences

- `zettel test redundancy go` no longer takes `-universe`,
  `-max-coverage-drop`, `-baseline`, `-delete`, `-overhead`, `-pin-calls`,
  `-estimate` or `-hang-bound`, and takes `-jobs`.
- The daemon relays the request unread, so it changes nowhere but the bindings.
