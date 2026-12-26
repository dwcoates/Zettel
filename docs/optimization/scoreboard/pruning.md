# 2. Pruning: results

## Go unit tests

Workspace `test-pruning`.

**Goals.** Every Go unit package measured, and every proposed removal read by an Opus
agent. A third of the unit test lines gone in every module, about 200,000 in the daemon.
`internal/wsm` at half its gate CPU. No fault or line that was caught or reached before
is lost: each caught fault is shown caught by a kept test alone or by several together,
and a sample of packages is measured again after. The ranked list is in `PRUNING.md`.

**Landed.** `daemon/internal/resolve/sidebar`: 128 of 666 tests and 52 table rows gone,
2,622 lines with their helpers. The old measure's verdicts were unsafe to act on, so it
was rebuilt first.

**Measured.** Measured on 2026-12-24 in `sidebar`, for 4h45m of CPU: 666 tests, 16,059
lines, 6.4 s; proposed 251 tests (4,894 lines, 1.5 s) and 119 rows (312 lines). The 128
tests that went took 0.7 s of the 6.4 s. `heldingress`: 13 of 40 tests proposed, 301 of
932 lines, none removed yet
.
