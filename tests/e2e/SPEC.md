# Cross-system e2e suite — specification

Scope of this document: what to BUILD, not what to run. No test in this
suite has been executed to produce this spec; every fact below comes from
reading the contract docs, the proto changes, the two audit reports, the
already-landed harnesses (`src/daemon/integration/harness`,
`src/sidecar/claude/integration`), and the fake-SDK source. Where
the contract is silent or the audit reports disagree with what the code
looks like it does, that goes in section F, not into an assumption here.

---

## A. Module placement decision

**Decision: `e2e` gets its OWN `go.mod`
(`module zettel/e2e`), importing `zettel/daemon/integration/harness` by
`replace`.** Not a package inside `src/daemon/`.

### Why

The daemon module (`src/daemon/go.mod`, `module zettel`) and the store
module (`src/store/go.mod`, `module zettel/shim-store`) are
the only two Go modules in the repository today; the sidecar
(`src/sidecar/claude/go.mod`, `module
zettel/shim-claude-sidecar`) is a third. `src/daemon/integration/harness` is
`package harness`, importable as `zettel/daemon/integration/harness` — it
lives inside the `zettel` module but NOT under `internal/`, so nothing
about Go's visibility rules stops another module from importing it.

Putting the e2e suite as a package under `src/daemon/` (the way the deleted
`daemon/e2e` was, before the cutover: `git show 23cc6a672^:daemon/tests/e2e/e2e_test.go`)
would make every e2e test file literally live in the daemon's own module
tree. That directly conflicts with `feedback_proto_foundation_protos_only` /
the fanout discipline this overhaul runs under: the daemon lead's tree is
the daemon lead's, and cross-system test authorship is not a daemon-tree
change. It also conflicts with the task's own instruction that the e2e
directory is `tests/e2e`, outside `src/daemon/`, not a
subdirectory of it.

A sibling module importing an exported, non-`internal` package from another
module by `replace` is the normal Go pattern for this (it is exactly how
`src/store` and `src/sidecar/claude` already import
`zettel/proto` and `zettel/logging` from sibling directories). The one
wrinkle: Go replace directives are NOT transitive. `src/daemon/go.mod` replaces
`zettel/proto => ../proto/gen/go` and `zettel/logging =>
../logging/go`, but those replaces apply only when `zettel`
is the main module. When `zettel/e2e` is the main module and it imports
`zettel/daemon/integration/harness`, which itself imports
`zettel/proto/...` and `zettel/logging`, the e2e module's own `go.mod`
must repeat those two replaces itself, or the build fails to resolve
`zettel/proto`/`zettel/logging` at all (there is no such module
published anywhere — they only exist as local paths).

### `tests/e2e/go.mod`

```
module zettel/e2e

go 1.24.0

require (
	zettel v0.0.0-00010101000000-000000000000
	zettel/proto v0.0.0
	zettel/logging v0.0.0
	connectrpc.com/connect v1.17.0
	google.golang.org/protobuf v1.36.11
	golang.org/x/net v0.43.0
)

replace zettel/daemon => ../../src/daemon

replace zettel/proto => ../../src/proto/gen/go

replace zettel/logging => ../../src/logging/go
```

The store module (`src/store`) and the sidecar module
(`src/sidecar/claude`) are NOT Go dependencies of `zettel/e2e`
— the suite never imports their packages. It builds their binaries with
`exec.Command("go", "build", ...)` run with `cmd.Dir` set to each module's
own directory, exactly as the deleted `daemon/e2e`'s `buildShimStore` did and
as `src/sidecar/claude/integration/helpers_test.go` does for the store today. A
child `go build` inside a different module directory needs no `replace` in
the parent: every module is one of the workspace (`go.work`), which builds what
that module's own `go.mod` states.

### The one daemon-tree change: an additive harness seam

`src/daemon/integration/harness` was built to run a real daemon against FAKES of
every neighbor (its own package doc, verbatim: "runs a REAL zettel
process against FAKES of every neighbor"). Two things in it are hardwired to
those fakes in a way the e2e suite cannot reuse as-is. Both are additive:
zero-value behavior is byte-for-byte what every existing `src/daemon/integration`
test already gets, so no existing test's behavior changes.

**Seam 1 — `harness.MainAt(m *testing.M, moduleRoot string) int`, new exported func in `src/daemon/integration/harness/harness.go`.**

`harness.Main` builds `zettel`, the fake shim, and the fake `git`
by locating the daemon module root via `moduleRoot()`, which walks UP from
`os.Getwd()` looking for the nearest `go.mod`. That walk is safe only when
the calling test binary's module IS `zettel` (`src/daemon/integration`'s
own suites). Called from `zettel/e2e`'s `TestMain`, `os.Getwd()` is
somewhere under `e2e`, which has its OWN `go.mod` —
the walk stops there and `go build ./cmd/zettel` runs in the wrong
module and fails.

Fix by refactoring `Main` into a thin wrapper over a new exported entry
point that takes the module root explicitly:

```go
// MainAt is Main, except the daemon module root is given explicitly
// instead of discovered by walking up from the working directory. A
// suite outside the zettel module (zettel/e2e) cannot use the
// cwd-walk — its own go.mod would be found first — so it resolves its
// own relative path to src/daemon/ and calls this instead of Main.
func MainAt(m *testing.M, moduleRoot string) int {
	// ...exact body Main has today, minus the moduleRoot() call...
}

func Main(m *testing.M) int {
	module, err := moduleRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "harness:", err)
		return 1
	}
	return MainAt(m, module)
}
```

`Main`'s behavior is unchanged (same two lines of error handling, same
delegate). `src/daemon/integration`'s own `TestMain` (`func TestMain(m
*testing.M) { os.Exit(harness.Main(m)) }`) is untouched. `zettel/e2e`'s
`TestMain` computes the daemon module directory relative to its own source
file (the same pattern the deleted suite's `repoRoot()` used:
`filepath.Abs(filepath.Join("..", "..", "src", "daemon"))` from a file at
`tests/e2e/...`) and calls `harness.MainAt(m, thatPath)`.

**Seam 2 — three new `Opts` fields, in the same file, `src/daemon/integration/harness/daemon.go`.**

`StartDaemon` today hardcodes three things to the fakes:
`"--node", FakeShimBinary(t)` (the built fake-shim binary),
`"--shim-main", mainJS` (a one-line placeholder file it writes itself), and
`d.StoreSocket` (a fresh temp path nothing ever listens on, always minted
internally, never settable).

```go
// Opts gains:

	// ShimNode overrides --node (default: the built fake shim). The e2e
	// suite passes a real `node` binary here so the daemon spawns the
	// real TypeScript shim instead of the fake-shim Go stand-in.
	ShimNode string
	// ShimMain overrides --shim-main (default: a one-line placeholder
	// module). The e2e suite passes the real shim bundle, built from
	// source with `--fake` support baked in (see B).
	ShimMain string
	// StoreSocket overrides the store socket path threaded through
	// --store-socket to every shim this daemon spawns (default: a fresh
	// path nothing listens on, as today). The e2e suite passes the
	// socket of a REAL running shim-store, so shims spawned by this
	// daemon persist and read real events.
	StoreSocket string
```

`StartDaemon` uses each override when non-empty and falls back to today's
exact default when empty:

```go
node := opts.ShimNode
if node == "" {
	node = FakeShimBinary(t)
}
shimMain := mainJS
if opts.ShimMain != "" {
	shimMain = opts.ShimMain
}
// d.StoreSocket set from opts.StoreSocket if non-empty, else the existing
// filepath.Join(sockRoot, "store.sock") mint, BEFORE the args slice and
// ZETTEL_STORE_SOCKET env line are built (both already read d.StoreSocket).
```

Nothing else changes: `--fake` still gets passed, `ZETTEL_CLAUDE_BIN` still points at the fake `claude`
(the e2e suite never exercises the login pty or the classifier — those stay
out of scope, see B), the scripted fake `git` STAYS on `PATH` exactly as in
`src/daemon/integration` (ruling 4 REVERSED: this suite mocks every external
dependency, git included), and
`ZETTEL_FORBID_VENDOR_CALLS=1` is already set unconditionally. `--fake`
on the REAL shim selects its `src/fake` mocked vendor by prompt-text
scenario name (`fake/registry.ts`) — this is the intended, documented way to
drive the real shim without touching the vendor, not a harness invention.

**Seam 3 — WITHDRAWN (`SkipFakeGit`).** An earlier ruling had this suite use
real git; the USER REVERSED that. Every external dependency is mocked here,
git included, so the scripted fake git stays installed exactly as
`src/daemon/integration` installs it. `Opts.SkipFakeGit` must be REMOVED from the
harness; if removing it is more churn than leaving it, it may remain but
NOTHING may ever set it. `NewRealRepo` / `RealRepo` / any hermetic-git
environment are removed from the e2e harness.

This is the ONLY daemon-tree change this spec asks for. It is additive,
covered by the "does not change `src/daemon/integration`'s own behavior" rule
because every existing call site leaves all three new fields at their zero
value.

---

## B. Harness design

### Building (once per `go test` run, shared across every test)

| Binary | Built by | Source | Skip condition |
|---|---|---|---|---|
| `zettel` | `harness.MainAt` (via seam 1) | `src/daemon/cmd/zettel` | `go` on PATH (else the whole run fails hard — the daemon is not optional) |
| fake `git` | `harness.MainAt` | `src/daemon/integration/fakegit/git` | same |
| real shim bundle | new `e2e` build helper, modeled on the deleted `daemon/e2e`'s `buildShim` | `src/shim/claude`, `node build.mjs` | `node` on PATH; `src/shim/claude/node_modules` present — **loud `requireDependency` FAILURE, never an implicit `npm ci`** (a skip only under `ZETTEL_E2E_ALLOW_MISSING_DEPS=1`; see `kit/stack/precondition.go`) |
| `shim-store` | new `e2e` build helper, modeled on the deleted `daemon/e2e`'s `buildShimStore` and on `src/sidecar/claude/integration/helpers_test.go`'s `storeBinary` | `src/store` (`go build -o <bin> .`) | `go` on PATH (already required) |
| `shim-sidecar` | same pattern | `src/sidecar/claude` (`go build -o <bin> .`) | same |

The shim bundle is built from source on every run, never from a
gitignored, hand-rebuilt `dist/`, for the same reason the deleted suite's
`buildShim` gave: a stale checked-out bundle would let the suite silently
stop covering the source it exists to cover. The shim's build identity is
NOT baked into the bundle: the daemon hashes the bundle it spawns
(`--shim-main`) and hands that content hash to each shim as
`SHIM_BUILD_SHA` in its spawn environment, so the freshly built bundle is its
own identity and nothing has to be pinned or passed for it (section B, "A
deploy judges what really runs").

**Layout invariant — the staged bundle keeps production's siblings.** The
shim build deliberately leaves `@anthropic-ai/claude-agent-sdk` EXTERNAL
(`build.mjs`), so the bundle resolves it at RUNTIME by walking up from its own
URL — `build-identity.ts`'s `sdkPackageDir()` does that on the `main` path,
before anything else runs. `tools/build/build-frontend.sh` satisfies that by writing
`shim/dist/main.js` beside `shim/node_modules` and `shim/package.json`; the
staged e2e bundle MUST reproduce the same siblings, or every shim dies in its
first millisecond with `Cannot find module '@anthropic-ai/claude-agent-sdk'`
and the whole suite reads as a wall of timeouts rather than one build error.
`buildShimBundle` therefore stages a `node_modules` symlink (to the repo
shim's real one, whose presence `requireShimBundle` has already made a loud
skip) and a copy of `package.json` at BOTH levels the bundle can reach — its
own directory and the one above it, the latter because `src/main.ts` reads
its version through a literal `require("../package.json")`. The build then
self-tests the invariant by stat-ing
`<outDir>/node_modules/@anthropic-ai/claude-agent-sdk/package.json` and fails
the build, loudly and by name, if it is not there.

All five binaries are built into one `t.TempDir()`-rooted directory per
`TestMain`/`m.Run()` invocation and referenced by every test via exported
accessors, exactly as `harness.DaemonBinary(t)` / `harness.FakeShimBinary(t)`
work today.

### Per test

One daemon + one store + one sidecar + the real shim (spawned per-session BY
the daemon, never directly by the test):

- `store` — `startRealStoreAt`-shaped helper (same idea as
  `src/sidecar/claude/integration/helpers_test.go`'s `startRealStoreAt`): a fresh
  temp socket + a fresh temp `.db` file per test, `--socket`, `--db`,
  `--log`.
- `sidecar` — spawned with `--store-socket <the store's socket>`,
  `--config-roots <the daemon's per-account CLAUDE_CONFIG_DIR roots,
  comma-joined>`, `--spool-root <a fresh temp dir>`, `--log <a fresh temp
  file>`, plus the four interval/window flags below. `ZETTEL_STORE_SOCKET`
  and `ZETTEL_FORBID_VENDOR_CALLS=1` in its environment (mirrors
  `startSidecar` in `src/sidecar/claude/integration/helpers_test.go` verbatim).
- `daemon` — `harness.StartDaemon(t, harness.Opts{ShimNode: node, ShimMain:
  shimBundle, StoreSocket: store.Socket, ...})`. `d.DefaultConfigDir` / `d.MultiRepoConfigDir` — ALREADY
  produced by the existing harness's `NewConfigRoot` — ARE the per-account
  `CLAUDE_CONFIG_DIR` roots: `main.ts` requires `CLAUDE_CONFIG_DIR` in the
  spawned shim's environment (`shim.md` process-level obligations; `main.ts`:
  "EVERY REQUIRED VARIABLE IS A REFUSAL... `CLAUDE_CONFIG_DIR` ... names the
  account this session runs as"), and the daemon is the one that sets it per
  spawn from its own `--default-config-dir`/`--multi-repo-config-dir` roots.
  No new harness plumbing is needed for this half — it is already there. The
  sidecar's `--config-roots` is simply told to watch the SAME two directories.
- Real shim — never started directly by a test. It comes up when the daemon
  spawns a session against a workspace, using `ShimNode`/`ShimMain`.
  `--fake` on it selects the mocked vendor by the submitted prompt's `!name`
  prefix (`fake/registry.ts`); a plain prompt with no `!name` prefix falls
  through to the default prose scenario, unchanged.

Per-test isolation: fresh `t.TempDir()` state root, fresh sockets (via the
existing harness's `shortTempDir`/`shortSocketPath` pattern — UDS path
budget is 103 bytes and this suite's test names are long), fresh spool
root, fresh `.claude.json` account roots (routing through
`d.MultiRepoRoot` reuses the existing harness field verbatim for the
multi-repo tests in this suite).

**The shared default World.** A test that needs only `WorldOpts{}` takes
`SharedWorld(t)` (`kit/stack/sharedworld.go`) instead of `NewWorld`: the suite
builds ONE default World per test process, on the first test that asks
(`harness.Suite()` owns it), and ends it after the last test. Each test gets
a view of it (`harness.Daemon.View`): its own failures, run budget and
warning sweep, over the fresh workspaces it registers (`World.NewWorkspace`).
A World costs about 2.7s to build and tear down; a workspace inside a
running one about 0.3s (docs/investigations/2026-10-14-test-shared-setup-lzb.md).
Which tests keep `NewWorld` instead is ruled by
`AGENTS.md`, "Integration tests share one canonical
process, each case on its own slice".

`ZETTEL_FORBID_VENDOR_CALLS=1` in EVERY spawned process's environment —
daemon, sidecar, store, and (inherited) shim — with no exception. This is
already how `src/daemon/integration` behaves; nothing new.

### Running the suite — parallelism, and every bound it rests on

**The invocation, from `tests/e2e`:**

```
go test -count=1 -timeout 45m -parallel 8 ./...
```

That is the direct, focused invocation. The canonical all-module gate is
`../tools/test/test-all.sh`: its generic Go splitter compiles this package once,
runs one prebuild process for the daemon/store/sidecar/lock/shim artifacts,
and distributes top-level tests across scheduler chunks. Each chunk carries
`GOMAXPROCS=2` and `-test.parallel=1`; the scheduler, not `go test`, owns the
host-wide parallelism and runs on `runtime.NumCPU()-3` slots. Chunk sizing is
chosen from `$ZETTEL_HOME/test-history.<conditions>.json` rather than
fixed here.

`-parallel 8` is not decoration. **Every test in this package declares
`t.Parallel()`**, so without a bound `go test` would use `GOMAXPROCS` and
stand that many full worlds — a daemon, a store, a sidecar and a node shim
each — at once.

#### Why parallel is safe here

Isolation was already structural before the declaration was added; nothing
had to be made safe for it:

| Shared thing | Why concurrent worlds do not collide |
|---|---|
| daemon address | an ephemeral loopback port the daemon picks and publishes into its own state root's `daemon.addr` |
| store socket | `shortSocketPath` — a random 4-byte suffix directly under `$TMPDIR` |
| shim sockets | under the world's own short state root (`shortStateRoot`, `os.MkdirTemp`) |
| state root, config roots, lock dir, prompts, webapp dist | per-daemon, minted by `harness.StartDaemon` under its own `t.TempDir()` |
| spool root | one `t.TempDir()` per world, handed to the shims AND the sidecar (`assertOneSpoolRoot`) |
| fake git state | a per-daemon state file, named to each daemon through `fakegit.EnvStateFile` |
| built binaries | direct runs use `sync.Once` per binary in one test process; `testrun` adds one prebuild process and every chunk reads the same required artifacts through `ZETTEL_TEST_PREBUILT` |
| stray-reaping exemptions | a package-level map keyed by pid, mutex-guarded, entries removed at each owner's cleanup |
| process environment | nothing in this package calls `t.Setenv`, `os.Setenv` or `os.Chdir`; every lever travels through `Opts.ExtraEnv` into one daemon's own environment |

#### Why 8, and not more

Measured on a 16-core host, back to back on the same tree:

| Setting | Wall | Verdicts |
|---|---|---|
| `-parallel 1` | 65.6s | 118 pass / 2 known fail / 47 skip |
| `-parallel 8` | 15.4s | identical |

Per-test wall time inflates with concurrency, because a world is four real
processes and every wait in this suite is bounded against an ordinary,
lightly-loaded machine (`DefaultTimeout`'s own sizing note). Past 8 that
inflation starts costing correctness rather than buying time: at
`-parallel 12` a run went 20.7s → 38.4s **and** lost a test to a bound. 8 is
the widest setting measured green.

#### Bounds this suite touched, and their measured basis

No wait bound was widened, and none was tightened below what was measured.

| Bound | Value | Basis |
|---|---|---|
| `-parallel` | 8 | 1 → 65.6s, 8 → 15.4s, both green; 12 → 38.4s and a lost test |

The wall figures above were taken on a workstation shared with other running
suites, so they are noisy in absolute terms (the same serial run measured
65.6s idle and 157s under heavy neighbour load). Every comparison quoted here
is between settings measured back to back under the same conditions.

Every other bound's sizing is on its own doc comment.

#### Stability is proved, never assumed

A parallel run that is green once has proved nothing. The pass set must be
IDENTICAL across `go test -count=3 -parallel 8`; a test that moves between
runs is a defect to root-cause at its source, never a run to repeat. One such
defect was found and fixed this way: the refused-vendor-start area's health
fault lands asynchronously behind the rpc that causes it, so whether the
cleanup sweep saw it depended on machine load — the fix is that the area
states the fault its own arrangement causes (the former
`refusals_e2e_test.go`'s `rfVendorStartFaultWarnings`; that area has since
left e2e, see "Refusal arms" below), not that the run is retried.

### Loud skips

Exactly the deleted `daemon/e2e`'s three: no `node` on `PATH` → skip; no
`src/shim/claude/node_modules` → skip naming the exact `npm ci`
command and directory; no `go` on `PATH` → skip (this one is unlikely to
ever fire since building `zettel` itself already needs `go`, so it is
really the same precondition, checked defensively at the shim-store/sidecar
build sites too). **The harness never runs `npm ci` or `go mod download`
itself.**

### Lifecycle

- stderr (and stdout, where the process does not separate them — the store
  and sidecar do via `--log`, matching their existing integration suites;
  the daemon writes to a `daemon.stderr.log` file exactly as
  `src/daemon/integration/harness/daemon.go` does today, never a pipe, for the
  documented reason: a piped `Wait` blocks on every inheriting child, which
  bites the moment a rollout/handover test chains a second process onto the
  same harness) is captured to a file for every one of: daemon, store,
  sidecar. The shim's stderr is whatever the daemon's own shim-spawn
  plumbing already captures (unchanged — this suite adds no new capture
  path for it).
- A process that exits before its test's `t.Cleanup` runs fails that test
  loudly (mirrors `src/daemon/integration/harness`'s existing exit tracking on
  `Daemon`, extended to `store` and `sidecar` structs new to this package).
- Deterministic teardown order, registered via `t.Cleanup` in START order so
  cleanup runs in REVERSE: shim (daemon-owned, dies with its session or the
  daemon) → daemon → sidecar → store. Tearing the store down before the
  sidecar/daemon would race a live writer against a closed socket and turn
  an unrelated test failure into a spurious one.

### Failure artifacts

Every real log sink the daemon and its shims write — the restart-scoped
`daemon.run.log` and each per-workspace `daemon`/`shim`/`webapp` sink — is a
file under the state root's `logs/` directory (`src/shared/dlog/sink.go`
`createTarget`); the `<workspace>/.claude/emacs/<sink>.log` paths are symlinks
into it. The state root is a per-test temp dir the testing package deletes on
the way out, so a failure used to leave nothing behind and the next diagnosis
had to re-run the test with instrumentation added.

`preserveLogsOnFailure` (registered in `NewWorld` immediately after the daemon
starts, so LIFO cleanup runs it AFTER the daemon and its shims have exited and
flushed) collects that one directory, and only when `t.Failed()`:

- `ZETTEL_E2E_ARTIFACTS=<dir>` set → every sink is copied whole into
  `<dir>/<test name with '/' flattened>/`, and the destination is named in the
  test output.
- unset (the default) → each sink's last 64 KiB, cut forward to a record
  boundary, goes into `t.Log` output. Bounded, but never nothing.

The store's and the sidecar's own log files are routed into that same
`logs/` directory by `NewWorld` (which mints the state root itself, before the
store starts, and passes it to `harness.StartDaemon` as `Opts.StateDir`).
They previously landed in anonymous `t.TempDir()`s, so a failing run
preserved the daemon and shim sinks but not the store or sidecar log — the
two processes whose misbehavior a store-outage or spool failure most needs.
One directory now holds everything, and the single sweep collects it.

A passing test writes no artifacts and logs nothing.

### Bounce-with-real-rows helper (ruling 3)

```go
func driveScenarioToCompletion(t *testing.T, d *Daemon, workspace, scenario string) TurnId
```

Submits a real prompt (`"!"+scenario`, or the scenario's documented prompt
form from `fake/registry.ts`, e.g. `"!compact [summary]"`) through the
daemon's real `SubmitPrompt`, waits (frame-driven, see Waits below) for the
turn's terminal frame, and returns once the sidecar has durably written the
resulting facts to the real store (waited for via the store's own read path
or a sidecar cursor-advance signal — never a sleep). A test that needs
pre-restart durable rows (the old `durableresync_e2e_test.go` /
`conversationpage_e2e_test.go` / `promptreceiptreplay_e2e_test.go` family)
calls this BEFORE simulating the daemon bounce, then restarts the daemon
against the same state root/store socket and asserts on replay. This
retires every `storedAssistantEvent`-seeded pre-restart fixture named in
`E2E-EVENT-INVENTORY.md`'s ruling 3.

### Frontends: none

No webapp, no WebSocket, no Emacs. Every test dials the daemon's Connect
API directly (`zettelv1connect.ZettelClient`, same client type
`harness.Daemon.client` already wraps) and asserts on watch-stream frames
(`WatchFeed` and the root feed's held section on it, `WatchAgentSession`
equivalents, footer/
topbar/sidebar resolver output) — the same surface the webapp itself would
consume, one layer lower.

### Waits

Event-driven only, gated on: a daemon watch-stream frame arrival, a
`LogRecord` in the daemon's, store's, or sidecar's own structured log (the
existing `AwaitLogRecord` pattern), or a store read returning the expected
row. **No `time.Sleep` for synchronization anywhere in this suite**, per the
project's own Go testing rule and per every one of these harnesses' own
stated discipline ("Nothing in the harness sleeps to synchronize").

Default bound: **5 seconds**, matching both `src/daemon/integration/harness`'s
`DefaultTimeout` (measured off a 443-test run: median 0.2s, observed max
1.7s, ~3x headroom) and the deleted `daemon/e2e`'s own independently-derived
`frameTimeout` (measured at ~0.65s per await dominated by one real node-shim
spawn plus a turn through a real store, "roughly an 8x margin"). Two
independently measured real-process baselines agreeing on 5s is strong
grounding for reusing it as-is rather than inventing a third number.

**That bound is ONE WAIT'S, never the whole run's.** `World.Ctx()` is the
`harness.Daemon`'s context, which is the run budget (`DefaultTimeout *
runBudgetWaits`, 30s). Handing it straight to a single rpc gives that call
whatever the run happened to have left — every test here boots a real daemon,
a store, a sidecar and a real Node shim before it asserts anything, so the
LAST call in a test would answer `deadline_exceeded` for time the earlier ones
spent. That is exactly how `TestDaemonLifecycle/HostRequestedStopLeavesNoProcessBehind` failed
~1 in 20 at ~5.09s on a stop measured at 9ms p50 / 15ms max over 104 runs. A
one-shot rpc whose latency is the subject takes a `DefaultTimeout` child of
`w.Ctx()`.

Per-site overrides get the SAME discipline `HandoverChainTimeout` uses in
`src/daemon/integration/harness`: a NAMED constant with a one-line reason,
never an ad hoc duration at the call site. A restart or adoption step, which
chains a second real `zettel` boot onto the same context, reuses
`HandoverChainTimeout` itself.

### Every external dependency is MOCKED (USER RULING, reverses ruling 4)

Only the systems WE OWN run for real in this suite: `zettel`, the
shim, `shim-store`, `shim-sidecar`. Everything else is mocked, here exactly
as everywhere else in the repo:

- **git** is the SCRIPTED FAKE GIT the daemon harness already installs. No
  real `git`, no real repositories, no hermetic git environment, no
  `NewRealRepo`. `Opts.SkipFakeGit` is never set.
- **the vendor** is the fake SDK. `ZETTEL_FORBID_VENDOR_CALLS=1`.
- **the network** is not used at all. `web-fetch` / `web-search` goldens are
  driven as fake-SDK scenarios like every other scenario.
- no real vendor binaries anywhere.

The merge-queue area asserts merge behavior against scripted fake-git
FIXTURES, exactly the way `src/daemon/integration`'s own merge tests do.

**The git-invocation surface is NOT this suite's.** The git facts —
two-parent `--no-ff` merge commit, landed range, conflicted index and
MERGE_HEAD, revert, worktree prune, porcelain markers, `GIT_DIR` precedence,
version compatibility — are covered by the GIT-CLIENT LEAF's own tests. No
e2e test asserts them.

**TESTS MUST BE FAST.** Anything that would take real wall-clock time
because a real external tool executes is a SPEC ERROR, not a tradeoff.

### Two harness invariants, self-checked before any test runs

Both are silent when broken — neither fails as itself, both fail as a whole
suite of timeouts — so each is checked or resolved ONCE, up front, in one
place.

- **A deploy judges what really runs, and installs nowhere real.** The
  daemon owns deploys (the `Deploy` rpc, and the one deploy every landing on
  its own checkout runs): it builds into staging, judges each running
  process's build against the fresh one BY CONTENT HASH, and installs into
  its checkout (`ZETTEL_CHECKOUT`). A shim's build is the content hash of
  the bundle it was spawned from (`--shim-main`), so the real bundle the
  suite builds is its own identity and nothing has to be pinned for it. Three
  things keep every deploy a world runs honest:
  - **The checkout is the harness's.** A Go world names no checkout, so
    `harness.StartDaemon`'s own throwaway one stands (`checkoutEnv` in
    `main_test.go`): a deploy's install lands there, never over this
    worktree's `src/daemon/bin`, and its fresh elisp build is the one every
    harness `WatchDaemon` stream reports.
  - **The build is fake and stages what runs.** `ZETTEL_DEPLOY_BUILDER`
    names the harness's `DeployBuilder`, which stages the running bundle, the
    served dist and the harness daemon binary (`harness.DeployCurrent`), so a
    deploy decides everything up to date unless a test stages another build
    (`StageDeployBuild(harness.DeployStaleDaemon)` for a handover).
    `ZETTEL_LAUNCHCTL` is a recording fake, so no deploy reaches launchd.
  - **The real services report where the deploy reads.** The store and the
    sidecar write their own build reports into the daemon's lock dir
    (`harness.LockDirFor`), and the fake build stages copies of those very
    binaries (`Opts.ServiceBinaries`, `World.ServiceBinaries` for a daemon
    started by hand over the same state root), so a deploy that should touch
    no service restarts none. A mismatch looks like: a deploy answering
    `restarted` for the store, a fake launchctl invocation, and a store
    restart that waits out its window on `store.sock`.
- **One string per config root.** The sidecar records cursors under the path
  it walked, which is symlink-resolved (`/tmp/... -> /private/tmp/...` on
  macOS), while every cursor poll here prefix-matches a project directory
  derived from the daemon's account roots. `NewWorld` resolves
  `DefaultConfigDir` and `MultiRepoConfigDir` (`resolveConfigRoots`) before
  the roots are handed to the sidecar or read by any test, so the recorded
  path and the polled prefix are the same string. Unresolved, no cursor is
  ever seen to advance and `driveScenarioToCompletion` times out on turns
  that in fact completed and were durably written.

Both helpers are unit-tested in `kit/stack/harness_selftest_test.go`.

### Grep gate

`TestNoE2ESourceHandAuthorsAVendorFileOrAStoreWrite`
(`kit/scans/grepgate_test.go`) fails when any `_test.go` file of this package,
or any file of its harness under `kit/`, contains:

- a call naming a store write verb directly (`WriteBatch`, or any
  `storev1connect` client method whose name is not a `Watch`/`Get`/`Open`
  read) — this suite proves behavior by driving the shim and sidecar, never
  by writing store facts by hand, which is the exact defect
  `E2E-SCENARIO-COVERAGE.md` found in 100% of the deleted suite's rows.
- a literal path write under `os.MkdirAll`/`os.WriteFile`/`os.Create` whose
  path string contains `"CLAUDE_CONFIG_DIR"`, `"/projects/"`, or the
  per-test config-root/spool-root variable names this harness exports — the
  suite's OWN vendor-transcript writes must all come from `--fake` running
  inside the real shim (`src/fake/vendor-files.ts`), never from a test
  hand-authoring a `.jsonl` transcript, which is the exact defect ruling 5
  retired.

It names the offending file and line.

---

## C. The steps, and the crossing each one drives

Eight claims stay here (`docs/optimization/tier-moves/STAY.tsv`, 2026-12-23),
each a crossing between two real processes that no file, fake or in-process
call can hold. Six steps make them, listed in `scenarios_test.go`:

| Step | What crosses |
|---|---|
| `TestTurns/SkillInvocation` | The shim's stream and the sidecar's transcript write one card into the real store under one key, and the page holds that one card with its document. |
| `TestTurns/AChatThreadLivesItsWholeLife` | The daemon files a chat thread with the real learn service, whose graph holds it, and whose search finds it by a word it never says. |
| `TestSubagents/BashDetachedStartAndComplete` | A prompt submitted to the daemon comes back drawn, and the vendor's detached shell writes a spool file the sidecar tails, the store keeps and the daemon draws while the command still runs. |
| `TestDaemonLifecycle/HostRequestedStopLeavesNoProcessBehind` | The daemon's requested stop ends the real shim and frees its two kernel locks, within no spent bound. The fake vendor runs inside the shim, so no vendor process is in it. |
| `TestDaemonLifecycle/ColdGate` | A restarted daemon meets a real shim that refuses to resume cold, draws the conversation from the real store meanwhile, and the clear starts a new session under a rotated identity. |
| `TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing` | A deploy hands a workspace with a running turn, and a free one, from one daemon to its successor under a mounted page. The page first answers a real permission ask and a real question and logs a record that joins the daemon's and the shim's. |

Fifty-three other steps left on 2026-12-23, after the refusals, the accounting,
the slash commands, the file tools, the questions and the MCP tools left on
2026-11-12. `docs/optimization/tier-moves/audit-e2e.tsv` names, for every one,
what it proved and the unit tests that prove it now. `SCENARIO-MATRIX.md` says
what proves each scenario of the mocked vendor.

A new step goes here only by the rule in `AGENTS.md`, "An e2e test proves a
seam between real systems, and nothing else".

---

## C2. Coverage — what this suite measures in the systems it spawns

`go test -cover` on this package would measure nothing worth having: every
system under test is a SEPARATE PROCESS. Coverage therefore comes from
instrumented BUILDS plus per-process output directories, and one knob turns
all of it on: `ZETTEL_E2E_COVERAGE=<dir>`.

**The invocation** is a coverage run of the suite through the daemon:

```
zettel test run -suite e2e -coverage
```

The runner sets `ZETTEL_E2E_COVERAGE` for the suite's packages, runs them
at the roster's parallelism, and its last unit (`testrun coverage-baseline`)
merges every Go counter into the baseline and reports the shim's reach beside
it. The profiles stay in the run's work directory, named in its log.

**How each system is measured**

| System | Instrumented by | Output |
|---|---|---|
| `zettel` | `go build -cover` (harness `MainAt`) | `GOCOVERDIR=<dir>/zettel`, set by `harness.StartDaemon` |
| `shim-store` | `go build -cover` (`goBuildCovered`) | `GOCOVERDIR=<dir>/shim-store`, set at both spawn sites |
| `shim-claude-sidecar` | `go build -cover` (`goBuildCovered`) | `GOCOVERDIR=<dir>/shim-claude-sidecar` |
| the TypeScript shim | `NODE_V8_COVERAGE`, set on the DAEMON and inherited by every shim it spawns (`shimclient.spawnEnv` copies the daemon's environment forward verbatim outside its fixed override set) | `<dir>/shim`, remapped through the bundle's source map |

Reporting: `testrun coverage-baseline` merges every binary's counters, every
tier together, into each Go system's statement coverage; the shim's v8
profiles are rendered by `c8` and summed over `src/shim/claude/**` sources
(`tools/test/runner/internal/cover/shime2e.go`), reported beside the baseline and never
merged into it, since c8's statements are not istanbul's.

**COUNTERS ONLY LAND ON A GRACEFUL EXIT.** The Go runtime writes an
instrumented binary's counters as it leaves through `main`; a SIGKILLed
process writes nothing, and neither does a SIGKILLed `node`. All four systems
install SIGTERM handlers and exit through their own `main`, so:

- the store and the sidecar already leave through SIGTERM (`Store.Stop`,
  `Sidecar.Stop`);
- on a coverage run only, `harness.StartDaemon` registers a teardown that
  SIGTERMs the daemon and then its shims before the usual kill. It is
  registered AHEAD of the warning sweep, so `t.Cleanup`'s
  last-registered-first unwind runs it AFTER that sweep: the sweep reads the
  same log content with coverage as without, and the pass set does not move.
  (Registered the other way round, the graceful shutdown's own error records
  failed two merge-queue tests that pass on every ordinary run.)
- a process a test deliberately SIGKILLs (the cold-gate crash simulation)
  contributes nothing, by design.

**Two things stay unmeasured.**

- `shim-lock` — the SHIM spawns it, so nothing in the harness can hand it a
  `GOCOVERDIR`, and an instrumented Go binary started without one writes a
  warning onto a stderr the shim reads. It is built uninstrumented on purpose.
- the webapp — `webapplayer_e2e_test.go` drives it through its own npm script;
  its coverage belongs to the webapp suite's coverage run (`-suite webapp
  -coverage`).

**One production touch, stated plainly:** `src/shim/claude/build.mjs`
emits an external source map under `SHIM_BUILD_SOURCEMAP=1`, which ONLY the
coverage build sets. Every other build — the deploy path included — is
byte-for-byte what it was, so the bundle's build identity is unchanged.

### Baseline — measured 2026-09-04, with the retired `make -C e2e coverage`, 16-core host

| System | Statement coverage |
|---|---|
| `zettel` | **54.5%** |
| `shim-store` | **60.2%** |
| `shim-claude-sidecar` | **63.7%** |
| shim TypeScript (`src/shim/claude/**` sources, 94 files) | **82.6%** (24926/30182) |

The run: 138 `PASS` records, 59 `SKIP` (Emacs scenarios skip on a host with
no batch Emacs; the webapp-layer tests skip without `src/webapp/node_modules`),
`TestDaemonLifecycle/ColdGate/Clear` failing as it is known to.

A CONTROL run of the same suite WITHOUT coverage recorded the identical
138/59 pass/skip counts and the same known `TestDaemonLifecycle/ColdGate/Clear` failure, so
coverage does not move the pass set. Each of the two full runs also carried
one DIFFERENT extra failure under full-suite load —
`TestHibernateOnIdleCutoff` (coverage run) and
`TestRefusalOrderingDuringHandover` (control run) — each of which passes
repeatedly in isolation both with and without coverage. That is pre-existing
load-dependent flakiness in the suite, not a coverage effect, and it is
reported as such rather than papered over.

---

## F. Open questions — ALL RULED (project lead, 2026-09-02)

SPEC APPROVED. Dispositions, binding on every writer:

1. **Fan-wide-cancel `EXIT=` terminator — CLOSED, not a defect.** Already
   fixed; the regression test pinning it is
   `src/shim/claude/test/fake/scenarios/subagents.test.ts:299`
   ("writes NO EXIT line into a stopped AGENT's spool"). Test #43 is a
   normal green test.

2. **Hook scenario shapes — no ruling needed.** A writer finding the landed
   shape differs from what #77-80 need reports it; it is not a spec defect
   and is never fixed by changing production.

3. **`vendor_start_failed` — NOT DROPPED, and NO new scenario needed.**
   The project lead ruled the arm must be covered. Investigation then
   established from the CONTRACT that a prompt-selected scenario for it is
   structurally impossible, and that no new shim code is required either:

   - `src/proto/src/shim/v1/endpoint_start_session.proto`
     (`StartSessionRequest` / `StartSessionFresh` / `StartSessionResume`)
     carries NO prompt text — only `model`+`permission_mode` (fresh) or
     `vendor_session_id`+`cold_remediation` (resume). `StartSession`
     resolves BEFORE any prompt exists, so there is no text off which a
     scenario could ever be selected. A prompt-selected
     `!vendor-start-failed` would require a new selector field on
     `StartSessionFresh`/`StartSessionResume` — a proto/production change,
     out of scope and unnecessary.
   - The fake SDK ALREADY has the documented lever: the whole-process env
     var `ZETTEL_FAKE_REFUSE=start` (`src/fake/index.ts` lines 124-142,
     which state outright that these arms are "answers to CONTROL CALLS,
     not to a turn", so no scenario prompt can reach them). A `start-once`
     variant refuses only the FIRST StartSession, for retry recovery.
     Existing shim coverage:
     `src/shim/claude/test/integration/session.test.ts:1530-1536`.
   - A whole-process lever is SAFE here because section B brings up one
     daemon + store + sidecar PER TEST: the blast radius is one test's
     world.

   Therefore: test #54 sets `ZETTEL_FAKE_REFUSE=start` on its world's
   shim environment via the harness's extra-shim-env option, and the
   retry-recovery test uses `start-once`. Branch
   `overhaul/shim-e2e-startfail` was opened for a scenario addition and
   then abandoned unused; NO shim change was made.

4. **Compaction-failure terminal shape — deferred to the area writer**, who
   reads `session.ts`'s `COMPACT_FAILED` scenario body rather than guessing.
   Not a contract ambiguity.

5. **Real git — RULED, THEN REVERSED BY THE USER: this suite does NOT use
   real git.** Only the systems we own run for real; every external
   dependency is mocked, git included. See B, "Every external dependency is
   MOCKED". The `SkipFakeGit` seam is withdrawn and nothing may set it; the
   git facts belong to the git-client leaf's own tests.

6. **`context-budget-warning` grounding — future housekeeping**, unchanged.
   MOOT since 2026-10-06: the scenario is retired (owner ruling).

The `#N` numbers above are the tests of this document's first test list, which
git history keeps.

---

## G. Open items for the project lead

- **A response-level failure does not reach the feed as `FeedResponse.error`.**
  (Raised 2026-09-03, observed against the real shim.) For `!max-tokens` the
  shim's own converter settles the block as a failure
  (`shim.convert.stream`: "settling a prose block ... settled=failure") and
  `src/daemon/internal/resolve/feed/response.go`'s `AgentResponse_Failure` case
  builds `FeedResponse.error`, yet the row the feed finally publishes for
  that block does not carry the error arm. `TestMaxTokens` therefore asserts
  the response-level fact the contract states in words — "the text is kept,
  the answer is incomplete" (`src/shim/claude/AGENTS.md:335`) — by
  the KEPT PROSE, and accepts either settled arm. Whether the last upsert of
  the block restates it as settled-success, or the failure never reaches the
  resolver, is the daemon's to determine.

- **An activity row published after its turn's terminal carries no turn id.**
  (Same investigation.) `stampTurn` (`src/daemon/internal/resolve/feed/sink.go`)
  stamps from the turn IN FLIGHT, so a block whose last upsert lands after
  the terminal loses the stamp its earlier upserts had. Any test matching an
  activity row by turn id is therefore racing the upsert order; `TestMaxTokens`
  matches on content instead. Whether a row should be able to lose a stamp it
  once had is a daemon question.

- **`HibernateError.kind.turn_in_flight` is effectively dead.** (Raised
  2026-09-03 by the e2e triage.) The idle sweep short-circuits on its OWN
  freeness pre-check — `if !c.deps.Freeness.Free(ws.ID) { ... "the idle
  session is not free; deferring its hibernation" ... continue }`
  (`src/daemon/internal/drain/sweep.go:64-66`) — BEFORE it ever calls
  `hibernate`, so a session with a turn in flight never receives a Hibernate
  directive and the shim never gets the chance to refuse with
  `turn_in_flight`. No path in the daemon reaches that arm today.
  `TestHibernateOnIdleCutoff` therefore asserts the pre-check's own record.
  Either the daemon should stop pre-checking and let the shim arbitrate (the
  structural answer: one arbiter, not two), or the arm should be retired.

- **The e2e harness must launch the daemon with EXACTLY the argv the Emacs
  launcher builds.** (Raised 2026-09-02 by the elisp daemon-argv landing; NOT
  implemented here.) The launcher now appends `--default-config-dir` and
  `--multi-repo-config-dir` (both expanded) and exports `MULTI_REPO_ROOT`,
  because the daemon's account resolver refuses to build without the two roots
  and exits 2 — which is precisely the defect that reached the user's live
  logs. An e2e harness that builds its own argv is a SECOND spelling of the
  launch contract and can drift from the one that ships; the e2e daemon start
  should derive its argv from the elisp launcher's own builder
  (`zettel-workspace-daemon--argv` in `src/emacs/lisp/daemon.el`, and the account roots in
  `src/daemon/integration/harness/daemon.go`) rather than restating it. Until that
  is settled, the guard against a missing root lives in
  `src/daemon/cmd/zettel/rundaemon_test.go`
  (`TestRunDaemonRefusesBeforeItTouchesTheStateRoot`) and in
  `src/emacs/lisp/test-daemon.el`.
