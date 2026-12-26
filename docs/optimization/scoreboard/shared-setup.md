# 3. Shared setup: results

## Cheaper databases and harnesses

Workspace `test-shared-setup`.

**Goals.** Daemon integration units, CPU-seconds a gate run, from the day before
2026-12-23: boots 72 to under 15; the test binary 165 to under 50; all five units 398 to
under 150. `internal/wsm` 43 to under 20. Since 2026-12-26, all the integration units
together under 20.

**Landed.** 2026-12-25: a fresh state database is created from its generated final
statements (`daemon/internal/wsm/freshschema.sql`), not by replaying 216 layout steps.
The same day: the migration tests carry each distinct old file forward once, every case
on its own copy (`carryforward_test.go`); every other package opens its state through
`wsmtest`, which closes it with the test; the CPU sampler no longer loses a test
binary's use as it exits. 2026-12-26, the harness (`cheap-test-harness`): it pays for
what changed. Followed files keep their registrations (production's follows too), one
follow a wait, one reading of a daemon's warnings and of each log, one tick for every
open bound, one linked copy of the prompts; a profiled run keeps a killed daemon's
profile. The same day, the serving daemon (`cheap-serving-daemon`): a service's start, a
boot's look at its services and a deploy read an unchanged installed binary's hash from
the cache beside it, and a boot asks the service manager about each service once, not
twice. Sixteen integration tests keep a daemon of their own, each listed with its reason
by a rule that refuses a new one; the three that move what a host holds once share one.

**Measured.** CPU per fresh database, 20 creations each in one targeted run on the
shared machine, unsynced writes, measured twice: 298 and 300 ms replayed, 8.4 and 9.0 ms
from the statements. The whole `Open` of a new file is 8.7 and 9.1 ms, of an existing
one 1.5 and 1.7 ms. A ready-made file image would save about 7 ms more, and was refused:
it cannot be merged and would freeze a creation instant. Before the carried files,
2026-12-24: over 20 gate runs in 24 hours on the loaded shared machine, all of
`internal/wsm`'s tests took 82.8 CPU-seconds a run, and 103 of the 107 tests changed
37.7. After, merge gates, CPU-seconds a run, each run read on its own (hourly means,
which an earlier version of this text used, mix whole and partial runs): `internal/wsm`
108 to 34 at the landing of 2026-12-25, about 43 when a gate splits it over four units;
the goal of 20 is not met, and what is left is spread over some 2,500 tests. The harness
before, 2026-12-23, `-profile`, High Power, governor off: 25 canonical cases 23.7 CPU-s
in 5 units, the test binary 7.8 of them; 7 boot-heavy tests 20.8 in 4 units, the test
binary 6.1. Merge gates, all the integration units together, CPU-seconds a run: about
510 on 2026-12-25 before the fresh schema, about 490 after it, 390 before the moved
tests landed on 2026-12-26 and 46 to 61 after, 36 to 39 after `cheap-test-harness`, 23
to 27 in the first three after the serving daemon's second landing. The largest fall
belongs to `test-tier-moves`, and gates already read 27 to 28 shortly before that last
landing, so its own share is not separable. Fresh daemon boots in these units had fallen
from about 72 to about 40 with the fresh schema of 2026-12-25. Of those three, fresh
daemon boots are 1.2 to 1.4, the test binary 5 to 8 and the daemon processes, boots
included, 13 to 16. Asking the state database before every operation whether the
Watcher's file is attached was 12% of the CPU of the 8 daemons in one profiled run that
day; `state-reads-own-connections` ended it.
