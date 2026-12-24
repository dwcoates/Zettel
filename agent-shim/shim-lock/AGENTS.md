# agent-shim/shim-lock/

`shim-lock` TAKES one kernel `flock(2)` on behalf of a parent that cannot take
one itself, and exits, leaving the parent holding it. It is how the shim makes
its session and workspace claims.

## Why it exists

The daemon PROBES the shim's claims with Go's
`syscall.Flock(LOCK_EX|LOCK_NB)` (`daemon/internal/sessionlock`), so whatever
holds one must be a real kernel flock ON THE SAME PATH. Node has no flock. The
shim used to reach one through `open(2)`'s `O_EXLOCK`, which exists only on
macOS/BSD — so on Linux the shim refused to start ANY session and every Linux
deployment was dead in the water.

This binary is ONE code path on both platforms. A flock belongs to the OPEN FILE
DESCRIPTION, which a descriptor handed to a child shares, so the lock this
process takes on the shim's open file is the shim's once this process exits.

## The protocol

`shim-lock --inherited <lock-path>` — the shim's `src/locks.ts` is its only
speaker.

| channel | meaning |
| --- | --- |
| argv | `--inherited` and the lock file path |
| fd 3 | that file, opened by the shim |
| stdout | the single line `locked`, written ONLY once the flock is held |
| stderr | structured JSON records (`internal/logging`) |
| exit 0 | the lock is held on the inherited descriptor |
| exit 1 | anything failed |
| exit 2 | the arguments were neither form |
| exit 3 | the lock is HELD BY ANOTHER PROCESS (`EWOULDBLOCK`) |

Four rules the protocol rests on, none of them negotiable:

- **The ready line comes after the flock, never before it.** The shim reads it
  as proof the claim is made; announcing intent would let a session start over
  a lock nobody holds.
- **Exit 3 is distinct from exit 1.** The shim turns 3 into a typed
  `conversation_owned` StartSession refusal and 1 into
  `lock_holder_unavailable` naming the exit code.
  Collapsing them would make an unwritable lock directory look like a live
  duplicate.
- **A claim that succeeded sets the lock file's times, before the ready line; a
  refused one never touches the file.** The kernel reports a lock let go to
  whoever watches the file and says nothing of one taken, so this is how the
  sidecar learns that a session has begun
  (`agent-shim/claude/shim-sidecar/locks.go`). A failure to set them is one
  ERROR (`shim-lock.announce`) and the claim stands.
- **stdout is a protocol channel, not a log sink.** Every diagnostic goes to
  stderr, which the shim drains into its own `shim-session-lock` records.

## Release on death, however death comes

The shim's descriptor is the lock's only holder. When the shim exits —
cleanly, on a crash, on SIGKILL — the kernel closes it and drops the lock.
There is no stale lock to reap, no PID-reuse hazard, and no second process
whose own death could free the lock under a live session.

## The form an earlier build's shim speaks

`shim-lock <lock-path>`, with no descriptor, is how a shim built before
2026-12-24 claims its locks: this process opens the file, holds the lock until
its stdin ends, and ignores SIGTERM, SIGINT and SIGHUP, which reach the shim's
whole group (released on one, the lock read free under a live session and a
booting daemon adopted it as inert, 2026-10-03). A shim outlives the deploy that
replaces this binary, so the form stays until no such shim can still start a
session, and then goes.

## Where the binary lives

`bin/build-frontend.sh lock` builds it to `$ZETTEL_HOME/bin/shim-lock`,
beside `shim-store` and `shim-claude-sidecar`, and `lock` is in the script's
DEFAULT target set because the shim cannot start a session without it. The
shim resolves it from `ZETTEL_SHIM_LOCK_BIN` when set, and from that cache
path otherwise; every suite that spawns a real shim sets the override at a
binary it built itself.

## Tests

Tests run through the daemon, naming only the tests the change added or changed (`zettel test run`); the `zettel-tests` skill says how, and the full suite is the merge queue's gate.

The suite re-executes its own test binary as the holder (`TestMain` honors
`SHIM_LOCK_TEST_HELPER_ARGS`), so it drives REAL child processes and REAL
kernel locks with no build step. It synchronizes on the ready line and on
process exit — never on a clock.

Its coverage is a coverage run of its suite (`zettel test run -suite lock
-coverage`).

## Performance lessons (living document)

THIS SECTION IS A LIVING DOCUMENT. Whenever an important performance lesson
about shim-lock is found -- at runtime or in its tests -- add or update an entry
here: what was slow or heavy, the evidence with numbers and the date, the fix
and its commit (or the open item). Test-performance lessons also go into the
`/zettel-tests` skill; runtime profiling and the perf-sensitive list live in
`/zettel-profile`.

- A HOLDER THAT LIVED AS LONG AS ITS SESSION COST 3MB, AND A SESSION HAD TWO
  (2026-12-23: 146 of them held 438MB for 73 sessions). Nothing about a kernel
  lock needs a process of its own: the lock now stays on the shim's own open
  file, and this process runs for a few milliseconds.
