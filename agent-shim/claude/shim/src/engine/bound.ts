/**
 * engine/bound.ts — one bound on one call: the wait ends at the call's answer
 * or at the bound, whichever is first.
 */
import { BoundExceededError } from "./start-failure.js";

/**
 * WORK's answer, or a {@link BoundExceededError} naming CALL once BOUND_MS
 * passes without one. A bound of zero or less is no bound. The work itself is
 * not cancelled: the vendor's control calls offer no cancel.
 */
export function withinBound<T>(work: Promise<T>, boundMs: number, call: string): Promise<T> {
  if (boundMs <= 0) return work;
  return new Promise<T>((resolve, reject) => {
    const handle = setTimeout(() => {
      reject(new BoundExceededError(call, boundMs));
    }, boundMs);
    if (typeof (handle as { unref?: () => void }).unref === "function") {
      (handle as { unref: () => void }).unref();
    }
    work.then(
      (value) => {
        clearTimeout(handle);
        resolve(value);
      },
      (err: unknown) => {
        clearTimeout(handle);
        reject(err instanceof Error ? err : new Error(String(err)));
      },
    );
  });
}
