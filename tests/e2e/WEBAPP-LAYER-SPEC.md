# The webapp e2e layer — specification

Scope: how the REAL webapp is put in the loop of the cross-system e2e world,
so the chain under test is

```
fake SDK -> real shim -> real store + real sidecar -> real zettel -> real webapp (jsdom)
```

This document is a design record. The layer mounts ONE page in the gate
(§F), and one more under the `perf` tag (`PERF-SPEC.md`).

---

## A. The design decision

**Chosen: option (b) — the Go e2e world owns process lifecycle and hands its
daemon's address to a vitest child process it launches for the webapp
assertions.**

### The mechanics

1. `tests/e2e/webapplayer_e2e_test.go` mounts the page on a `World` its step
   already built (`testADeployOverARunningTurnHandsItOverAndEndsNothing`): the
   same real store, real sidecar, real daemon, scripted fake git, fake SDK and
   resolved config roots every other step gets. No second bring-up definition
   exists anywhere.

2. The page is addressed to a workspace that step registered with the real
   daemon.

3. The daemon's serving address is already a **loopback TCP** address, written
   by the daemon into `<state root>/daemon.addr` and read back by
   `harness.Daemon.Addr` / `AwaitAddrFile`. That is the whole handoff: the Go
   test passes `http://<addr>` to the child. Nothing needs a unix-socket
   dispatcher, which is why this layer's fetch path is simpler than the fake
   daemon's (the fake is a unix socket only because a loopback port per
   in-process fake exhausted the ephemeral range under parallel vitest runs —
   see `fake-daemon.ts`; there is exactly ONE real daemon per Go test, so that
   pressure does not exist here).

4. **ONE PAGE.** The page boots once and its three tests run in order on it.
   Its boot costs a vitest child, a cold module graph and an app mount, and it
   needs a daemon that will be handed over, so it rides the one step that
   hands one over.

5. The Go test runs the layer's vitest config on that one file (`stack.WlStartVitest`) with `cmd.Dir` = `src/webapp/`
   and these variables added to the child's environment:

   | variable | value | read by |
   |---|---|---|
   | `ZETTEL_WEBAPP_LAYER` | `1` | the layer's gate — the vitest project refuses to run without it |
   | `ZETTEL_E2E_DAEMON_URL` | `http://<daemon.addr>` | the transport's base url |
   | `ZETTEL_E2E_WORKSPACE_ID` | the registered ref's id | `workspaceRef(...)` |
   | `ZETTEL_E2E_WORKSPACE_DIR` | the registered ref's dir | `workspaceRef(...)` |
   | `ZETTEL_E2E_WEBAPP_BUILD` | the entry the daemon's served dist names (`harness.FakeWebappEntry`) | the harness shell's built entry tag, which the page reads as its webapp build |
   | `ZETTEL_FORBID_VENDOR_CALLS` | `1` | standing tripwire, as in the fake-daemon integration config |

   The child's stdout/stderr are streamed into the Go test's log, so a vitest
   failure is read in the Go failure output rather than hunted for.

6. The webapp side is a THIRD vitest project
   (`src/webapp/vitest.webapp-layer.config.ts`, `test/webapp-layer/**`), not a
   fourth harness: it mounts the app through the SAME
   `src/webapp/test/integration/harness.ts` mount path the fake-daemon suite
   uses, entered through a new export that takes a base url instead of
   starting a fake. The real `index.html` is still the document, every
   component is still mounted through its own published signature, and
   `settle()` is still the only wait.

### Why (b)

- **One bring-up definition.** Bring-up here is not "start four processes" —
  it is `NewWorld`: a store on a short unix socket with its own log,
  a sidecar pinned to the one spool root the fake SDK writes into, a daemon
  with `ShimNode`/`ShimMain`/`StoreSocket` forced, the real services
  reporting their builds where the daemon's deploy reads them,
  `resolveConfigRoots` symlink resolution, `assertOneSpoolRoot`,
  `preserveLogsOnFailure`, the scripted fake git, and a LIFO teardown whose
  order is itself load-bearing. Option (b) reuses all of it verbatim and adds
  zero process management on the TypeScript side — the child process starts
  no servers at all.
- **The invariants that fail silently stay in one place.** `tests/e2e/SPEC.md`
  section B names two invariants that, when broken, do not fail as
  themselves but as a suite of timeouts (one build identity in both roles;
  one string per config root). Both are enforced in Go, once, before any
  test runs. A TypeScript bring-up would have to re-derive both.
- **The webapp keeps its own idiom.** jsdom, fake timers, `settle()` and the
  DOM-hooks queries all stay in vitest, where they already are.

### Why not (a) — vitest spawns the quartet itself

It duplicates every item in the list above in a second language: building the
shim bundle and staging its siblings, `go build` of the store and sidecar,
resolving and pinning the build identity, installing scripted fake git,
symlink-resolving the config roots, the store-ready and daemon-serving
awaits, the spool-root pairing, the log-preserving teardown. Two
implementations of a bring-up whose failure mode is "everything times out
and nothing says why" is exactly the drift this repo's shared-harness rule
exists to prevent. It also cannot reuse the Go-only levers the world is built
on (`t.TempDir` lifetimes, `AwaitLogRecord`, `fakegit.State` mutation,
`harness.Register`).

### Why not (c) — one shared bring-up script

A shell script cannot express this bring-up. Its per-test state root and temp
dirs, its readiness gating on structured-log records, its build-identity
resolution and cross-check, and its ordered teardown are Go API calls against
live objects, not a sequence of shell commands. Extracting them to a script
would mean rewriting the Go harness as a script AND rewriting every existing
Go area test against it — a strictly larger change that makes the Go suite
worse to buy the webapp suite nothing that (b) does not already give it. It
also loses per-test isolation: the Go suite builds a FRESH world per test,
which one long-lived script-managed stack does not model.

### Rejected variant, recorded

Reversing the direction (a vitest suite that shells out to `go test` to bring
up a world and then talks to it) has the same duplication problem as (a) plus
an inverted process tree, and gives the webapp no way to fail the Go suite.

---

## B. How the real daemon is reached

- **Address**: `http://<harness.Daemon.Addr>` — loopback TCP, read from
  `daemon.addr`. Passed in as `ZETTEL_E2E_DAEMON_URL`.
- **Transport**: the app's own `createDaemonTransport(baseUrl, { fetch })`.
  The undici package's `fetch` is handed in because jsdom's window has none,
  and because the one node bundles can lose a cancelled stream's abort
  (`fetchFromDaemon`, `src/webapp/test/integration/harness.ts`). It needs no
  dispatcher, since the url is a real reachable origin.
- **Workspace**: `workspaceRef(ZETTEL_E2E_WORKSPACE_ID,
  ZETTEL_E2E_WORKSPACE_DIR)`, the ref `RegisterWorkspace` minted.
- **Boot**: production's own order, unchanged — `adoptAtBoot` (a real
  `AdoptWebWorkspace` against the real daemon), then `startLifecycle`, then
  feed, footer, login, topbar, sidebar, tray, and the composer when the dev
  flag is on. A terminal adoption refusal still mints `boot_failed` and
  throws.
- **Prompts**: submitted through the webapp's OWN composer
  (`mountComposer`), so the client mints the idempotency key and sets the
  webapp origin. Fake-SDK scenarios are selected the way the Go suite selects
  them: the prompt text is `!<scenario>` (`fake/registry.ts`).
- **The HOST participant is the Go driver's to hold.** The footer's
  connectivity truth is the PAIR of participants (`server.holdParticipant`
  fires on the open/close edges of `WatchHostWorkspace` and
  `WatchWebWorkspace`). The real webapp supplies the web hop itself; Emacs is
  an external system this suite mocks, so the Go driver opens a
  `WatchHostWorkspace` stream for the child's lifetime. Without it the footer
  correctly draws `disconnected` forever, a disconnected footer CLOSES the
  composer gate, and the page's SECOND submission and every one after it is
  refused by the app itself — the first symptom this layer produced.
- **The unit project must EXCLUDE this layer.** `vitest.config.ts`'s `exclude`
  now carries `test/webapp-layer/**` alongside `test/integration/**`. Without
  it the fast unit run collects the layer's files, they find no daemon, and
  the loud gate fails `npm test`. A future config edit that drops that entry
  silently re-collects the layer into the unit run.
- **Writes**: everything the layer writes lands under the Go test's own
  `t.TempDir()`/state root or vitest's own temp space. The vitest child gets
  no writable path of its own beyond `node_modules` it already has.

## C. How the page is mounted

`src/webapp/test/integration/harness.ts` is split at its existing seam rather
than copied:

- `MountedApp` — the interface every existing query and control already
  lives on (`settle`, `tick`, `$`, `row`, `rowIds`, `click`, `failureArms`,
  `refusalArms`, `ctx`, `shell`, `feed`, `footer`, `login`, `panels`,
  `disposeMounts`, `stop`).
- `Harness extends MountedApp` — adds the three fake-daemon-only members
  (`fake`, `secondFake`, `startSecondDaemon`). The 13 existing integration
  files are untouched.
- `startHarness(options)` — unchanged behavior: starts a fake daemon.
- `startAppAgainst(baseUrl, options)` — NEW: mounts the identical app against
  a base url the caller supplies, returning `MountedApp`. `arrange` is
  refused here (there is no fake to script), loudly.

`src/webapp/test/webapp-layer/real-daemon.ts` wraps `startAppAgainst` with the
environment read and the loud skip.

## D. Loud missing prerequisites

The layer refuses to pass quietly when it cannot run. Every unmet prerequisite
names itself and the exact command that supplies it, and FAILS the test — a run
that covered nothing must never look like a pass. `ZETTEL_E2E_ALLOW_MISSING_DEPS=1`
turns those failures back into skips for a deliberate local poke, and every skip
so taken is reprinted in the end-of-run summary block (`kit/stack/precondition.go`).

- **Go side** (`kit/stack/webapplayer_driver.go`), each a `requireDependency` with the reason:
  - `npm` not on `PATH`.
  - `src/webapp/node_modules` absent (the message names
    `npm ci --prefix webapp`); `npm run` would otherwise fail as a build
    error rather than a missing prerequisite. `pretest`-style bootstrap is
    deliberately NOT relied on here: a network `npm ci` inside an e2e test is
    not this suite's business.
  - the world's own prerequisites (node, shim bundle, store and sidecar
    binaries) are already loud skips inside `requireNode`,
    `requireShimBundle`, `requireStoreBinary`, `requireSidecarBinary`.
  - the webapp package directory not writable (`wlRequireWebappWritable`,
    over the pure `wlWebappWritable` that `kit/stack/harness_selftest_test.go` covers in
    both directions). This one is a hard failure and NOT the
    `ZETTEL_E2E_ALLOW_MISSING_DEPS` opt-out: no command the reader could
    run supplies it. It exists because the layer already paid for its absence
    — the e2e sandbox (removed 2026-11-13) linked `src/webapp/node_modules` at a read-only image layer,
    vite's default `cacheDir` is `node_modules/.vite`, and all eleven areas
    failed in the container (and only there) with a filesystem error nowhere
    near the config that caused it. The cache moved to `src/webapp/.vite-cache`
    (`src/webapp/vite-cache.ts`, held there by `src/webapp/test/vite-cache.test.ts`);
    this precondition is what makes the next such regression say "the layer
    cannot run here" once, by name, instead of eleven times from inside a node
    process.
- **Vitest side** (`real-daemon.ts`): if `ZETTEL_WEBAPP_LAYER` is unset
  the config's own setup THROWS naming that the layer is Go-driven and must
  be run through the e2e suite's `TestLanding`, so a stray
  `npx vitest -c vitest.webapp-layer.config.ts` cannot silently pass with
  zero assertions.
- A non-zero vitest exit is a Go test FAILURE, never a skip.

## E. Bounds

Each bound's measurement is on its own doc comment.

| bound | where | what it bounds |
|---|---|---|
| `WebappLayerColdMountTimeout` | `kit/stack/webapplayer_driver.go` | the child's cold start: npm, node, vite's transform and collect, then the page's mount |
| `WebappLayerAsksTimeout` | same | the page's two answered asks, from its mount to its ready marker |
| `WebappLayerHandoverTimeout` | same | what is left of the child once it is ready: the handover and vitest's exit |
| `BOOT_BUDGET_MS`, `TURN_BUDGET_MS` | `src/webapp/test/webapp-layer/drive.ts` | the page's boot, a press of its composer, and, in the page run outside the gate, one real turn |
| `DRIVEN_TEST_MS` | same | nothing: a test that waits on what the Go side drives has no bound of its own, and the Go bounds above end it |
| vitest `testTimeout`/`hookTimeout` | the layer's config | unchanged from the integration project |

The Go bounds are the page's only ones for its asks and its handover. The page
says each of those waits as it begins, so a page that hangs is named by the
child's last output. Each Go bound outlives what it waits on
(`TestEachLayerBoundOutlivesWhatItsChildDrives`).

A DROPPED PRESS IS NOT A BOUND PROBLEM. `src/composer/composer.ts` drops a
press it cannot take (an empty box, a closed gate, a submission still in
flight) and says nothing, which is right for production. `send` therefore waits
for a pressable button and then PROVES the press was taken, reading `disabled`
synchronously after the click.

No sleeps anywhere: waits are `settle()` (DOM quiescence plus zero in-flight
requests) on the webapp side and `cmd.Wait` over a channel on the Go side.

## F. What the page does

One file, `src/webapp/test/webapp-layer/restart-handover.layer.test.ts`, whose three
tests run in order on one page. Each keeps something only the real page on the
real chain has:

1. **A click answers a real vendor's permission ask.** The page's own
   `AnswerPermission` goes through the daemon and the shim to the vendor's
   parked callback, the gated command runs, and the answered verdict comes back
   on the feed push and is drawn on the same row.
2. **A click answers a real vendor's question**, by the other rpc, the same way.
3. **The page is carried across a handover.** It logs one record first. Then the
   Go side deploys a stale daemon under it. The page adopts its workspace in
   place, no stream is moved by the adoption, it attaches again once at the
   successor, it is never quiet and never draws the moved notice, and its views
   are drawn again with no failure filed.

The Go side (`webapplayer_e2e_test.go`) then reads the page's one planted record
back from the daemon's `webapp.log` and joins its two session identities to the
daemon's and the shim's own records.

THE RENDEZVOUS. The page logs through the daemon's own `ClientLog` once mounted
and again once both asks are answered. The Go side awaits those records and only
then deploys. Nothing sleeps on either side.

Every other claim this layer once made about the page is held in the webapp's
unit and integration suites. `docs/optimization/tier-moves/audit-e2e.tsv` names,
for each test that left on 2026-12-23, the tests that hold it now, and
`docs/investigations/2026-10-14-test-tier-audit-e2e-edj.md` does so for the
areas that left in October.

## G. Findings that still hold

1. **The duplicate-key refusal and `nothing_running` are unreachable from the
   page.** The app reuses an idempotency key only to retry a failed send, and an
   idle footer draws no interrupt control. Both are covered by the webapp's
   integration suite.
2. **Two clocks, and they are not the same.** The page's ticker starts at
   `HARNESS_EPOCH_MS`, while the daemon runs on the wall clock. A wire timestamp
   the page mints must be on the daemon's clock.
