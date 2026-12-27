# A redundancy measurement survives a daemon deploy

A `zettel test redundancy` measurement ran as the daemon's own child, so every
daemon replacement killed it. It now runs on the tests service, as merge gates
do, and the command follows it from daemon to daemon.

Design mode: autonomous.

## Landed changes

- **The tests service takes a run's input file.** `StartRunRequest` carries the
  bytes; the service writes them to a file of the run's own, appends its path
  to the command, and removes it when the run ends. The file then lives exactly
  as long as the run, whatever becomes of the daemon that sent it.
- **The tests service takes a no-watcher bound.** A run started with one is
  stopped once it has stood with no watcher for that long: its group is sent
  SIGTERM, so the measurement ends the process groups it started and removes
  its scratch directories, and is killed 8s later. Unset means never, which is
  what a merge gate sends. Its end is its own arm, so a late caller is told
  why rather than "stopped".
  - The service is the one owner: a caller that left and a daemon that exited
    need no telling apart, and the daemon never stops a measurement.
- **The redundancy stream names the run and numbers its lines**
  (`zettel.v1.RedundancyRunId`, `zettel.v1.RedundancyRunLine`). The daemon
  translates the service's messages one to one, as `src/proto/AGENTS.md` rules for
  an auxiliary service's protos.
- **`WatchRedundancy` watches a named run from a line.** It names no workspace,
  so the daemon the shared address reaches serves it, whichever daemon started
  the run.
- **One failure vocabulary for a run's watch**, shared by both streams:
  unknown, lost, unwatched, unreadable, service unreachable, transferring
  away, daemon stopping, no run named. The command follows the last two
  daemon causes and an unreachable service, since a restarting service next
  says the run is lost; every other ends it.
- **`watching` opens a watch**, so a caller knows a daemon has it before the
  run writes anything. An exiting daemon answers its failure instead, so a
  caller never counts it as serving the run.

## Assumptions

- A deploy that restarts the tests service itself still loses a measurement.
  The next life of the service settles it as lost and the command says so.
- The bound (30s) is sized from `zettel-metrics --restarts 7d` on
  2026-12-23: deploy handover p99 12.6s, successor serving p99 11.9s, cold
  boot serving p99 4.9s.
