// Refuses a run that did not come through tools/test/background.sh: tests only ever
// run at background priority (see that script and require-background.mjs).
import "../../../tools/test/require-background.mjs";
import { defineConfig } from "vitest/config";
import { zettelViteServer } from "../../../tools/build/vite-server.mjs";
import { protobufRuntimeAliases } from "./protobuf-runtime-aliases.js";
import { viteCacheDir, vitestModuleCacheDir } from "./vite-cache.js";

// The generated protobuf TS stubs live at src/proto/gen/ts, outside this
// package. Vite's dev-server fs guard blocks files outside the project
// root by default, so the server serves the Zettel module
// (tools/build/vite-server.mjs) and the relatively-imported stubs load. Their bare `@bufbuild/protobuf` imports resolve to this
// package's own copy through the runtime aliases (protobuf-runtime-aliases.ts).

export default defineConfig({
  resolve: { alias: protobufRuntimeAliases },
  server: zettelViteServer,
  // Out of node_modules, which is a link into the read-only shared store.
  cacheDir: viteCacheDir,
  test: {
    fsModuleCachePath: vitestModuleCacheDir,
    // ONE PROCESS AND ONE MODULE GRAPH PER WORKER, not per file. Isolated,
    // vitest starts a node process for every file and evaluates the shim's
    // modules in each. Sharing is safe only because no file leaves
    // process-wide state for the next: test/worker-hygiene.ts puts back the
    // environment, the clock, the globals and the log sink before every file,
    // and drops a graph that a file reset. AGENTS.md "Unit files share one
    // process and one module graph" says what a file owes the others. A
    // failure that depends on the file order is a leak, fixed in the file or
    // the module that leaks, never by turning isolation back on. Coverage runs
    // pass `--isolate`: istanbul resets a module's counters after each file.
    isolate: false,
    // WORKER COUNT IS CAPPED. Vitest defaults to one worker per CPU, which is
    // a claim on the whole machine; measured on a 16-CPU host that is 2-5 GiB
    // for one run, and several concurrent runs took the box to a load average
    // of 253 and cost a whole Emacs layer run its evidence. This cap keeps one
    // run's vitest from claiming the machine.
    maxWorkers: "50%",
    // The vendor guard keeps every test offline. The log setup installs a
    // deterministic inherited sink for canonical JSON logging assertions.
    setupFiles: ["./test/setup.ts", "./test/log-setup.ts"],
    // EVERY TEMP FILE THIS RUN MAKES lives under one root the run owns and
    // removes (test/run-tmp-root.ts has the measurement): a create in the
    // shared, leak-bloated user temp directory stalled for seconds under the
    // full suite set and timed tests out on nothing else.
    globalSetup: ["./test/run-tmp-root.ts"],
    // The integration suite runs under vitest.integration.config.ts
    // (`npm run test:integration`): it spawns the BUILT bundle, so including it
    // here would make a fresh checkout's `npm test` fail for want of dist/.
    exclude: ["**/node_modules/**", "**/dist/**", "test/integration/**"],
    // Tight on purpose: this suite is pure in-process work (no spawned
    // process, no real vendor, no real store). The observed healthy max
    // across 3,806 tests is ~640ms (test/log.test.ts, a bootstrap-stderr
    // logging test); these are ~3x that, rounded. A unit test or hook
    // hitting this is broken, not slow — raise it only with a measured
    // reason, never to paper over a hang.
    testTimeout: 2_500,
    hookTimeout: 2_500,
    teardownTimeout: 2_500,
    coverage: {
      // ISTANBUL, NOT V8, and the swap is a measurement rather than a taste.
      //
      // `@vitest/coverage-v8@2.1.9` merges the RAW V8 coverage of every
      // test-file window with `mergeProcessCovs` BEFORE remapping it through
      // the source maps, so a module compiled in more than one window loses
      // most of one contributor's counts and which contributor survives
      // depends on which files shared a process. Measured here: five files
      // (src/convert/hooks.ts, src/convert/stream-events.ts,
      // src/convert/tools/cron.ts, src/convert/tools/unmodeled.ts,
      // src/engine/turn.ts) reported different branch counts between two runs
      // of this whole suite that differed only in test-FILE order. The webapp
      // package, which shares more modules across its files, lost far more:
      // its src/scroll.ts read 47.71% of statements in the package report
      // against 100% with only its own test file running.
      //
      // Istanbul instruments at transform time and counts inside the module,
      // so there is nothing to reconstruct afterwards: the same two file
      // orders agreed on all 93 files. `tools/test/coverage-honesty.mjs` at the
      // module root (`npm run coverage:verify`) is the check that keeps it
      // that way, and it depends on a coverage run evaluating the modules once
      // per test file: every coverage run passes `--isolate`, over the
      // `isolate: false` above.
      //
      // The headline number MOVED with the swap, from 99.34% of statements to
      // 98.61%, and the honest figure is the lower one: v8 also credited
      // whole type-only modules (src/proto.ts and its siblings) with 100% of
      // nothing, which istanbul drops for carrying no executable statement.
      provider: "istanbul",
      // A CONFINED CHUNK REPORTS ONLY WHAT IT LOADED. A coverage run cuts the
      // suite into chunks, each confined to its own files' inputs
      // (testrun's ZETTEL_COVERAGE_LOADED_ONLY), and with an `include`
      // set vitest also reads every included file the chunk never loaded, to
      // report it at zero: reads outside the chunk's inputs. So a chunk runs
      // without `include`, and the run's one merge (`--merge-reports`, which
      // no confinement holds) applies it, adding the files no chunk loaded
      // and, through `excludeAfterRemap`, keeping only what `include` and
      // `exclude` name.
      include: process.env.ZETTEL_COVERAGE_LOADED_ONLY === "1" ? undefined : ["src/**/*.ts"],
      excludeAfterRemap: true,
      exclude: [
        "src/**/*.d.ts",
        "src/**/__generated__/**",
        "src/**/*.generated.ts",
      ],
      reporter: ["text", "json", "json-summary", "html"],
    },
  },
});
