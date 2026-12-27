/**
 * timers — the one timer seam: a suite drives what waits on a timer without a
 * real clock, and production hands in the page's own.
 *
 * A module takes the page's timers here BY NAME (`pageTimers`, `pageInterval`,
 * and `pageAfter` in every.ts), and every callback one runs is noted under
 * that name in the page's work ledger (work-ledger.ts), so a stall says which
 * one held the page.
 */
import { asWork } from "./work-ledger.js";

/** Schedule and cancel a one-shot timer. */
export interface Timers {
  setTimeout(fn: () => void, ms: number): number;
  clearTimeout(handle: number): void;
}

/** The page's own one-shot timers, each callback noted as the timer work NAME. */
export function pageTimers(name: string): Timers {
  return {
    setTimeout: (fn, ms) => globalThis.setTimeout(asWork("timer", name, fn), ms) as unknown as number,
    clearTimeout: (handle) => globalThis.clearTimeout(handle),
  };
}

/** Run FN every MS; answers the stop. */
export type Interval = (fn: () => void, ms: number) => () => void;

/** The page's own repeating timer, each run noted as the timer work NAME. */
export function pageInterval(name: string): Interval {
  return (fn, ms) => {
    const handle = globalThis.setInterval(asWork("timer", name, fn), ms);
    return () => globalThis.clearInterval(handle);
  };
}

/** One-shot timers held by key: at most one pending per key. */
export interface KeyedTimers<K> {
  /** Run FN after MS under KEY, replacing any timer KEY already had pending. */
  start(key: K, ms: number, fn: () => void): void;
  /** Cancel KEY's pending timer, if it has one. */
  cancel(key: K): void;
  /** Cancel every pending timer. */
  cancelAll(): void;
  /** Whether KEY has a timer pending. */
  pending(key: K): boolean;
}

/**
 * Keyed one-shot timers on TIMERS. A timer is forgotten the moment it fires,
 * before its function runs, so the function sees its key as no longer pending.
 */
export function createKeyedTimers<K>(timers: Timers): KeyedTimers<K> {
  const handles = new Map<K, number>();
  const cancel = (key: K): void => {
    const handle = handles.get(key);
    if (handle === undefined) return;
    timers.clearTimeout(handle);
    handles.delete(key);
  };
  return {
    start(key, ms, fn) {
      cancel(key);
      handles.set(
        key,
        timers.setTimeout(() => {
          handles.delete(key);
          fn();
        }, ms),
      );
    },
    cancel,
    cancelAll() {
      for (const key of [...handles.keys()]) cancel(key);
    },
    pending: (key) => handles.has(key),
  };
}
