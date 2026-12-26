# The vitest redundancy measurement's request follows its new tool (2026-12-24)

## Problem

The vitest measurement no longer drives Stryker. It runs on the same driver as
the Go one, which chooses the kept tests itself and writes its own report. Half
of its request named settings nothing reads any more.

## Landed changes

- `testrun.v1.RedundancyMeasurement` lost the settings only the old vitest tool
  read: universe, coverage drop, baseline, deletion set and overhead. Their
  numbers and names are reserved. What is left, both measurements take.
- `testrun.v1.RedundancyVitest` lost its coverage system's name, reserved, and
  gained `jobs`, how many vitest workers run at once. Unset keeps the tool's
  default, as every optional setting there does.
- `testrun.v1.RedundancyReport` and `testrun.v1.RedundancyUniverse` are unchanged.

## Why

- The driver keeps every caught fault caught and every reached fault site
  reached, so there is no universe to choose, no weight per kept case and no
  deletion set to verify.
- The report command stays though nothing writes its input any more. It is the one
  place that applies the owner's coverage budget, so taking it away is the owner's
  to rule on (`docs/optimization/OWNER-TODO.md`).

## Assumptions

- The daemon and the `zettel` command come from one build, so no older caller sends
  a retired field.

## Consequences

- `zettel test redundancy vitest` no longer takes `-universe`,
  `-max-coverage-drop`, `-baseline`, `-delete`, `-overhead` or `-system`, and
  takes `-jobs`.
- The daemon relays the request unread, so it changes nowhere but the bindings.
