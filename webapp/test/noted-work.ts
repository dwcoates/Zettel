/**
 * noted-work — which pieces of work a page module noted in the page's ledger
 * (src/work-ledger.ts), so a seam's test reads the name its callback runs under.
 */
import { vi } from "vitest";

import { pageWork } from "../src/work-ledger.js";

/** Every piece run in the page's ledger from now on, as `source:name`, in order. */
export function watchNotedWork(): { readonly noted: string[]; stop(): void } {
  const noted: string[] = [];
  const run = pageWork.run.bind(pageWork);
  const spy = vi.spyOn(pageWork, "run").mockImplementation((cause, fn) => {
    noted.push(pageWork.describe(cause));
    return run(cause, fn);
  });
  return { noted, stop: () => spy.mockRestore() };
}

/** Run ACT; answers each piece it ran in the page's ledger as `source:name`, in order. */
export function notedWork(act: () => void): string[] {
  const watch = watchNotedWork();
  try {
    act();
  } finally {
    watch.stop();
  }
  return watch.noted;
}
