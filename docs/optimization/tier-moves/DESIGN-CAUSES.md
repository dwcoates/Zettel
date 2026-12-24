# The design causes that held tests at the integration tier, checked again

Section 4 of `docs/investigations/2026-11-26-daemon-refactor-plan.md` lists them
as of 2026-11-26. This is each one read against the code on 2026-12-23, by
search and reading, with who fixes what is left.

| Item | Today | What is left, and who does it |
| --- | --- | --- |
| 4.1 Test-only knobs | Five stand. `ZETTEL_TEST_HOLD_FIRST_WATCHER_START` has no user but its own tests. `ZETTEL_FEED_TAIL_RETENTION`, `ZETTEL_FOOTER_MOMENTARY_DWELL` and `ZETTEL_MERGE_PAUSE_IN_TERMINAL` have users only among the leaving tests. `ZETTEL_TEST_ADOPT_AWAITS_PARTICIPANTS` holds the handover gap for tests that stay. | The first four go with their last test: the feed, prompt (dwell and the watcher hold) and merge movers. The fifth stays. |
| 4.2 Turn order composed only in `graph.go` | Holds. | `turn-path-module` extracts `internal/turnpath`. |
| 4.3 Shutdown order lives in defer order | Holds: about 15 deferred steps in `cmd/zettel/run.go`. Only the roster changers' order is a list. The teardown tests cover its report, not its order. | One ordered list of named steps with a test of the order. After `boot-tests-to-units` lands, agreed with `daemon-decomposition`. |
| 4.4 Decisions visible only as log text | Not a blocker any more. `classifySource` returns its answer and has unit tests. `turn_open_at_attach` is asserted by `sessionwatcher` unit tests. | Nothing for the tier. |
| 4.5 Merge tests pay for a workspace creation | Holds for the integration tests: `layoutFor` still reads a creation job. The merge package's own tests seed the row, so it no longer keeps a test at this tier. | `merge-tests-to-units` removes the integration helpers. |
| 4.6 Process-wide options | Five `IdleCutoffMS` sites and one `MULTI_REPO_ROOT` site, all in leaving tests except the handover's. | Goes with the tests. |
| 4.7 Restarts to fake a session's state | Same: such tests are leaving, and their unit tests seed rows. | Goes with the tests. |
| 4.8 The terminal kind `deleted` | Holds. Nothing in production writes it; `wsm`, `merge`, `workspace` and `server` read it. | Asked in `../OWNER-TODO.md`, because the removal takes away error handling. |
| 4.9 Branches with no unit test | Mostly out of date. `clientLevel` is tested through `TestClientLogKeepsTheClientsLevel`; the Emacs arm of `WatchDaemon` and the attention clear each have several. | `setArm` has no direct test; it runs under every refusal test. |
| 4.10 Boot tests moved halfway | Holds: `main` and `run` could not be driven for four of them. | `boot-tests-to-units` frees all four. |
| 4.11 One act seen by several daemons | Holds for the exit streams test, which starts four daemons. | `boot-tests-to-units` makes it one. |
| 4.12 Stale comments | `drain_rollout_test.go:1189` still says a test is expected to be red, and `prompt_test.go:1376` still allows `daemon.refusal.unlanded_arm`. | The deploy and prompt movers. |

A cause the plan does not name, found by the audits: a connection between two
parts in `graph.go` can be left out without any error, so a test that boots the
daemon is the only thing that notices. Where it matters, the constructor now
refuses the missing part by name. Each mover does this for the parts its tests
guard.
