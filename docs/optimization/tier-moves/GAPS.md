# Boundaries no kept test crosses

A second reader read every kept test on 2026-12-24 and listed the pairs of real
programs that none of them runs together. The tests that left did not cross them
either, except where a row says so.

| Boundary | Today | What happens |
| --- | --- | --- |
| A real daemon replaces a real shim in the middle of a turn | The daemon's tests use the fake shim; the e2e deploy step replaces the daemon only | Needs the parts below first |
| `zettel-watcher` and the daemon | Each is tested alone; the harness points the daemon at a socket nobody serves | Designed below; needs the harness, `test-shared-setup` |
| A deploy with the real `bin/build-frontend.sh` | The daemon's tests use a fake build script; the script has its own shell tests | With the workspace `deploy-config-in-binary` |
| A real store restarts under a live shim, sidecar and daemon | The end of `TestDaemonLifecycle/ColdGate`: the store is restarted behind the holder's code, and the next answer is drawn once with nothing lost | Written, and passed on 2026-12-25. Not in it: a restart while a turn or a detached shell runs, whose watch the store ends as Unavailable and not cleanly |
| The socket holder program with the daemon or the store | A stand-in in the test's process that runs the same `sockethold.Serve` as the program | Open: what is left untested together is how launchd hands the program its sockets, and its own restart. learn uses no holder |
| The sidecar's diagnostics to a real daemon | The end of `TestTurns/SkillInvocation` waits for one in the workspace's own log. The deploy step now fails on a refused one | Written, and passed on 2026-12-25 |
| Emacs with a real daemon; the launcher with a real daemon; the built webapp in a browser engine | Each is tested against a fake of the other side | Not planned: no test may drive Emacs, and the realtests are a question in `../OWNER-TODO.md` |

Measure first, then decide: the daemon's harness starts six real helper services
for every daemon (`daemon/integration/harness/daemon.go`), and only a few tests
use one.

## A real shim replaced in the middle of a turn: what it needs

Staging a newer shim in the e2e deploy step is not enough (read 2026-12-24):

- Under `--fake` the vendor is code inside the shim, not a process, so the old
  shim refuses to let go of its turn (`holdVendorChild` in `agent-shim/claude/shim/src/main.ts`).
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

## The Wi-Fi helper's build script and the daemon

A deploy's older daemon runs the newer `wifi-helper/build.sh`, and both spell
`--reuse` and `Contents/Resources/source-sha256` for themselves
(`daemon/internal/deploy/builder.go`). Nothing holds the two together. A renamed
flag fails the deploy; a renamed path only builds and signs the helper again.
Once `deploy-config-in-binary` has landed, both belong in its
`proto/vocab/staged-build.json`, held from each side as the build's facts are.
