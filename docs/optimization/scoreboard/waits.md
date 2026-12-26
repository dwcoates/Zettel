# 4. Waits: results

## Tests that wait for a clock

Workspace `test-waits`.

**Goals.** No Go unit test waits 0.15 s or more (51 did); no one-shot timer of 10 ms or
more fires in a passing test without a declared reason; no polls of our own processes in
Go test code (35 sites, now 7, each with a reason). A daemon integration test that stays
sits through no one-shot timer of 10 ms or more, but for two named in the first census.
The design is `WAITS.md`.

**Landed.** By 2026-12-26: one shared clock for every Go system (`zettel/logging/clock`)
with one fake that tests drive, rules that refuse any other clock or wait, and a census
of the timers that run out, pushed per unit with each gate; every wait in `WAITS.md`'s
unit table gone or driven by the fake; service stop bounds sized from what a loaded host
measured; the sidecar reading a transcript when the kernel says it changed, no longer
once a second (`WAITS-SIDECAR.md`). And last, on 2026-12-26 at 09:11: the polls of the
tests that stay end on events, the reaper's integration test asks for its sweep, one
follow of a service's watch in place of four, and an outage the daemon observed ends
when the network returns, not up to 5 s later.

**Measured.** Waiting in the tests of the unit table: 46.9 s before, about 0.35 s after.
The reaper's test: 5.6 s in a gate before, 0.66 s after. Files that write a clock of
their own: 62 before, none after. From the vendor's stamp on a line to the store holding
it, live: median 0.52 s before (p90 0.99 s), 0.09 s after (p90 0.15 s, 9,440 pickups on
2026-12-26). The goal of 0.05 s cannot be met so counted: the vendor itself writes half
of its lines about 0.09 s after stamping them.
