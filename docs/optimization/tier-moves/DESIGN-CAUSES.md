# The design causes that held tests at the integration tier, checked again

Section 4 of `docs/investigations/2026-11-26-daemon-refactor-plan.md` lists them
as of 2026-11-26. This is each one read against the code on 2026-12-23, by
search and reading, with who fixes what is left.

| Item | Today | What is left, and who does it |
| --- | --- | --- |
| 4.1 Test-only knobs | Four left with their last tests: the first watcher start hold, the feed tail retention, the footer's momentary dwell and the merge pause in terminal. The merge pause after a capture (`ZETTEL_MERGE_PAUSE_AFTER_CAPTURE`) left too, with the e2e step that set it. `ZETTEL_TEST_ADOPT_AWAITS_PARTICIPANTS` holds the handover gap for tests that stay. Four more had no user left but their own tests and are gone: `ZETTEL_HOLDOUT_WARN_EVERY`, `ZETTEL_TEST_KEEPALIVE_INTERVAL`, `ZETTEL_TEST_KEEPALIVE_RUN_CAP` and `ZETTEL_TEST_SMALL_CONTEXT_TOKENS`. | Nothing. |
| 4.2 Turn order composed only in `graph.go` | Gone: `internal/turnpath` composes it, and its own tests hold the order. | Nothing. |
| 4.3 Shutdown order lives in defer order | Gone: `cmd/zettel/exitorder.go` lists every step of the exit in its order, each with its reason, and `run` arms a step where it makes what the step ends. The order, each reason and a boot ending at each stage have tests. | Nothing. |
| 4.4 Decisions visible only as log text | Not a blocker any more. `classifySource` returns its answer and has unit tests. `turn_open_at_attach` is asserted by `sessionwatcher` unit tests. | Nothing for the tier. |
| 4.5 Merge tests pay for a workspace creation | Gone from this tier: the merge package's own tests seed the row, and one landing and one handover of a running merge stay here. | Nothing for the tier. |
| 4.6 Process-wide options | The `IdleCutoffMS` sites left with their tests. The handover test alone sets `MULTI_REPO_ROOT`. | Nothing. |
| 4.7 Restarts to fake a session's state | Those tests left, and their unit tests seed rows. | Nothing. |
| 4.8 The terminal kind `deleted` | Holds. Nothing in production writes it; `wsm`, `merge`, `workspace` and `server` read it. | Asked in `../OWNER-TODO.md`, because the removal takes away error handling. |
| 4.9 Branches with no unit test | Mostly out of date. `clientLevel` is tested through `TestClientLogKeepsTheClientsLevel`; the Emacs arm of `WatchDaemon` and the attention clear each have several. | `setArm` has no direct test; it runs under every refusal test. |
| 4.10 Boot tests moved halfway | Gone: `run` is driven whole by unit tests. | Nothing. |
| 4.11 One act seen by several daemons | Gone: the exit streams test starts one daemon. | Nothing. |
| 4.12 Stale comments | Gone. | Nothing. |

A cause the plan does not name, found by the audits: a connection between two
parts in `graph.go` can be left out without any error, so a test that boots the
daemon is the only thing that notices. Where it matters, the constructor now
refuses the missing part by name. Each mover does this for the parts its tests
guard.
