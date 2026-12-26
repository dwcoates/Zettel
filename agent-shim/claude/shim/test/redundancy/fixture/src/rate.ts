/** Read while the module loads, and by `priced`. */
const rates: number[] = [2];
if (rates.length === 0) throw new Error("no rates");

let asked = 0;

export function priced(amount: number): number {
  return amount * rates[0];
}

/** How often it was asked since the module loaded. */
export function timesAsked(): number {
  asked += 1;
  return asked;
}

export function tell(done: () => void): void {
  done();
}

export function countedTo(end: number): number {
  let i = 0;
  while (i < end) i += 1;
  return i;
}

/** What it counted, or `other` where the counting failed. */
export function countedOr(end: number, other: number): number {
  try {
    return countedTo(end);
  } catch {
    return other;
  }
}

/** What no case calls. */
export function unused(): string {
  return "unused";
}
