/**
 * THE REGISTRY OF FIXTURE ROWS' ORDER KEYS, apart from the rows themselves
 * (feed-order.ts).
 *
 * IT IMPORTS NOTHING, ON PURPOSE. test/setup.ts resets it before every test, so
 * whatever this file imports is an input of every test file of the package.
 * While the setup reached the registry through feed-order.ts, a file that draws
 * nothing was keyed on every message a feed row can hold, 556 with the logger's
 * (2026-12-26).
 */
const minted = new Map<string, string>();

/** The order key of the fixture row ID: minted on first sight, then kept. */
export function orderKeyOf(id: string): string {
  let key = minted.get(id);
  if (key === undefined) {
    key = `k${minted.size.toString().padStart(8, "0")}`;
    minted.set(id, key);
  }
  return key;
}

/** Forget every minted key. Called before every test. */
export function resetOrderKeys(): void {
  minted.clear();
}
