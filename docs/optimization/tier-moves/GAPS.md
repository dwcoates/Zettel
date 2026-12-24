# Boundaries no kept test crosses

A second reader read every kept test on 2026-12-24 and listed the pairs of real
programs that none of them runs together. The tests that left did not cross them
either, except where a row says so.

| Boundary | Today | What happens |
| --- | --- | --- |
| A real daemon replaces a real shim in the middle of a turn | The daemon's tests use the fake shim; the e2e deploy step replaces the daemon only | Being added to the e2e deploy step, `test-tier-moves` |
| `zettel-watcher` and the daemon | Each is tested alone; the harness points the daemon at a socket nobody serves | Being designed, `test-tier-moves` |
| A deploy with the real `bin/build-frontend.sh` | The daemon's tests use a fake build script; the script has its own shell tests | Open. First: do both sides read one written layout of what a build produces? |
| A real store restarts under a live shim, sidecar and daemon | The shim and the sidecar each test their reconnection against a fake store | Open. Every deploy that changes the store does this |
| The socket holder program with the daemon, the store or learn | An in-process stand-in | Open |
| The sidecar's diagnostics to a real daemon | The sidecar's test uses a fake daemon | Open |
| Emacs with a real daemon; the launcher with a real daemon; the built webapp in a browser engine | Each is tested against a fake of the other side | Not planned: no test may drive Emacs, and the realtests are a question in `../OWNER-TODO.md` |

Measure first, then decide: the daemon's harness starts six real helper services
for every daemon (`daemon/integration/harness/daemon.go`), and only a few tests
use one.
