# Fake-SDK scenario coverage matrix — Zettel

SELF-VERIFYING. Every mechanical fact below is DERIVED and asserted by
`tests/e2e/kit/scans/scenariomatrix_test.go` (`TestScenarioMatrixMatchesReality`),
which runs in the e2e-kit suite, spawns nothing, and drives no scenario. This document was
hand-maintained until it was caught lying in both directions on the same day
— twelve `!api-*` rows reading `uncovered` while one file drove every one of
them, twenty session and tool rows reading `uncovered` with strong tests
already standing behind nineteen, and summary counts that disagreed with the
table they summarized. Two agents nearly wrote duplicate tests off it. So it
is no longer maintained by hand; it is regenerated:

```bash
(cd tests/e2e/kit && ZETTEL_MATRIX_WRITE=1 go test -count=1 ./scans -run TestScenarioMatrixMatchesReality)
```

## What is derived, and from where

- **The canonical scenario list** comes from the mocked vendor's own source,
  `agent-shim/claude/shim/src/fake/scenarios/*.ts`, cross-checked against the
  registry-GENERATED prompt table in `agent-shim/claude/shim/AGENTS.md` (that
  table is rendered by `scripts/scenario-table.ts` from `SCENARIOS`, and
  `test/fake/registry.test.ts` asserts the committed copy matches the
  renderer in both directions). Two independent readings of one registry: a
  scenario added, renamed or deleted there fails the check until this
  document follows.
- **Which test file drives which scenario** comes from the TESTS, never from
  this document's prose. The check applies the vendor's own selection rule
  (`fake/registry.ts`'s `selectScenario`, golden-name `ALIASES` included) to
  the string literals the tests actually submit, and resolves the bare-name
  arguments of the drive helpers that prepend the `!` themselves
  (`driveScenarioToCompletion` in Go; `driveTurn`/`driveScenario`/
  `driveScenarioRow`, and one level of local wrapper, in the webapp layer).
  An argument shape the check cannot read is a FAILURE, not a silent zero.
- **Sections (b) and (c)** — the counts and the uncovered/weak lists — are
  computed from table (a)'s own columns, so the document cannot contradict
  itself.

## What this check cannot decide

Whether an assertion is STRONG or WEAK is a reading of the test body, and no
script can make that judgment. So three things stay HAND-WRITTEN and are not
checked: the `Grounded?` column, the `Strongest assertion` column, and the
choice between `covered` and `weak`. The one part of a `Strongest assertion`
cell the check does read is the Go tests it names: each must be a top-level
test or a scenario's step (`Scenario/Xxx`) of the e2e package, or a test of
the daemon's integration tier (`TestEveryGoTestAMatrixCellNamesExists`). What the check does enforce is the
mechanical half of the verdict: a row reading `uncovered` must have no test
driving it, and a row reading `covered` or `weak` must have one. It never
promotes `weak` to `covered`, and a regenerated row for a newly-driven
scenario defaults to `weak` for a human to read and raise.

Two further limits, stated rather than hidden:

- **The default prose scenario has no row.** It is selected by every prompt
  that names no scenario, so "which tests drive it" would be nearly every
  file in the suite and would say nothing. `!prose-streamed`, its registered
  alias, is treated as selecting it and therefore contributes no row either.
- **Covered means e2e drives the scenario, OR both of its halves are pinned
  and joined** (the owner's ruling (a) of 2026-10-14,
  docs/investigations/2026-10-14-test-tier-audit-e2e-edj.md, "Rulings"),
  **OR a step retired to a system's own tier pins replacements proving both
  halves** (section (f); owner ruling, 2026-11-13).
  - The e2e columns are Go (`tests/e2e/*_e2e_test.go`) and webapp
    (`webapp/test/webapp-layer/*.layer.test.ts`, only the files a Go test of
    the e2e package starts by name).
    The Emacs e2e column left with the Emacs e2e layer (removed 2026-11-13,
    `tests/e2e/AGENTS.md`): Emacs's own behavior is ERT's against the fake daemon,
    and no layer here drives Emacs.
  - The halves are goldens in `tests/testdata/scenario-goldens/<scenario>/`:
    `frames.json` is the shim's half, what its fold produces for the scenario
    (`agent-shim/claude/shim/test/fake/goldens.test.ts`); `feed.json` is the
    daemon's half, what its root feed draws from those same frames
    (`daemon/internal/scenariogolden`). `tree/` is what the scenario's vendor
    writes on disk, which the sidecar converts
    (`agent-shim/claude/shim-sidecar/mockgoldens_test.go`). Each is a
    byte-exact comparison, so a scenario covered by its halves reads
    `covered`.
  - The `Seam` column is the golden's `meta.json` seam: the family of
    scenarios whose halves meet over one cross-system path.
    `tests/e2e/kit/scans/seamfamilies_test.go` declares every family and what joins
    its halves. A family that crosses a real process boundary has at least
    one e2e step that says `Seam: <family>` in its doc comment. A family whose
    facts reach no projection (`feed.json` is the root feed alone, never the
    footer, the topbar or a fault) pins the tests that hold each side of it.
    Every other family is joined by its golden, which is the very file both
    systems read. The check fails a golden missing a part, an undeclared
    family, a crossing family with no step, a pin whose test does not exist,
    and a `Seam:` line naming no crossing family.
  - Section (d) below and the reconciliation sections at the end are
    hand-written context and are not derived; section (e), dead triggers, IS
    enforced.

## (a) Full matrix

| Scenario | Grounded? | Go e2e | Webapp layer | Shim half | Daemon half | Seam | Strongest assertion | Verdict |
|---|---|---|---|---|---|---|---|---|
| `!api-400` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-401` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-403` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-404` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-413` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-429` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-500` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-529` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-billing` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-max-output` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-oauth-org` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!api-unmodeled` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!artifact-list` | declared-only | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!artifact-publish` | declared-only | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!ask-free` | grounded | — | — | ✓ | ✓ | answer-path | Both halves are pinned by its goldens (frames.json, feed.json); the `answer-path` seam is wired by TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing. | covered |
| `!ask-multi` | grounded | — | — | ✓ | ✓ | answer-path | Both halves are pinned by its goldens (frames.json, feed.json); the `answer-path` seam is wired by TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing. | covered |
| `!ask-single` | grounded | — | perf.layer.test.ts, restart-handover.layer.test.ts | ✓ | ✓ | answer-path | Web: restart-handover.layer clicks an option on the open card, and asserts the same row's open batch gone, its new [data-state], the pick's words on the card, and the vendor's closing words, which it says only once answered (TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing). | covered |
| `!ask-unanswered` | grounded | — | — | ✓ | ✓ | answer-path | Both halves are pinned by its goldens (frames.json, feed.json); the `answer-path` seam is wired by TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing. | covered |
| `!away-summary` | ungrounded | — | — | ✓ | ✓ | two-plane-episode | Both halves are pinned by its goldens (frames.json, feed.json); the `two-plane-episode` seam is wired by TestTurns/SkillInvocation. | covered |
| `!bash` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!bash-detach` | grounded | detachedbash_e2e_test.go | — | ✓ | ✓ | shell-spool | Go: TestSubagents/BashDetachedStartAndComplete asserts Exit.Code==0, live growth, spool text. | covered |
| `!bash-detach-fail` | ungrounded | — | — | ✓ | ✓ | shell-spool | Both halves are pinned by its goldens (frames.json, feed.json); the `shell-spool` seam is wired by TestSubagents/BashDetachedStartAndComplete. | covered |
| `!bash-detach-live` | ungrounded | — | — | ✓ | ✓ | shell-spool | Both halves are pinned by its goldens (frames.json, feed.json); the `shell-spool` seam is wired by TestSubagents/BashDetachedStartAndComplete. | covered |
| `!bash-detach-poll` | ungrounded | — | — | ✓ | ✓ | shell-spool | Both halves are pinned by its goldens (frames.json, feed.json); the `shell-spool` seam is wired by TestSubagents/BashDetachedStartAndComplete. | covered |
| `!bash-fail` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!bash-hold` | ungrounded | deploy_e2e_test.go | — | — | — | — | Go: TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing holds a foreground Bash turn open across a deploy and asserts the successor takes the turn over and ends nothing. | covered |
| `!bash-image` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!bash-rereported` | TODO | — | — | — | — | — | No counted e2e layer drives this scenario. | uncovered |
| `!bash-spill` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!bash-timeout` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!cancel-all` | grounded | — | — | ✓ | ✓ | fan-cancel | Both halves are pinned by its goldens (frames.json, feed.json); the `fan-cancel` seam is held on each side by the tests seamFamilies pins. | covered |
| `!chess-board` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario, and its halves are not both pinned and joined. | uncovered |
| `!cold-seed` | ungrounded | coldgate_e2e_test.go | — | ✓ | ✓ | cold-gate | Go: TestDaemonLifecycle/ColdGate asserts the gate's exact ContextTokens and model name, the seeded conversation drawn while the gate stands, and the Clear arm resolved. | covered |
| `!compact` | grounded | — | — | ✓ | ✓ | compaction | Both halves are pinned by its goldens (frames.json, feed.json); the `compaction` seam crosses no process the goldens leave out. | covered |
| `!compact-auto` | ungrounded | — | — | ✓ | ✓ | compaction | Both halves are pinned by its goldens (frames.json, feed.json); the `compaction` seam crosses no process the goldens leave out. | covered |
| `!compact-failed` | ungrounded | — | — | ✓ | ✓ | compaction | Both halves are pinned by its goldens (frames.json, feed.json); the `compaction` seam crosses no process the goldens leave out. | covered |
| `!context-tip` | ungrounded | — | — | ✓ | ✓ | two-plane-episode | Both halves are pinned by its goldens (frames.json, feed.json); the `two-plane-episode` seam is wired by TestTurns/SkillInvocation. | covered |
| `!context-usage-drift` | grounded | — | — | ✓ | ✓ | session-footer | Both halves are pinned by its goldens (frames.json, feed.json); the `session-footer` seam is held on each side by the tests seamFamilies pins. | covered |
| `!context-window` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!cron` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!cron-create` | grounded | — | — | — | — | — | No counted e2e layer drives this scenario, and its halves are not both pinned and joined. | uncovered |
| `!edit` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!fail-aborted-tools` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-blocking-limit` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-budget` | grounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-continuation-prevented` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-execution` | declared-only | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-hook-stopped` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-image` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-malformed-tool-use` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `e2e-fail-this-turn` (marker) | ungrounded | — | — | — | — | — | Retired from e2e (section (f)); both halves are proven at the integration tier by `-vitest agent-shim/claude/shim/test/fake/registry.test.ts=selection selects the failing turn from a marker buried in prose`, `-go daemon/internal/merge=TestPrePromptFailureFailsTheRun`, `-go daemon/internal/merge=TestAFailedPromptHooksTabSettlesFailed`. | covered |
| `!fail-max-turns` | grounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-model` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-prompt-too-long` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-rapid-refill` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-stop-hook` | declared-only | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-structured-output` | declared-only | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-tool-deferred` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-tool-deferred-unavailable` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fail-turn-setup` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!fast-cooldown` | ungrounded | — | — | ✓ | ✓ | session-footer | Both halves are pinned by its goldens (frames.json, feed.json); the `session-footer` seam is held on each side by the tests seamFamilies pins. | covered |
| `!fast-off` | ungrounded | — | — | ✓ | ✓ | session-footer | Both halves are pinned by its goldens (frames.json, feed.json); the `session-footer` seam is held on each side by the tests seamFamilies pins. | covered |
| `!fast-on` | grounded | — | — | ✓ | ✓ | session-footer | Both halves are pinned by its goldens (frames.json, feed.json); the `session-footer` seam is held on each side by the tests seamFamilies pins. | covered |
| `!fault-converter` | ungrounded | — | — | ✓ | ✓ | shim-diagnostics | Both halves are pinned by its goldens (frames.json, feed.json); the `shim-diagnostics` seam is held on each side by the tests seamFamilies pins. | covered |
| `!fault-recover` | ungrounded | — | — | ✓ | ✓ | shim-diagnostics | Both halves are pinned by its goldens (frames.json, feed.json); the `shim-diagnostics` seam is held on each side by the tests seamFamilies pins. | covered |
| `!findings` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!glob` | declared-only | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!grep-content` | declared-only | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!grep-count` | declared-only | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!grep-files` | declared-only | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!hold` | grounded | — | perf.layer.test.ts | ✓ | ✓ | interrupt-live-tool | Both halves are pinned by its goldens (frames.json, feed.json). Web: perf.layer, a measurement under the perf tag alone, clicks the footer's interrupt over the held turn and awaits the footer arm the frame carries. | covered |
| `!hook-blocked` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!hook-cancelled` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!hook-failed` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!hook-success` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!ide-diagnostics` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!ide-diagnostics-write` | grounded | — | — | — | — | — | Retired from e2e (section (f)); its shim half is proven at the integration tier and its daemon half by a unit test: `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=the vendor's diagnostics report after a Write arrives as AgentWrite.diagnostics on the write call's own activity, after its settled success`, `-go daemon/internal/resolve/feed=TestDiagnosticsAmendTheSettledCardTheyFollow`. | covered |
| `!interrupt` | grounded | — | — | ✓ | ✓ | interrupt-live-tool | Both halves are pinned by its goldens (frames.json, feed.json); the `interrupt-live-tool` seam is wired by TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing. | covered |
| `!keepalive` | ungrounded | — | — | ✓ | ✓ | keepalive-marker | Both halves are pinned by its goldens (frames.json, feed.json); the `keepalive-marker` seam is held on each side by the tests seamFamilies pins. | covered |
| `!max-tokens` | grounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!mcp-all` | grounded | — | — | ✓ | ✓ | session-footer | Both halves are pinned by its goldens (frames.json, feed.json); the `session-footer` seam is held on each side by the tests seamFamilies pins. | covered |
| `!mcp-healthy` | ungrounded | — | — | ✓ | ✓ | session-footer | Both halves are pinned by its goldens (frames.json, feed.json); the `session-footer` seam is held on each side by the tests seamFamilies pins. | covered |
| `!mcp-tool` | grounded | — | — | — | — | — | No counted e2e layer drives this scenario, and its halves are not both pinned and joined. | uncovered |
| `!md` | ungrounded | — | — | ✓ | ✓ | prompt-round-trip | Both halves are pinned by its goldens (frames.json, feed.json); the `prompt-round-trip` seam is wired by TestSubagents/BashDetachedStartAndComplete. | covered |
| `!memory` | declared-only | — | — | ✓ | ✓ | two-plane-episode | Both halves are pinned by its goldens (frames.json, feed.json); the `two-plane-episode` seam is wired by TestTurns/SkillInvocation. | covered |
| `!model-fallback` | grounded | — | — | ✓ | ✓ | session-footer | Both halves are pinned by its goldens (frames.json, feed.json); the `session-footer` seam is held on each side by the tests seamFamilies pins. | covered |
| `!monitor-deadline` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!monitor-persistent` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `<!--zettel:network-resume-->` (marker) | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario; the shim's own network-resume prompt selects it, and the shim integration suite drives it end to end (test/integration/detached.test.ts). | uncovered |
| `!perm-allow-once` | grounded | — | restart-handover.layer.test.ts | ✓ | ✓ | answer-path | Web: restart-handover.layer clicks the open card's allow-once button, and asserts the same row's [data-permission-verdict] allowedOnce, its buttons gone, and the vendor's words after the gated command ran (TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing). | covered |
| `!perm-allow-standing` | grounded | — | — | ✓ | ✓ | answer-path | Both halves are pinned by its goldens (frames.json, feed.json); the `answer-path` seam is wired by TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing. | covered |
| `!perm-allow-standing-mode` | grounded | — | — | ✓ | ✓ | answer-path | Both halves are pinned by its goldens (frames.json, feed.json); the `answer-path` seam is wired by TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing. | covered |
| `!perm-answered-remotely` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario, and its halves are not both pinned and joined. | uncovered |
| `!perm-deny-policy` | grounded | — | — | ✓ | ✓ | answer-path | Both halves are pinned by its goldens (frames.json, feed.json); the `answer-path` seam is wired by TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing. | covered |
| `!perm-deny-user` | grounded | — | — | ✓ | ✓ | answer-path | Both halves are pinned by its goldens (frames.json, feed.json); the `answer-path` seam is wired by TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing. | covered |
| `!perm-hold` | grounded | daemonstop_e2e_test.go | — | — | — | — | Go: TestDaemonLifecycle/HostRequestedStopLeavesNoProcessBehind parks the workspace on this ask nobody answers and asserts the host's stop leaves no process of the world running. The open card's buttons are pinned in webapp/test/feed/asks/permission.test.ts. Emacs: the attention marker and its blink schedule are pinned in ERT (test-integration-roster.el, test-status.el). | covered |
| `!perm-no-standing` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario. | uncovered |
| `!perm-remote-interrupt` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario, and its halves are not both pinned and joined. | uncovered |
| `!perm-undecidable` | ungrounded | — | — | ✓ | ✓ | answer-path | Both halves are pinned by its goldens (frames.json, feed.json); the `answer-path` seam is wired by TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing. | covered |
| `!plan` | grounded | — | — | ✓ | ✓ | two-plane-episode | Both halves are pinned by its goldens (frames.json, feed.json); the `two-plane-episode` seam is wired by TestTurns/SkillInvocation. | covered |
| `!push-config-off` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!push-no-transport` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!push-sent` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!push-user-present` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!query-eof` | ungrounded | — | — | ✓ | ✓ | query-death | Both halves are pinned by its goldens (frames.json, feed.json); the `query-death` seam crosses no process the goldens leave out. | covered |
| `!query-eof-mid-ask` | ungrounded | — | — | — | — | — | Retired from e2e (section (f)); its shim half is proven at the integration tier and its daemon half by a unit test: `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=a query that dies with a permission ask open opens the ask, then settles it abandoned before the turn ends`, `-go daemon/internal/resolve/feed=TestAnAskADyingQuerySettledStaysOneDeniedCardBesideTheTerminal`. | covered |
| `!query-fail` | ungrounded | — | — | ✓ | ✓ | query-death | Both halves are pinned by its goldens (frames.json, feed.json); the `query-death` seam crosses no process the goldens leave out. | covered |
| `!queue-vendor-turn` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario, its halves are not both pinned and joined, and no retired step's replacements prove both. | uncovered |
| `!rate-limit` | ungrounded | — | — | ✓ | ✓ | session-footer | Both halves are pinned by its goldens (frames.json, feed.json); the `session-footer` seam is held on each side by the tests seamFamilies pins. | covered |
| `!rate-limit-five-hour` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario. | uncovered |
| `!rate-limit-seven-day` | ungrounded | — | — | ✓ | ✓ | session-footer | Both halves are pinned by its goldens (frames.json, feed.json); the `session-footer` seam is held on each side by the tests seamFamilies pins. | covered |
| `!read` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!read-head` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!read-image` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!read-range` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!read-truncated` | ungrounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!refusal-fallback` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!refusal-no-fallback` | ungrounded | — | — | ✓ | ✓ | turn-failure | Both halves are pinned by its goldens (frames.json, feed.json); the `turn-failure` seam crosses no process the goldens leave out. | covered |
| `!remote-interrupt` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario, and its halves are not both pinned and joined. | uncovered |
| `!remote-prompt` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario, and its halves are not both pinned and joined. | uncovered |
| `!residue` | ungrounded | — | — | ✓ | ✓ | two-plane-episode | Both halves are pinned by its goldens (frames.json, feed.json); the `two-plane-episode` seam is wired by TestTurns/SkillInvocation. | covered |
| `!rotate` | grounded | — | — | ✓ | ✓ | clear-rotation | Both halves are pinned by its goldens (frames.json, feed.json); the `clear-rotation` seam is wired by TestDaemonLifecycle/ColdGate. | covered |
| `!send-message` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!send-message-refused` | ungrounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!send-message-resumed` | ungrounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!skill` | grounded | skills_e2e_test.go | — | ✓ | ✓ | skill | Go: TestTurns/SkillInvocation asserts exact byte-for-byte Document.Markdown match. | covered |
| `!skill-fail` | ungrounded | — | — | ✓ | ✓ | skill | Both halves are pinned by its goldens (frames.json, feed.json); the `skill` seam is wired by TestTurns/SkillInvocation. | covered |
| `!skills-injected` | declared-only | — | — | ✓ | ✓ | two-plane-episode | Both halves are pinned by its goldens (frames.json, feed.json); the `two-plane-episode` seam is wired by TestTurns/SkillInvocation. | covered |
| `!slash` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!slash-shape-a` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario. | uncovered |
| `!slash-shape-a-unnamed` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario, and its halves are not both pinned and joined. | uncovered |
| `!stop-on-rewind` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario, its halves are not both pinned and joined, and no retired step's replacements prove both. | uncovered |
| `!subagent` | grounded | — | — | ✓ | ✓ | subagent-frames | Both halves are pinned by its goldens (frames.json, feed.json); the `subagent-frames` seam crosses no process the goldens leave out. | covered |
| `!subagent-detached` | grounded | — | — | ✓ | ✓ | subagent-file | Both halves are pinned by its goldens (frames.json, feed.json); the `subagent-file` seam crosses no process the goldens leave out. | covered |
| `!subagent-detached-hold` | ungrounded | — | — | — | — | — | Retired from e2e (section (f)); both halves are proven at the integration tier by `-vitest agent-shim/claude/shim/test/integration/turn.test.ts=KillTurn unforced, it interrupts a turn beside its own live background agent and the agent runs on`, `-go daemon/internal/promptqueue=TestInterjectKillsTheRunningTurnUnforced`. | covered |
| `!subagent-detached-live` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario, and its halves are not both pinned and joined. | uncovered |
| `!subagent-detached-utterance` | grounded-in-shape | — | — | — | — | — | Retired from e2e (section (f)); both halves are proven at the integration tier by `-vitest agent-shim/claude/shim/test/integration/detached.test.ts=reconciliation at session start a subagent the replaced CLI process ran is closed at revival, never re-adopted`, `-go daemon/internal/resolve/feed=TestSubagentFailureOutcomeCarriesEachLostArm`. | covered |
| `!subagent-failed` | ungrounded | — | — | ✓ | ✓ | subagent-file | Both halves are pinned by its goldens (frames.json, feed.json); the `subagent-file` seam crosses no process the goldens leave out. | covered |
| `!subagent-interleaved` | grounded-in-shape | — | — | ✓ | ✓ | subagent-frames | Both halves are pinned by its goldens (frames.json, feed.json); the `subagent-frames` seam crosses no process the goldens leave out. | covered |
| `!subagent-network-failed` | grounded | — | — | — | — | — | No counted e2e layer drives this scenario; the shim integration suite drives it (test/integration/detached.test.ts). Grounded in the 2026-09-27 outage's production records, not a capture. | uncovered |
| `!subagent-resumed` | ungrounded | — | — | — | — | — | No counted e2e layer drives this scenario; the shim integration suite drives it across a shim restart (test/integration/detached.test.ts). | uncovered |
| `!task-change` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!task-create` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!task-reject` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!tokens-reminder` | ungrounded | — | — | ✓ | ✓ | two-plane-episode | Both halves are pinned by its goldens (frames.json, feed.json); the `two-plane-episode` seam is wired by TestTurns/SkillInvocation. | covered |
| `!unmodeled` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!usage-historical` | ungrounded | — | — | ✓ | ✓ | subagent-file | Both halves are pinned by its goldens (frames.json, feed.json); the `subagent-file` seam crosses no process the goldens leave out. | covered |
| `!vendor-backgrounded` | grounded | — | — | ✓ | ✓ | shell-spool | Both halves are pinned by its goldens (frames.json, feed.json); the `shell-spool` seam is wired by TestSubagents/BashDetachedStartAndComplete. | covered |
| `!wakeup-schedule` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!wakeup-stop` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!web-fetch` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!web-fetch-redirect` | ungrounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!web-search` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!worktree-keep` | declared-only | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!worktree-remove` | declared-only | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!write-create` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |
| `!write-update` | grounded | — | — | ✓ | ✓ | stream-tool-card | Both halves are pinned by its goldens (frames.json, feed.json); the `stream-tool-card` seam crosses no process the goldens leave out. | covered |

## (b) Counts

DERIVED FROM TABLE (a) ABOVE, by counting its verdict and layer columns.
`TestScenarioMatrixMatchesReality` recomputes every figure here and fails on
a disagreement, so these are not hand tallies (they were, and they were
wrong: the by-layer lines once read 33 and 5 where the table's columns held
32 and 3).

- Shim half pinned: 132 scenarios
- Daemon half pinned: 132 scenarios
- Seam families: 18, each joined as seamfamilies_test.go declares
- Covered (at least one STRONG, specific-shape assertion in a counted layer, or both halves pinned and joined, or a retired step's replacements proving both): **139**
- Weak (a counted layer drives the scenario but only asserts turn-completion or a non-specific field, never a named arm/shape): **0**
- Uncovered (no counted layer drives the scenario, its halves are not both pinned and joined, and no retired step's replacements prove both): **18**
- Total canonical scenarios: 157

By layer, scenarios with at least one hit:
- Go e2e: 5 scenarios referenced across 5 files
- Webapp layer: 3 scenarios referenced across 2 files

## (c) Uncovered and weak scenarios

DERIVED FROM TABLE (a)'s verdict column. This section used to be
hand-written prose grouped by priority area, and it lagged (a) badly enough
that the two disagreed about whether a scenario was covered at all — one
scenario was present in (a) and absent here. The area grouping is gone
because it was the thing that drifted; the judgment that produced it lives in
each row's `Strongest assertion` cell, which is where a reader can act on it.

### Uncovered — no counted e2e layer drives these at all

<!-- BEGIN DERIVED: uncovered -->

- `!bash-rereported`
- `!chess-board`
- `!cron-create`
- `!mcp-tool`
- `!perm-answered-remotely`
- `!perm-no-standing`
- `!perm-remote-interrupt`
- `!queue-vendor-turn`
- `!rate-limit-five-hour`
- `!remote-interrupt`
- `!remote-prompt`
- `!slash-shape-a-unnamed`
- `!slash-shape-a`
- `!stop-on-rewind`
- `!subagent-detached-live`
- `!subagent-network-failed`
- `!subagent-resumed`
- `<!--zettel:network-resume-->` (marker)

<!-- END DERIVED: uncovered -->

### Weak — a counted layer drives these, but the assertion is not specific

A weak verdict is a HUMAN reading of the test, so this list is only as good
as the `Strongest assertion` cells behind it; the check verifies that each
scenario named here really is driven, not that the reading is right.

<!-- BEGIN DERIVED: weak -->

_None._

<!-- END DERIVED: weak -->

## (d) Ungrounded fakes (no real capture backs them)

Reproduced from `agent-shim/claude/shim/AGENTS.md` and
`testdata/captures/MANIFEST.md`; "what a real capture would need" is this
report's own inference from each scenario's declared shape, not a landed
plan.

| Scenario | Why ungrounded | What a real capture would need |
|---|---|---|
| `!api-*` (all 12) | The capture harness quarantines API errors — a failed run is never a golden. | A capture run that deliberately provokes each HTTP status (429/529/401/403/400/413/404/500/402/403-oauth/null/418) from the real API, or an explicit exception to the "no failed runs" capture rule. |
| `!refusal-fallback` / `!refusal-no-fallback` | Declared-only; model refusals are not reproducible on demand. | A capture run whose prompt reliably triggers a real model refusal, with and without a configured fallback model. |
| `!context-window` | Declared-only. | A capture run whose prompt is long enough to hit `prompt_too_long` for real. |
| `!query-eof` / `!query-eof-mid-ask` / `!query-fail` | Producer-side failures — the vendor process dying is not a scenario a capture can record (there is no vendor output to capture). | Not captureable by definition; would need a fault-injection layer at the shim's spawn boundary instead of a vendor recording. |
| `!fault-converter` / `!fault-recover` | Same — a malformed vendor message is a fabricated defect, not an observed one. | Not captureable; the malformed shape is inherently synthetic (missing a required field the real vendor never omits). |
| `!cold-seed` | The cold-context condition is tripped on a LATER resume, which no single capture run spans. | Two linked captures: an initial run, then a resume captured ≥2 hours later against the same session. |
| `!compact-auto` / `!compact-failed` | `!compact` itself is now grounded (re-captured 2026-09-03), but no capture exists with `trigger:"auto"` or with a failed compaction. | An auto-triggered compaction capture (context filled past the auto threshold without `/compact`), and a capture where `/compact` itself errors. |
| `!bash-detach-poll` | `TaskOutput` is a declared vendor tool but no capture ever calls it — every recorded backgrounded run was checked by re-reading its spool. | A capture run where the model explicitly calls `TaskOutput` to poll a backgrounded task instead of re-reading the spool. |
| `!usage-historical` | No capture carries a FILE-plane-only historical usage record attributed to a nested (spawnDepth 2) subagent. | A capture with a nested subagent whose usage record arrives file-plane-only, with no paired stream-plane `message_start`. |
| `!subagent-detached-live` | No capture leaves a subagent live post-turn with a gated ask raised under it. | A capture where a detached subagent is still running when the turn ends, and itself raises a `canUseTool` ask before the capture stops. |
| `!subagent-detached-utterance` | Grounded in shape only (reuses `subagent-detached`'s launch machinery); the utterance's own placement is invented. | A capture where a detached subagent's only post-turn activity is one ordinary sidechain text line with no completion. |
| `!subagent-failed` | Declared-only; no capture has a subagent end in failure. | A capture run where a launched subagent errors out rather than completing. |
| `!slash-shape-a` / `!slash-shape-a-unnamed` | Invented; built from `machinery_e2e_test.go`'s own hand-fabricated constants, not a capture. | A capture of the CLI's own raw slash-command bookkeeping record (distinct from `!slash`'s vendor-answered case), named and unnamed. |
| `!perm-no-standing` | No capture has an ask with zero `suggestions`. | A capture where a gated call's ask offers no standing-rule suggestions at all. |
| `!perm-undecidable` | KNOWN-OPEN: the similarly-named `permission-undecidable-parked` capture actually grounds `!perm-hold`, not this scenario; `sdk.d.ts` declares no classifier-vs-policy discriminator. | A capture (or an `sdk.d.ts` update) that distinguishes a classifier's "no verdict reached" from an ordinary policy deny. |
| `!rate-limit` / `!rate-limit-five-hour` / `!rate-limit-seven-day` | No capture carries a `rate_limit_event` record at all. | A capture run made while the account is actually near/over a rate-limit window. |
| `!read-truncated` | No capture hits the token cap on a `Read` call. | A capture reading a file large enough to trip the `Read` tool's own per-call token ceiling. |
| `!web-fetch-redirect` | No capture receives a 302 from `WebFetch`. | A capture fetching a URL that actually redirects. |
| `!usage-opus-absent` / `!usage-sampling-failure` / `!usage-service-unavailable` / `!usage-utilization-unavailable` / `!usage-window-unavailable` | No capture reproduces any of the five account-usage negative/absent shapes (only the `available`/`full` shape is captured). | Captures taken under each specific account-usage degraded condition (opus window absent from the plan, backend sampling failure, service outage, utilization unavailable, window unavailable). |
| `!away-summary` | No capture carries this record. | A capture of a session resumed after enough elapsed time that the vendor emits its own away-summary recap. |
| `!context-tip` | The one real `context_tip` capture record is a generic CLI tip, not tied to a dedicated capture directory for this scenario. | A capture explicitly isolating the `context_tip` attachment's appearance conditions. |
| `!tokens-reminder` | The one real `total_tokens_reminder` capture (from `artifact-publish-and-list`) is incidental, not a dedicated capture. | A capture dedicated to reproducing the `total_tokens_reminder` attachment on demand. |
| `!residue` | No dedicated capture; the two residue attachments are authored from corpus fixtures. | A capture whose stream happens to carry `deferred_tools_delta`/`agent_listing_delta` attachments. |
| `!keepalive` | No dedicated capture; the keep-alive marker is the shim's own convention, not a vendor shape. | Not really captureable — the marker is added by the shim, not the vendor; grounding would mean confirming the vendor never strips or alters it, via any ordinary capture. |
| `!md` | No capture; the markdown showcase text is authored, not observed. | Not meaningfully captureable — it's a fixed demo string, not a vendor behavior. |
| `!mcp-healthy` | No capture narrows `mcpServerStatus()` to a single connected server (only the five-server `!mcp-all` catalog is captured). | A capture run with exactly one configured, healthy MCP server. |
| `!fast-off` / `!fast-cooldown` | No capture for these two fast-mode states (only `!fast-on`'s `fast-mode` capture exists). | Captures taken with fast mode explicitly disabled by preference, and with it in cooldown from extra-usage exhaustion. |
| `!glob` / `!grep-content` / `!grep-files` / `!grep-count` | The model chose `Bash` instead of the typed tool in the recorded runs; a capture exists but never calls the typed tool. | A capture where the model is steered (or simply happens) to call `Glob`/`Grep` directly instead of shelling out. |
| `!artifact-publish` / `!artifact-list` | Same model-choice gap: the source capture (`artifact-publish-and-list`) exists but the model never called the typed `Artifact` tool for either act. | A capture where the model calls `Artifact` publish/list directly rather than Bash/Skill. |
| `!wakeup-schedule` / `!wakeup-stop` | Same model-choice gap: captured via Skill/Bash in the source run. | A capture where the model calls `ScheduleWakeup` directly. |
| `!worktree-keep` / `!worktree-remove` | Same model-choice gap. | A capture where the model calls `EnterWorktree`/`ExitWorktree` directly rather than Skill/Bash. |
| `!memory` / `!skills-injected` | Same model-choice/typed-arm gap — the captured run never surfaced the typed `contextInjected` arm. | A capture where the injected-memory/injected-skills record is the one actually asserted, not inferred. |
| `!send-message-resumed` / `!send-message-refused` | No capture addresses a subagent (resume or refusal case). | Captures of a `SendMessage` call landing on an idle (resume) and a user-stopped (refusal) recipient. |
| `!fail-execution` / `!fail-stop-hook` / `!fail-structured-output` | DECLARED-ONLY: each has a same-named capture, but that capture ended on a DIFFERENT terminal than the one the scenario declares (`success.interrupted`/`success.completed`/`success.completed` respectively, not the failure terminal). | A re-capture of each run engineered to actually reach its intended failure terminal, the same way `compaction-directed` was re-captured to actually compact. |
| `e2e-fail-this-turn` (marker) | Producer-side failure marker; no capture reaches it by construction. | Not captureable — it's a synthetic gate for the daemon's merge-pipeline test, not a vendor shape. |
| `!remote-prompt` / `!remote-interrupt` / `!perm-answered-remotely` / `!perm-remote-interrupt` | Modeled from the SDK's minified code. The 2026-10-31 spike watched each behavior on a live Remote Control bridge but recorded no capture. | A capture run against a live Remote Control bridge while a phone sends a prompt, answers an ask, and presses stop. |

## (e) Dead triggers

NOW ENFORCED, not surveyed. `TestScenarioMatrixMatchesReality` fails on any
scenario-shaped `!name` literal, in either counted layer, that the
mocked vendor does not register — a prompt that reads like a scenario
selection but silently drives plain prose instead. A literal is
scenario-shaped when its first token is lower-case letters, digits and
hyphens, so a `t.Fatalf` format opening `!%s` is not mistaken for one.

The check found and closed exactly one: `rosterarm_e2e_test.go` submitted
`"!hello"` where it wanted the ordinary default turn. It now submits plain
prose with no `!`, which reaches the same scenario without reading like a
selection that has gone stale.

One token LOOKS dead and is not:

- `!prose-streamed` is a registered golden-name ALIAS of the default prose
  scenario, so it resolves. The check reads `registry.ts`'s `ALIASES` for
  exactly this reason, and since it resolves to the default it contributes no
  matrix row.

## (f) Steps retired to an integration tier

An e2e step whose assertion one system proves alone is retired into that
system's own tests. Once it is gone no e2e test drives its scenario,
so each such step is pinned here: the scenario it drove, and its replacement
tests in the runner's own selection syntax (`-go DIR=TestName`,
`-vitest FILE=suite test`, relative to the Zettel module). The check
(`tests/e2e/kit/scans/retired_test.go`) fails a pin naming a test that does not
exist, a step that is still live, or a row that does not prove both halves
(one replacement in the shim's tier, one in the daemon's). A row that passes
counts its scenario covered (owner ruling, 2026-11-13).

| Retired step | Scenario | Replacement tests |
|---|---|---|
| `TestFaults/QueryEofMidAskDeniesTheOpenAsk` | `!query-eof-mid-ask` | `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=a query that dies with a permission ask open opens the ask, then settles it abandoned before the turn ends`, `-go daemon/internal/resolve/feed=TestAnAskADyingQuerySettledStaysOneDeniedCardBesideTheTerminal` |
| `TestFaults/HookBlocked` | `!hook-blocked` | `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=a blocking PostToolUse hook around an Edit announces its firing and then states the refusal on the same activity`, `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=a blocking PostToolUse hook around an Edit settles the gated Edit as a failure while the turn still concludes`, `-go daemon/internal/resolve/feed=TestABlockingHookDrawsItsOwnStatedReason` |
| `TestFaults/HookFailed` | `!hook-failed` | `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=a failing SessionStart hook states a non-blocking error carrying its exit code and its stderr`, `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=a failing SessionStart hook blocks nothing: the turn concludes`, `-go daemon/internal/resolve/feed=TestAFailingHookDrawsItsExitChipAndCappedOutput` |
| `TestTurns/IdeDiagnosticsAfterWrite` | `!ide-diagnostics-write` | `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=the vendor's diagnostics report after a Write arrives as AgentWrite.diagnostics on the write call's own activity, after its settled success`, `-go daemon/internal/resolve/feed=TestDiagnosticsAmendTheSettledCardTheyFollow` |
| `TestLanding/FailMarkerFailsAPreDeployHooksDeploy` | `e2e-fail-this-turn` (marker) | `-vitest agent-shim/claude/shim/test/fake/registry.test.ts=selection selects the failing turn from a marker buried in prose`, `-go daemon/internal/merge=TestPrePromptFailureFailsTheRun`, `-go daemon/internal/merge=TestAFailedPromptHooksTabSettlesFailed` |
| `TestSubagents/SubagentDetachedSurvivesAnInterjection` | `!subagent-detached-hold` | `-vitest agent-shim/claude/shim/test/integration/turn.test.ts=KillTurn unforced, it interrupts a turn beside its own live background agent and the agent runs on`, `-go daemon/internal/promptqueue=TestInterjectKillsTheRunningTurnUnforced` |
| `TestSubagents/ADetachedSubagentWhoseProcessDiedIsNotLiveAfterAColdBoot` | `!subagent-detached-utterance` | `-vitest agent-shim/claude/shim/test/integration/detached.test.ts=reconciliation at session start a subagent the replaced CLI process ran is closed at revival, never re-adopted`, `-go daemon/internal/resolve/feed=TestSubagentFailureOutcomeCarriesEachLostArm` |

## (g) Steps retired to one system's tier

A step whose replacements sit in one system's tier proves one half, so it
counts nothing covered: its scenario's verdict comes from table (a)'s other
columns. It is pinned here all the same, in section (f)'s form, so a
renamed or deleted replacement fails the check
(`tests/e2e/kit/scans/retired_test.go`, `checkOneTier`) instead of going
unnoticed. A row whose pins prove both halves belongs in section (f). A
retired step that drove no scenario of the mocked vendor (a merge's
handback, a footer line's wording, a refused vendor start under the default
prose) has no row in either section; its replacement is named in the commit
that retired it.

| Retired step | Scenario | Replacement tests |
|---|---|---|
| `TestTurns/ContextUsage` | `!context-usage-drift` | `-go daemon/internal/server=TestPanelsAnswersTheContextPanel`, `-go daemon/internal/prompthandler=TestSubmitAnswersAPanelCommandInline`, `-go daemon/internal/resolve/topbar=TestTheHeaderMovesWithTheNextPushedUsage` |
| `TestTurns/McpToolCall` | `!mcp-tool` | `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=an MCP server's tool call is an AgentMcpToolCall that starts and settles with the tool's name and its returned text`, `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=an MCP server's tool call is never an unmodeled activity` |
| `TestTurns/CronCreateSetsTheFootersCronsChip` | `!cron-create` | `-go daemon/internal/resolve/footer=TestACreatedJobJoinsTheSetAndOutlivesItsTurn` |
| `TestTurns/SlashShapeAUnnamed` | `!slash-shape-a-unnamed` | `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=a withheld-unnamed slash-command record puts nothing of the record on the stream: the turn's prose and its terminal are all it carries`, `-vitest agent-shim/claude/shim/test/integration/scenario-frames.test.ts=a withheld-unnamed slash-command record lands in the vendor's own transcript as a user record naming no command` |
| `TestTurns/ChessBoard` | `!chess-board` | `-go daemon/integration=TestABoardCallOnADaemonWithNoCheckoutDrawsTheBoardUnavailable` |
| `TestTurns/AnOpenQuestionIsNamedAndGreenOnTheStripAndTheRail` | `!ask-single` | `-go daemon/internal/resolve/footer=TestAGateDuringARunningTurnIsNamedForTheGate`, `-go daemon/internal/resolve/sidebar=TestAnOpenQuestionDrawsTheRowQuestion`, `-go daemon/internal/resolve/feed=TestTheAnsweredCardCarriesTheChoicesInTheBatchsOrder` |
| `TestFaults/UnknownAgentOnUpdateAgent` | `!subagent-detached-live` | `-go daemon/internal/workspace=TestAnAnswerTheShimRefusesUnknownAgentKeepsTheShimsArmAndTheCard`, `-go daemon/internal/server=TestAnswerPermissionAnswersAShimUnknownAgentAsUnlanded` |
| `TestFaults/BubbleRefusedAgentBusy` | `!subagent-detached-utterance` | `-go daemon/internal/workspace=TestSenderPromptAgentCarriesTheShimsRefusal`, `-go daemon/internal/server=TestSubmitPromptAnswersABubbleRefusalWithTheShimsWords` |
| `TestFaults/BubbleRefusedNotDeliverable` | `!subagent` | `-go daemon/internal/workspace=TestSenderPromptAgentCarriesTheShimsRefusal`, `-go daemon/internal/server=TestBubbleRefusedFoldsNotDeliverable` |
| `TestKeepAlive/KeepAliveAnswerAfterVendorTurnNeverServed` | `!queue-vendor-turn` | `-vitest agent-shim/claude/shim/test/integration/turn.test.ts=keep-alives a keep-alive stores nothing when the vendor runs a turn of its own first`, `-vitest agent-shim/claude/shim/test/integration/turn.test.ts=keep-alives the vendor's own turn ahead of a keep-alive is still served` |
| `TestKeepAlive/StopReplayedByEveryRewindNeverLoops` | `!stop-on-rewind` | `-vitest agent-shim/claude/shim/test/integration/turn.test.ts=keep-alives a stop every rewind replays never loops: each rewind resumes at the same real anchor`, `-vitest agent-shim/claude/shim/test/integration/turn.test.ts=keep-alives a stop every rewind replays stores no turn` |

## Sidecar mock-scenario reconciliation (context only — not counted coverage)

The sidecar's own table (then
`agent-shim/claude/shim-sidecar/integration/mock_scenarios_test.go`,
`mockScenarios`, 133 rows; now `shim-sidecar/mockgoldens_test.go`,
`goldenScenarios`, one row per distinct on-disk shape over the shim's
`tests/testdata/scenario-goldens`) is drawn from the SAME registry and is explicitly
documented as restating AGENTS.md's table as data. Reconciling its 133
prompts against the registry's 147 named scenarios:

- **16 registered scenarios have no sidecar mock-table row**: `!bash-detach-poll`,
  `!bash-hold`, `!context-budget-warning`, `!context-tip`, `!perm-allow-standing-mode`,
  `!perm-hold`, `!perm-no-standing`, `!query-eof-mid-ask`, `!rate-limit-five-hour`,
  `!rate-limit-seven-day`, `!slash-shape-a`, `!slash-shape-a-unnamed`,
  `!subagent-detached-live`, `!subagent-detached-utterance`, `!tokens-reminder`,
  `!usage-historical`. These are all scenarios added or renamed after the sidecar
  table was last generated/updated.
- **One row in the sidecar table does not match any registered scenario name**:
  `{Prompt: "!context-budget", ...}` (line ~242). The registry has no scenario
  named `context-budget` — only `context-budget-warning`. Because
  `selectScenario` requires the token to be followed by whitespace/EOF,
  `"!context-budget"` as written does NOT prefix-match `!context-budget-warning`
  (the next character is `-`), so this row's prompt literal falls through to the
  plain-prose default scenario instead of the budget-warning scenario its own
  `BudgetWarning: true` field implies. This is a real drift in the sidecar's own
  test data (out of scope for e2e coverage per the owner's ruling, but likely worth
  a one-line fix — rename the prompt to `"!context-budget-warning"` — whenever
  that file is next touched). MOOT since 2026-10-06: the scenario, its sidecar
  row and the context-budget footer line are all retired (owner ruling).

## Arms without an e2e lever (project-lead ruling, 2026-09-04)

Two SPEC.md arms were dropped as e2e tests because they skipped
unconditionally on every run — a perpetual skip is noise, not coverage, per
project-lead ruling. Each is covered only at the unit level, cited below; a
future documented scenario or env lever could re-open an e2e test for
either, but none exists on this branch.

- **KillTurnFailure.cause.not_the_open_turn** (formerly SPEC.md #55,
  `TestKillTurnNotTheOpenTurn`): an internal daemon/shim race — the daemon
  always names its own currently-tracked open turn, so no client input can
  select this arm — with no documented scenario or env lever and no harness
  seam to force the underlying TOCTOU race deterministically. Covered by
  shim unit/integration tests only: `agent-shim/claude/shim/test/service/failures.test.ts`
  (`describe("killTurnFailure", ...)`, the `notTheOpenTurn` case),
  `agent-shim/claude/shim/test/engine/turn.test.ts` (asserts
  `failureKind(response)` is `"notTheOpenTurn"`), and
  `agent-shim/claude/shim/test/integration/turn.test.ts` ("a TurnId that is
  not the open turn is refused not_the_open_turn").

- **DetachForeground applied to a foreground subagent** (formerly SPEC.md
  #34, `TestVendorBackgroundedSubagent`, golden
  `ctrl-b-detach-of-foreground-subagent`): `DetachForeground` (shim.v1) has
  no caller-facing `zettel.v1` rpc or daemon-internal trigger on this
  branch (`daemon/internal/sessionwatcher/fakes_test.go`'s fake client
  panics on it — "sessionwatcher must not call DetachForeground" — and
  `endpoint_interrupt.proto` is STOP-only), and no fake-SDK scenario
  backgrounds a subagent the way `shell.ts`'s `VENDOR_BACKGROUNDED`
  backgrounds a Bash call. Covered by shim unit tests, now including a
  subagent-shaped activity id:
  `agent-shim/claude/shim/test/engine/turn.test.ts`
  (`describe("DetachForeground", ...)` — `unknownUnit`, `alreadyConcluded`,
  success, generic over `AgentActivityId`; `describe("DetachForeground on a
  live foreground unit", ...)` — `unsupported`, the two CONFIRMS cases, over
  a bash unit; and `describe("DetachForeground on a live foreground
  subagent", ...)` — a live foreground subagent addressed by its tool_use id
  is refused `unsupported` (the same declared contract gap as a bash call:
  the pinned SDK offers no verb to INITIATE a detachment) and is CONFIRMED
  once `backgroundTasks(unit)` reports the vendor already holds live
  background work for it, while a stale/unknown subagent tool_use id is
  refused `unknownUnit`) and `agent-shim/claude/shim/test/engine/session.test.ts`.
  Still no caller-facing `zettel.v1` rpc or daemon-internal trigger, and
  no fake-SDK scenario backgrounds a subagent the way `shell.ts`'s
  `VENDOR_BACKGROUNDED` backgrounds a Bash call, so the deleted e2e test's
  scenario remains an e2e-level GAP — this closes only the shim-unit
  portion of it.

## The sidecar's three LOST arms

`DetachedLost {file_vanished | went_silent | swept_up}`
(`conversation/v1/agent_activity.proto`), drawn by the daemon as
`FeedShellLost` (`frontend/v1/feed.proto`), has no e2e step: each half is
proven in its own system, and the arm crosses as one enum value.

- Which arm the sidecar concludes, and the windows it waits:
  `agent-shim/claude/shim-sidecar/internal/stale` and `TestTheConfiguredLostWindowsReachTheTracker`
  in `agent-shim/claude/shim-sidecar`.
- That the terminal keeps the output the run had produced:
  `internal/handler`'s `TestALostTerminalCarriesTheOutputTheRunHadProduced`.
- That the daemon draws each arm by name, for a shell and for a subagent:
  `daemon/internal/resolve/feed`'s `TestShellSettledCarriesEachLostArm` and
  `TestSubagentFailureOutcomeCarriesEachLostArm`.
