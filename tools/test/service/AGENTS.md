# tools/test/service/

The test service, `com.zettel.tests`: a singleton process the platform's
service manager keeps running, like the store and the sidecar, that owns
every merge queue gate's run and every redundancy measurement, and serves
`testservice.v1.Tests`
(`src/proto/src/testservice/v1/`) over Connect on a unix socket. The daemon is
its only caller (`src/daemon/internal/testsclient`). Its service entry is
`requirements.json`, rendered as `src/services/AGENTS.md` says.

## Why it exists

A gate run as the daemon's own child died with the daemon, so every deploy
restarted the head's gate from its start. Here, the run outlives every
daemon:

- The gate starts its run here and records the run's id in the merge's
  progress (`src/daemon/internal/merge/gateservice.go`) before it watches it.
- A merge resumed on the next daemon, or after a pause, a transfer or a
  handover, watches the same run again from its first line to its end.
- A gate whose merge was taken back, or whose resume found the target moved,
  stops its run.

A redundancy measurement (`zettel test redundancy`) takes longer than a daemon
serves between deploys, so it runs here too
(`src/daemon/internal/server/runredundancy.go`): the daemon starts it with its
request as the run's input and a no-watcher bound, relays its watch, and the
command watches the same run again on the next daemon.

## Glossary

| Term | Meaning | Known synonyms / code identifier |
|---|---|---|
| run | One command the service started for a gate or a measurement, in its own process group, with its output kept by line. | code: `runs.Spec` (what it runs), `runs.End` (how it ended) |
| run registry | The directory holding every run: `<root>/<id>/` with `run.json` (its spec and group), `output.log`, `input` while a run given one runs, and, once it ended, `end.json`. | code: `runs.Registry` |
| watch | A read of a run's lines from any line, following it live until it ends. | |
| lost | A run a previous life of the service left without an end: the next life kills its group and settles it as lost. | |
| no-watcher bound | How long a run may stand with no watch open before the service stops it; a run started with none is never stopped for it. | code: `runs.Spec.UnwatchedBound`, wire: `unwatched_bound_ms` |
| unwatched | A run the service stopped because its no-watcher bound passed. | wire: `testservice.v1.RunUnwatched` |

## Rules

- **A run ends only with its command, a Stop, its no-watcher bound, or the
  service's next life.** The service's own shutdown leaves its runs going; the
  next life settles each one it finds unended as lost, killing its group.
- **A run with a no-watcher bound is asked to end before it is killed.** Its
  group is sent SIGTERM and killed `unwatchedKillGrace` later, both when its
  bound passes and when the next life of the service finds it left over, so a
  measurement ends the process groups it started and removes its scratch
  directories. A Stop, and a run with no bound, are killed at once.
- **The no-watcher bound is the one thing that stops an abandoned run.** A
  caller that left and a daemon that exited look the same here, and neither
  stops the run itself. The bound counts from the start and again each time
  the last watch ends. A merge gate sets none: its run waits for the merge's
  resume however long that takes.
- **A run's input lives as long as the run.** The service writes it, appends
  its path to the command, and removes it once the run ends or is settled as
  lost, so no caller keeps a file for a run that outlives it.
- **A stop kills the whole group**, until no live member is left
  (`zettel/logging/childgroup.KillGroup`): a script's background children
  die with it.
- **Ended runs are pruned after `runs.Retention` (24h)**, when the registry
  opens.
- **Every record goes through `recordlog`**, under the runtime `tests`;
  `bin/logs.sh` reads it.
- **A test harness hands the service its socket** with `--listen-fd`, so a
  client's first connect queues until the service accepts and there is no
  readiness to wait for (`src/daemon/integration/harness/testservice.go`).

## Tests

The suite is `testservice` in the roster (`tools/test/runner/roster/roster.go`); run
only the tests a change adds or changes, through `zettel test run`, as
the `zettel-tests` skill says.
