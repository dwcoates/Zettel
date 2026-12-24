# Boundaries no kept test crosses

A second reader read every kept test on 2026-12-24 and listed the pairs of real
programs that none of them runs together. The tests that left did not cross them
either, except where a row says so.

| Boundary | Today | What happens |
| --- | --- | --- |
| A real daemon replaces a real shim in the middle of a turn | The daemon's tests use the fake shim; the e2e deploy step replaces the daemon only | Needs the parts below first |
| `zettel-watcher` and the daemon | Each is tested alone; the harness points the daemon at a socket nobody serves | Designed below; needs the harness, `test-shared-setup` |
| A deploy with the real `bin/build-frontend.sh` | The daemon's tests use a fake build script; the script has its own shell tests | Open. First: do both sides read one written layout of what a build produces? |
| A real store restarts under a live shim, sidecar and daemon | The shim and the sidecar each test their reconnection against a fake store | Open. Every deploy that changes the store does this |
| The socket holder program with the daemon, the store or learn | An in-process stand-in | Open |
| The sidecar's diagnostics to a real daemon | The sidecar's test uses a fake daemon | Open |
| Emacs with a real daemon; the launcher with a real daemon; the built webapp in a browser engine | Each is tested against a fake of the other side | Not planned: no test may drive Emacs, and the realtests are a question in `../OWNER-TODO.md` |

Measure first, then decide: the daemon's harness starts six real helper services
for every daemon (`daemon/integration/harness/daemon.go`), and only a few tests
use one.

## A real shim replaced in the middle of a turn: what it needs

Staging a newer shim in the e2e deploy step is not enough (read 2026-12-24):

- Under `--fake` the vendor is code inside the shim, not a process, so the old
  shim refuses to let go of its turn (`agent-shim/claude/shim/src/main.ts:1136`).
- The newer shim the harness stages is a comment line, not a program.

So it needs a fake vendor that runs as a process behind the real vendor holder,
a second shim bundle that runs, and a copy of the bundle for each world. Until
then the halves are proven apart: the holder in the shim's
`held-child.test.ts`, the carry in the daemon's handover test with a fake shim.

## The watcher and the daemon: the test to write

One daemon integration test with a daemon and a state file of its own:

- It asks the daemon to follow a GitHub workflow run that a scripted fake `gh`
  reports as already completed.
- The real `zettel-watcher` answers, wakes itself, and submits the notice, which
  must reach the fake shim as a new turn. Nothing waits for a poll.
- That crosses both sockets and the watcher's read of the daemon's database.
- It needs a starter in the harness, shaped like `resourcesservice.go`, an
  option for it, the watcher linked with the fake `gh` and with Slack off, and
  entries in the roster.
- Estimated cost, not measured: under a second of test time, one more daemon and
  service, and one more program to link when the daemon changes.
