# Boundaries no kept test crosses

A second reader read every kept test on 2026-12-24 and listed the pairs of real
programs that none of them runs together. The tests that left did not cross them
either, except where a row says so.

| Boundary | Today | What happens |
| --- | --- | --- |
| A real daemon replaces a real shim in the middle of a turn | The daemon's tests use the fake shim; the e2e deploy step replaces the daemon only | Needs the parts below first |
| `zettel-watcher` and the daemon | `TestAFinishedWorkflowRunIsToldThroughTheRealWatcher` runs both: a follow goes out, and the notice comes back as a turn on the fake shim | Closed: on master since 2026-12-26 |
| A deploy with the real `bin/build-frontend.sh` | The daemon's tests use a fake build script; the script has its own shell tests. Both sides are held to `proto/vocab/staged-build.json`: what the script stages, where, and the lines the daemon reads | Closed without a test that runs the two together: on master since 2026-12-26 |
| A real store restarts under a live shim, sidecar and daemon | The end of `TestDaemonLifecycle/ColdGate`: the store is restarted behind the holder's code, and the next answer is drawn once with nothing lost | Closed: on master since 2026-12-26. Not in it: a restart while a turn or a detached shell runs, whose watch the store ends as Unavailable and not cleanly |
| The socket holder program with the daemon or the store | A stand-in in the test's process that runs the same `sockethold.Serve` as the program | Open: what is left untested together is how launchd hands the program its sockets, and its own restart. learn uses no holder |
| The sidecar's diagnostics to a real daemon | The end of `TestTurns/SkillInvocation` waits for one in the workspace's own log. The deploy step fails on a refused one | Closed: on master since 2026-12-26 |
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

## The Wi-Fi helper's build script and the daemon

Closed on 2026-12-26. A deploy's older daemon runs the newer
`wifi-helper/build.sh`, so the command it runs (the script, the place of the
output argument and `--reuse`) and the app's `Contents/Resources/source-sha256`
stand in `proto/vocab/staged-build.json`, where a fact may be added but never
removed. `daemon/internal/deploy` holds the daemon to them,
`bin/test-wifi-helper.sh` the script, and `bin/test-requirements.sh` the
installer, which reads the hash in the installed app. Where the app is staged is not among them:
the daemon chooses the path and tells the script.
