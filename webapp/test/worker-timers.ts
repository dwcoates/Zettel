import { vi } from "vitest";

/**
 * THE WORKER'S OWN TIMERS, put back before every file of an un-isolated run.
 *
 * A file that spies on a timer global WHILE a fake clock is installed, and
 * leaves the spy standing, hands the next files a dead clock: vitest restores
 * every spy when a file ends (`vi.restoreAllMocks()` in its worker), by when
 * the real clock is already back, so the restore writes the uninstalled fake
 * over it. Every later test that awaits a real timer then hangs to its bound
 * (2026-12-22: 31 cases of `login.test.ts` behind `footer.test.ts`).
 *
 * A setup file loads before each test file and after that restore, so putting
 * the timers back there means no file can start on another's clock.
 *
 * A GLOBAL LEFT STUBBED goes first, timer or not: vitest ends no stub with its
 * file, so a case that failed before its own `vi.unstubAllGlobals()` left the
 * stub (a frame that never comes) to every later file, and a stub ended later
 * would write over the timers put back here.
 */
const TIMERS = ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] as const;

type Timers = Array<[name: string, made: PropertyDescriptor]>;

/** Where the worker keeps its timers: modules are evaluated again for each file, the global is not. */
const REAL_TIMERS = Symbol.for("zettel.test.real-timers");

/**
 * Ends every stub of a global, then puts back the worker's timers as they stood
 * at the first call in the worker, before any test file's code ran.
 */
export function restoreWorkerTimers(): void {
  vi.unstubAllGlobals();
  const holder = globalThis as { [REAL_TIMERS]?: Timers };
  holder[REAL_TIMERS] ??= TIMERS.map((name) => [name, Object.getOwnPropertyDescriptor(globalThis, name)!]);
  for (const [name, made] of holder[REAL_TIMERS]) Object.defineProperty(globalThis, name, made);
}
