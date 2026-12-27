// @vitest-environment jsdom
/**
 * THE BOOT WITH NOTHING SUBSTITUTED, AND WITH NO LOGGER ALREADY INSTALLED.
 *
 * `main.test.ts` covers the boot's order and its wiring, and it substitutes
 * the two ends to do so: the wire, and every mount. That is the right shape
 * for what it asserts, and it is exactly why it cannot see the defect this
 * file exists for.
 *
 * THE DEFECT. The canonical `log` methods refuse to emit without an installed sink -- `emit`
 * throws "the webapp logger is not installed" rather than discarding the
 * record -- and two of the boot's own steps log as their first statement:
 * `shellElements` announces the shell it is resolving, and the failure
 * surface announced its mount. Both ran BEFORE `setLogger`, so every real page
 * threw out of `boot` at the one moment that surface was still null: the catch
 * reported through `console.error`, and THE PAGE CAME UP EMPTY AND SILENT --
 * no stream opened, no failure shown, nothing said.
 *
 * Observed in the e2e sandbox against the real daemon before it was fixed:
 * the bundle served and evaluated, the shell's four mount points sat
 * untouched, and a plain `fetch` from inside that same page answered
 * `DaemonHealth` 200 -- so nothing about the environment was wrong.
 *
 * TWO THINGS HID IT FROM EVERY SUITE IN THIS PACKAGE, and this file undoes
 * both:
 *
 *   - `test/setup.ts` installs a logger before EVERY test, reproducing the
 *     invariant `boot` is itself responsible for establishing. So the boot
 *     here takes it back OUT, which is the only way to run the boot against
 *     the state a real page hands it.
 *   - `main.test.ts` mocks the mounts' streams. Nothing here is mocked but
 *     the wire.
 *
 * The page's own shell comes from `index.html` itself, so this cannot drift
 * from the file the daemon serves.
 */
import { beforeAll, describe, expect, it, vi } from "vitest";

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { resolve } from "node:path";

import { pageFocusLeft } from "../src/focus-left.js";
import { resetLoggingForTests } from "../src/log.js";
import { tearDownPage } from "../src/page-teardown.js";
import { restoreDomWritesAfterFile } from "./dom-writes.js";
import { shellHTML } from "./shell-html.js";
import { resetAppModules } from "./fresh-modules.js";
import { trackPageListeners, type ListenerTrack } from "./listener-track.js";

/**
 * THIS FILE'S OWN BOOT BOUND, because its one boot pays for the whole graph.
 *
 * The 850ms unit global is sized for tests that import nothing at run time.
 * The boot here is an `await import("../src/main.js")` — that top-level
 * `void boot()` is the production entry point, so importing it is how a page
 * is booted — which evaluates the entire module graph. Measured over three
 * runs, a file's first evaluation took 661, 678 and 692ms. The
 * coverage-instrumented full graph reached 2170ms in the unified gate and
 * exhausted a three-second bound under later host contention.
 *
 * A coverage run on a contended host exhausted six seconds, so twelve seconds
 * keeps a 2x scheduling margin and leaves the inner two-second failure deadline
 * enough room to print its own diagnostic first. This is a per-site bound,
 * deliberately not a raised global: nothing else in the unit suite imports
 * its subject at run time, and the global stays sized for what it covers.
 */
const BOOT_IMPORT_TIMEOUT_MS = 12_000;

/**
 * Every module `src/main.ts` imports for its value, as specifiers this file
 * can import: its relative, non-type, non-stylesheet imports, read from the
 * entry point's own source.
 */
export function bootImports(source = readFileSync(resolve(process.cwd(), "src/main.ts"), "utf8")): string[] {
  const out: string[] = [];
  for (const m of source.matchAll(/^import\s+(type\s+)?[^;]*?from\s+"([^"]+)";/gms)) {
    const [, typeOnly, path] = m;
    if (typeOnly !== undefined || !path.startsWith(".")) continue;
    // Relative to this file, which sits one level beside src/.
    out.push(`../src/${path}`);
  }
  return out;
}

/** The page address a workspace-addressed page is loaded with. */
const PAGE_ADDRESS = "/?workspace=w-boot-logger&dir=/tmp/w-boot-logger";

/**
 * How long the boot is given to file and re-raise its failure.
 *
 * The boot is asynchronous -- `main.ts` ends in `void boot()` -- so the
 * import returns before the failure path has run. Everything between here
 * and the re-raise is one rejected fetch and a few microtasks, so this is a
 * ceiling on a hang rather than a duration anything is expected to take.
 */
const BOOT_SETTLE_MS = 2000;

/**
 * The boot's failure, once the boot has filed it and re-raised it: the re-raise
 * is scheduled only after the failure sink recorded it (main.ts), so it is the
 * event a test awaits rather than a duration.
 */
async function awaitBootFailure(): Promise<unknown> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const bound = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error(`the boot raised no failure within ${BOOT_SETTLE_MS}ms`)), BOOT_SETTLE_MS);
  });
  try {
    return await Promise.race([firstReRaise, bound]);
  } finally {
    clearTimeout(timer);
  }
}

/**
 * THE RE-RAISE, CAUGHT INSTEAD OF LEAKED.
 *
 * `main.ts` ends in `void boot().catch(err => queueMicrotask(() => { throw err }))`,
 * and that rethrow is deliberate: it re-raises a boot failure as the uncaught
 * error a browser reports, which is the loudness the old synchronous throw
 * had. The boot here is driven to failure ON PURPOSE, so it provokes
 * it — and under vitest an uncaught error is a FAILED RUN, however many
 * assertions passed. `npm test` exited 1 with 3759 tests green.
 *
 * The answer is not to silence it. A test that provokes a re-raise owns it, so
 * the microtask the re-raise is scheduled on is taken over here and the error
 * it carries is captured and ASSERTED — strictly more coverage than the
 * escape, and not one line of production changed. Every other caller's
 * callback still runs on a real microtask.
 */
let reRaised: unknown[] = [];
/** Settles with the boot's first re-raised failure (captureTheReRaise). */
let firstReRaise: Promise<unknown> = new Promise(() => undefined);

function captureTheReRaise(): void {
  const realQueueMicrotask = globalThis.queueMicrotask.bind(globalThis);
  reRaised = [];
  let raised: (err: unknown) => void = () => undefined;
  firstReRaise = new Promise((resolve) => {
    raised = resolve;
  });
  globalThis.queueMicrotask = (callback: () => void): void => {
    realQueueMicrotask(() => {
      try {
        callback();
      } catch (err) {
        reRaised.push(err);
        raised(err);
      }
    });
  };
}

// Compile the composition root's dependency graph during file collection,
// outside every behavioral timeout. The timed import below still evaluates a
// fresh real entry point; this only keeps Vite's transform cost from consuming
// that bound when the run is contending with its worker pool.
//
// THE WARM SET IS READ OFF `main.ts` ITSELF (`bootImports`), never listed by
// hand: a hand list drifted behind the entry point's imports, and every module
// it missed was compiled inside the boot's bound, which a contended full
// run then exhausted.
// Each is imported by its absolute path: vitest resolves an unanalyzable
// (`@vite-ignore`) relative specifier against the importer's root-relative id,
// which clamps one climbing past the webapp root (`../src/../../agent-shim/...`)
// to the root.
await Promise.all(
  bootImports().map((specifier) => import(/* @vite-ignore */ fileURLToPath(new URL(specifier, import.meta.url)))),
);

restoreDomWritesAfterFile();

describe("the boot's warm set", () => {
  it("is every value import of the entry point", () => {
    const got = bootImports(
      'import { a } from "./a.js";\nimport type { B } from "./b.js";\nimport "./c.css";\nimport { d } from "../../e/d.js";\n',
    );
    expect(got).toEqual(["../src/./a.js", "../src/../../e/d.js"]);
  });

  it("finds the entry point's own imports", () => {
    expect(bootImports()).toContain("../src/./sidebar/sidebar.js");
  });
});

/**
 * TAKE THE LOGGER OUT, after ending the page the suites share.
 *
 * A file that ran earlier in this worker may have made the page's listeners
 * (`pageFocusLeft`, `pagePresence`) through the module graph every file
 * shares. Taking that graph's logger out while they still listen, then moving
 * every later file to a fresh graph (`resetAppModules`), left them on the
 * window with no logger, and the next file's window blur threw through one
 * (2026-11-21, a merge gate). Ending the page first disposes them.
 */
function takeTheLoggerOut(): void {
  tearDownPage();
  resetLoggingForTests();
}

describe("taking the logger out", () => {
  it("ends the page first so no listener it made outlives the logger", () => {
    // Arrange
    const before = pageFocusLeft();

    // Act
    takeTheLoggerOut();

    // Assert: the page's focus-left was disposed, and the next ask makes it anew.
    expect(pageFocusLeft()).not.toBe(before);
  });
});

/** What one boot whose daemon does not answer did, read off it once. */
interface FailedBoot {
  /** The first error it re-raised. */
  readonly failure: unknown;
  /** Every error it re-raised. */
  readonly reRaised: unknown[];
  /** Everything it said through `console.error`. */
  readonly said: string;
  /** The window's and the document's listeners it added that its page's teardown did not remove. */
  readonly listenersLeft: string[];
}

/** Boot the real page against a daemon that does not answer, tear it down, and answer what it did. */
async function bootAgainstNoDaemon(): Promise<FailedBoot> {
  const realQueueMicrotask = globalThis.queueMicrotask;
  const realFetch = globalThis.fetch;
  const consoleError = vi.spyOn(console, "error").mockImplementation(() => {});
  let listeners: ListenerTrack | null = null;
  let listenersLeft: string[];
  let failure: unknown;
  let said: string;
  // Everything replaced is replaced INSIDE the try, so a step that throws
  // leaves no later file of this process on this one's globals.
  try {
    captureTheReRaise();
    // OUT, not replaced. A page has no logger; installing one is `boot`'s job.
    takeTheLoggerOut();
    document.body.innerHTML = shellHTML();
    // THE PAGE STATES ITS BUILD off its built entry tag (webapp-build.ts), which
    // the shell's own script tag stands for once built.
    const entry = document.createElement("script");
    entry.setAttribute("type", "module");
    entry.setAttribute("src", "/assets/index-test-webapp-build.js");
    document.body.append(entry);
    window.history.replaceState(null, "", PAGE_ADDRESS);
    // A transport that refuses drives the boot straight to its failure path,
    // which is where the guarantee this file exists for is visible. The
    // subject is what the boot does AROUND its first rpc, not the rpc.
    globalThis.fetch = vi.fn(async () => {
      throw new TypeError("the daemon is not answering in this test");
    });
    resetAppModules();
    listeners = trackPageListeners();
    // `main.ts` boots itself at import time; that top-level call IS the
    // production entry point, so importing it is how a page is booted.
    await import("../src/main.js");
    failure = await awaitBootFailure();
    // A second re-raise would be scheduled on a microtask after the first.
    await Promise.resolve();
  } finally {
    try {
      // The boot's page-lifetime timers and wrapped globals (src/page-teardown.ts),
      // from the module graph the boot ran in: no reset has happened since.
      (await import("../src/page-teardown.js")).tearDownPage();
    } finally {
      // After the page's own teardown, which puts back what the boot wrapped.
      listenersLeft = listeners?.stop() ?? [];
      globalThis.queueMicrotask = realQueueMicrotask;
      globalThis.fetch = realFetch;
      document.body.innerHTML = "";
      // Read before the restore, which forgets the calls.
      said = consoleError.mock.calls.flat().join(" ");
      consoleError.mockRestore();
    }
  }
  return { failure, reRaised: [...reRaised], said, listenersLeft };
}

/**
 * ONE BOOT, FOUR FACTS. Each case below asserts one thing the same failed boot
 * did, and an evaluation of the whole app costs about 0.2 CPU-seconds
 * (measured 2026-12-23), so the page is booted once and each case reads its
 * own fact off the record.
 */
describe("the webapp's boot against a real page", () => {
  let booted: FailedBoot;

  beforeAll(async () => {
    booted = await bootAgainstNoDaemon();
  }, BOOT_IMPORT_TIMEOUT_MS);

  it("files its failure rather than coming up empty and silent", () => {
    expect(String(booted.failure)).toContain("AdoptWebWorkspace");
  });

  it("never fails on the logger's own guard", () => {
    // The specific regression, named. A boot that fails for ANY reason
    // satisfies the test above; this says the reason is never the guard --
    // which is what a reordering would reintroduce, and which the buggy
    // build reported through exactly this console path.
    expect(booted.said).not.toContain("the webapp logger is not installed");
  });

  it("leaves no listener on the window or the document once the page is torn down", () => {
    // The suites share one page, so a booted page's listener left on it
    // fires into every later file (a window blur logged through a logger long
    // gone, 2026-11-21).
    expect(booted.listenersLeft).toEqual([]);
  });

  it("re-raises the failure it drew, rather than ending quietly", () => {
    // The other half of "filed its failure": the record is what the LOG
    // holds, and this is what the BROWSER sees. A boot that filed the failure
    // and then returned normally would leave a page that is broken and
    // healthy to every error reporter pointed at it.
    expect(booted.reRaised.map((err) => String(err))).toEqual([
      expect.stringContaining("AdoptWebWorkspace") as unknown as string,
    ]);
  });
});
