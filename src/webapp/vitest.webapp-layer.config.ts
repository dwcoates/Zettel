// Refuses a run that did not come through tools/test/background.sh: tests only ever
// run at background priority (see that script and require-background.mjs).
import "../../tools/test/require-background.mjs";
import { defineConfig } from "vitest/config";
import { protobufRuntimeAliases } from "./protobuf-runtime-aliases";
import { viteCacheDir, vitestModuleCacheDir } from "./vite-cache";
import { zettelViteServer } from "../../tools/build/vite-server.mjs";

/**
 * COVERAGE, IN A COVERAGE RUN ONLY: the Go step hands this child a directory
 * of its own under the run's coverage root (tests/e2e/kit/webapplayer.go), and
 * testrun's baseline merges the report with the webapp's other tiers. Unset,
 * nothing here changes the run.
 *
 * ISOLATED, TOO: the istanbul provider snapshots and resets each module's
 * counters at the end of every file, and un-isolated a module an earlier file
 * loaded reports nothing for a later one (vitest.config.ts's coverage note;
 * tools/test/coverage-honesty.mjs).
 */
const COVERAGE_DIR = process.env.ZETTEL_WEBAPP_LAYER_COVERAGE;

/**
 * THE WEBAPP E2E LAYER — the real app against the REAL daemon.
 *
 * The third and last vitest project in this package, and the only one that
 * does not start its own server. The Go cross-system e2e world
 * (`tests/e2e/webapplayer_e2e_test.go`) owns the whole quartet's lifecycle — real
 * store, real sidecar, real `zettel`, real shim over the fake SDK — and
 * launches this project as a child process with the daemon's loopback address
 * in the environment. See `tests/e2e/WEBAPP-LAYER-SPEC.md` for why lifecycle lives
 * there and not here (there is exactly ONE bring-up definition, and it is
 * `NewWorld`).
 *
 * So `npm run test:webapp-layer` on its own is NOT a way to run this: with no
 * daemon handed to it, `test/webapp-layer/real-daemon.ts` throws and names the
 * `go test` invocation that does. A run that found no daemon must never look
 * like a pass.
 *
 * ZETTEL_FORBID_VENDOR_CALLS is set as the same standing tripwire the
 * fake-daemon integration project sets: the vendor in this chain is the fake
 * SDK inside the real shim, and a component that reached for a network vendor
 * would find the flag.
 */
export default defineConfig({
  // OUT OF `node_modules`, WHICH IS A READ-ONLY SYMLINK IN THE E2E SANDBOX
  // AND A GARBAGE-COLLECTED SHARED TREE ON THE HOST. Vite's default
  // `cacheDir` is `node_modules/.vite`; see vite-cache.ts for the whole
  // account, and test/vite-cache.test.ts for the check that keeps every
  // config in this package on it.
  cacheDir: viteCacheDir,
  server: zettelViteServer,
  resolve: { alias: protobufRuntimeAliases },
  test: {
    fsModuleCachePath: vitestModuleCacheDir,
    environment: "jsdom",
    // THIS LAYER'S OWN SETUP, AND NOT THE SHARED `test/setup.ts`.
    //
    // The shared setup reproduces production's "a logger is installed before
    // any runtime work" invariant in a `beforeEach`, which is right for a
    // suite that mounts inside `it`. This layer mounts ONCE per file in
    // `beforeAll`, so that hook lands AFTER the mount and REPLACES whatever
    // logger the mount installed — including production's real forwarding
    // sink, and including the session identity the page had bound
    // (`resetLoggingForTests` clears it). A file that opts into forwarding
    // would then forward nothing from its second test onwards.
    //
    // `test/webapp-layer/setup.ts` makes the same invariant hold one hook
    // earlier and leaves the mount's logger alone, so it is the whole setup
    // here.
    //
    // `test/setup-shared-integration.ts` is the per-FILE hygiene the
    // un-isolated integration run uses (the real clock back, an empty page),
    // which this layer needs for the same reason (`isolate: false` below).
    setupFiles: ["./test/setup-shared-integration.ts", "./test/webapp-layer/setup.ts"],
    // `.layer.test.ts`, NOT every `*.test.ts` in the directory: the layer's
    // helpers live here too, and a unit test OF a helper (test/webapp-layer/
    // drive.test.ts) must run in the fast unit suite, where there is no daemon
    // to demand. The suffix is the same one the Go scenario-matrix check reads
    // the directory by (tests/e2e/kit/scans/scenariomatrix_test.go, deriveWebappCoverage).
    include: ["test/webapp-layer/**/*.layer.test.ts"],
    // ONE WORKER, SHARED: a second file run in the same child reuses the app's
    // evaluated module graph. Sharing is safe for the same reasons as the
    // integration run's: each file starts from a clean page and the real clock
    // (test/setup-shared-integration.ts) and stops the app it mounts.
    isolate: COVERAGE_DIR !== undefined,
    ...(COVERAGE_DIR === undefined
      ? {}
      : {
          coverage: {
            enabled: true,
            provider: "istanbul" as const,
            reporter: [["json", { file: "run-1.json" }]] as [["json", { file: string }]],
            reportsDirectory: COVERAGE_DIR,
            clean: false,
          },
        }),
    env: { ZETTEL_FORBID_VENDOR_CALLS: "1" },
    css: true,
    // NOT WIDENED FROM THE INTEGRATION PROJECT. 900ms is the measured bound
    // there (slowest healthy integration file: 274.8ms, ~3x) and it stays the
    // global here, because most of what this layer asserts is still DOM
    // drawing that has already arrived. The two things that genuinely cost
    // real process time — booting the app against the real daemon, and
    // driving a real turn through the real shim/store/sidecar — take their own
    // per-site budget with a stated reason at the site, never a raised
    // global.
    testTimeout: 900,
    hookTimeout: 900,
    // ONE WORLD, ONE PAGE AT A TIME. The Go driver hands this child a single
    // daemon and a single registered workspace; two files mounting the same
    // page against it in parallel would interleave their DOM and their
    // adoption. Serial is a correctness requirement here, not a speed
    // tradeoff.
    fileParallelism: false,
  },
});
