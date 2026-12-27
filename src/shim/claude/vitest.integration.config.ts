/**
 * vitest.integration.config.ts — the INTEGRATION suite, run on its own.
 *
 * A separate config rather than a second `include` on the unit config, for two
 * reasons that both matter to whoever runs these:
 *
 *   - `npm test` must stay the fast, hermetic unit suite. The integration
 *     suite depends on `pretest:integration` having built the shim, hosted and
 *     as `dist/main.js`, so folding it into `npm test` would make a fresh
 *     checkout's unit run fail for want of a bundle.
 *   - the timeouts are different in kind. A unit test that takes five seconds
 *     is broken; an integration test that starts a whole shim, drives a mocked
 *     vendor through a turn and stands the shim down legitimately takes
 *     longer, and a shared budget would either mask unit-suite regressions or
 *     flake here.
 *
 * `test/setup.ts` is deliberately NOT loaded: it configures the IN-PROCESS
 * vendor guard, and the vendor here runs in the SHIM, hosted or in a process of
 * its own, whose environment the harness gives `ZETTEL_FORBID_VENDOR_CALLS=1`.
 *
 * NO FAIL-FAST. `bail` stays unset so one run reports every failure it found;
 * fixing them one process-restart at a time is what this suite exists to avoid.
 */
// Refuses a run that did not come through tools/test/background.sh: tests only ever
// run at background priority (see that script and require-background.mjs).
import "../../../tools/test/require-background.mjs";
import { defineConfig } from "vitest/config";
import { zettelViteServer } from "../../../tools/build/vite-server.mjs";
import { protobufRuntimeAliases } from "./protobuf-runtime-aliases.js";
import { viteCacheDir, vitestModuleCacheDir } from "./vite-cache.js";

// Same reason as the unit config: the generated protobuf stubs live outside
// this package, and vite's fs guard blocks them unless the server serves the
// Zettel module (tools/build/vite-server.mjs).

export default defineConfig({
  resolve: { alias: protobufRuntimeAliases },
  server: zettelViteServer,
  // Out of node_modules, which is a link into the read-only shared store.
  cacheDir: viteCacheDir,
  test: {
    fsModuleCachePath: vitestModuleCacheDir,
    include: ["test/integration/**/*.test.ts"],
    // One process and one module graph for a worker's files, as the unit config
    // has: each file tears its shims down itself (`releaseShared`), and nothing
    // else of a file outlives it. Coverage runs pass `--isolate`.
    isolate: false,
    // EVERY TEMP FILE THIS RUN MAKES lives under one root the run owns and
    // removes (test/run-tmp-root.ts has the measurement): a create in the
    // shared, leak-bloated user temp directory stalled for seconds under the
    // full suite set and timed tests out on nothing else.
    globalSetup: ["./test/run-tmp-root.ts"],
    // The per-test budget covers a whole shim's start and stand-down. Its
    // figures date from when every shim was a node process of its own.
    //
    // Tight on purpose. The three production windows these tests used to RIDE
    // are now `--fake`-only overrides the harness scales (see
    // `test/integration-support/harness.ts`), so the observed healthy max
    // across 310 tests fell from ~5.14s to ~645ms on a quiet machine
    // (test/integration/session.test.ts, a forced kill spending the whole
    // scaled watcher-conclusion budget).
    //
    // The budget is sized from the CONTENDED max, ~1.55s, and not from that
    // quiet-machine 645ms: its files ran in parallel, each spawning real node
    // processes, so contention was its normal condition rather than an anomaly
    // to size below and flake on. 5s was ~3x that contended max. A test hitting this timeout is hung, not merely slow —
    // raise it only with a new measured reason, never to paper over a hang.
    //
    // RAISED TO 10s, 2026-10-19, on a new measurement. The suite's normal
    // condition is now the merge queue's gate, which runs every suite of the
    // repository at once, not this suite's files alone. Across the 726
    // gate runs archived under $ZETTEL_HOME/state/merge-logs, the 43,386 passing
    // test durations here had p50 481ms, p99 2.3s, p99.9 4.05s and a max of
    // 5.14s, and 31 runs timed a test out at 5s: a restarted-shim keep-alive
    // test that spawns two shims passed at up to 4.7s and failed at 5s. 10s
    // is ~2x that contended max, so a hang still fails fast.
    //
    // Hooks have half the test budget: one only ends the file's shims and
    // removes their directories, far cheaper than any test body.
    testTimeout: 10_000,
    hookTimeout: 5_000,
    teardownTimeout: 10_000,
  },
});
