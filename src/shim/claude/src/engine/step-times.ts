/**
 * engine/step-times.ts — how long each step of one awaited sequence took, for
 * the record that closes it.
 *
 * WHY. A sequence timed only as a whole says that it was slow, never which of
 * its waits was: a turn's start waits behind the shim's own turn, on the
 * transcript, on the store and on the vendor, and 742 ms of one could be any.
 */
export class StepTimes<Step extends string> {
  private readonly beganMs: number;
  private stepFromMs: number;
  private readonly steps: Record<string, number> = {};

  constructor(private readonly nowMs: () => number) {
    this.beganMs = nowMs();
    this.stepFromMs = this.beganMs;
  }

  /** STEP ran from the end of the step before it (or the beginning) until now. */
  ended(step: Step): void {
    const now = this.nowMs();
    this.steps[`${step}_ms`] = now - this.stepFromMs;
    this.stepFromMs = now;
  }

  /** The record's fields: `took_ms`, and `<step>_ms` for each step that ended. */
  fields(): Record<string, number> {
    return { took_ms: this.nowMs() - this.beganMs, ...this.steps };
  }
}
