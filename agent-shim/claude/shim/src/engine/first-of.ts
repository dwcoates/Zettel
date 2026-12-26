/**
 * engine/first-of.ts — waiting for the first of several promises, again and
 * again, when some of them outlive the wait.
 *
 * `Promise.race` LEAKS INTO WHAT OUTLIVES IT. Each race leaves a reaction on
 * every promise it was given, for as long as that promise is pending, and the
 * reaction holds the settled race with its value. A loop that races each
 * message against one long-lived promise therefore keeps every message until
 * that promise settles.
 *
 * Here a promise is entered ONCE ({@link raceEntry}), which registers on it
 * once for good, and every race waits on the entry. An entry has ONE SLOT for
 * the race waiting on it, emptied as that race settles, so no number of races
 * leaves anything behind on a promise that is still pending.
 */

/** How an entered promise settled. */
type Outcome<T> = { readonly kind: "resolved"; readonly value: T } | { readonly kind: "rejected"; readonly error: unknown };

/**
 * A promise that races may wait on any number of times, one race at a time.
 *
 * AN ENTERED PROMISE'S REJECTION IS ALWAYS HANDLED: it is a value here, thrown
 * by the race it wins, so one that rejects after losing its race is never an
 * unhandled rejection.
 */
export interface RaceEntry<T> {
  /** How the promise settled, once it has. */
  outcome: Outcome<T> | undefined;
  /** THE ONE SLOT: the race waiting on this entry now, told how the promise settled. */
  waiter: { settle(outcome: Outcome<T>): void } | undefined;
}

/** Enter `promise`: the one registration on it, however many races wait on the entry. */
export function raceEntry<T>(promise: Promise<T>): RaceEntry<T> {
  const entry: RaceEntry<T> = { outcome: undefined, waiter: undefined };
  const settle = (outcome: Outcome<T>): void => {
    entry.outcome = outcome;
    entry.waiter?.settle(outcome);
  };
  promise.then(
    (value) => settle({ kind: "resolved", value }),
    (error: unknown) => settle({ kind: "rejected", error }),
  );
  return entry;
}

/**
 * Settles as the first of `entries` to settle does; of several settled
 * already, as the first given. It takes no more steps of the microtask queue
 * than `Promise.race` does, and leaves nothing on the entries that lost.
 *
 * An entry another race still waits on is a defect in the caller, and rejects
 * with every slot as it was.
 */
export function firstOf<T extends readonly unknown[]>(
  ...entries: { readonly [K in keyof T]: RaceEntry<T[K]> }
): Promise<T[number]> {
  const field: readonly RaceEntry<T[number]>[] = entries;
  return new Promise((resolve, reject) => {
    if (field.some((entry) => entry.waiter !== undefined)) {
      throw new Error("first-of: a race is already waiting on one of these entries");
    }
    const waiter = {
      settle: (outcome: Outcome<T[number]>): void => {
        for (const entry of field) entry.waiter = undefined;
        if (outcome.kind === "resolved") resolve(outcome.value);
        // THE ERROR IS PASSED ON AS IT CAME, whatever the promise rejected with.
        // eslint-disable-next-line @typescript-eslint/prefer-promise-reject-errors
        else reject(outcome.error);
      },
    };
    const settled = field.find((entry) => entry.outcome !== undefined)?.outcome;
    if (settled !== undefined) {
      waiter.settle(settled);
      return;
    }
    for (const entry of field) entry.waiter = waiter;
  });
}
