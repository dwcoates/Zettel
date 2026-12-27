// Refuses a run that did not come through tools/test/background.sh: tests only ever
// run at background priority (see that script and require-background.mjs).
import "../../tools/test/require-background.mjs";
import { defineConfig } from "vitest/config";
import { protobufRuntimeAliases } from "./protobuf-runtime-aliases";
import { viteCacheDir, vitestModuleCacheDir } from "./vite-cache";
import { zettelViteServer } from "../../tools/build/vite-server.mjs";

/**
 * The REAL-WEBKIT suite's config (`npm run test:webkit`), separate from the
 * unit one.
 *
 * These tests drive Playwright's headless WebKit -- the engine the Emacs
 * webview runs -- over the real stylesheet and real modules, for behavior
 * jsdom cannot lay out: the feed's scroll anchoring
 * (test/webkit/anchoring.webkit.test.ts). They run in node, drive the browser
 * themselves, and take seconds rather than milliseconds, so they stay out of
 * `npm test`.
 */
export default defineConfig({
  cacheDir: viteCacheDir,
  server: zettelViteServer,
  resolve: { alias: protobufRuntimeAliases },
  test: {
    fsModuleCachePath: vitestModuleCacheDir,
    environment: "node",
    include: ["test/webkit/**/*.webkit.test.ts"],
    // One WebKit for this process; each file connects to it (browser.ts).
    globalSetup: ["./test/webkit/browser-server.ts"],
    // The files of a process share it, so a page module two of them drive is
    // bundled once (bundle.ts). What a file changes lives in its own pages, which close
    // with its connection.
    isolate: false,
    // The files share one browser and the unit's one core seat.
    maxWorkers: 1,
    // MEASURED, ~3x the healthy max (src/webapp/AGENTS.md "Wait/timeout bounds").
    // A file's browser work -- the bundle, the 120-step pass -- is its
    // `beforeAll`, at most 16.7s at a load average of 26; the tests only read
    // its result.
    hookTimeout: 90_000,
    testTimeout: 850,
  },
});
