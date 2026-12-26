/**
 * engine/start-timeline.ts — where one start's time went, step by step.
 *
 * WHY. A start is a chain of awaited steps, some the shim's and some the
 * vendor's, and its record used to time only the last two: which step a slow
 * resume spent its seconds in had to be inferred from the gaps between other
 * records (2026-12-23). Every step ends with {@link StartTimeline.ended}, and
 * the `session started` record carries them all.
 */

/** The steps of a start, in the order they run. A step a start skips has no figure. */
export type StartStep =
  /** Reading the cold gate's facts off the transcript's newest records. */
  | "facts"
  /** Judging the resume: a rollback to empty, the cold gate, its remedy. */
  | "judge"
  /** Both kernel claims and the persisted identity. */
  | "claim"
  /** The one scan of the transcripts, and the repair it may call for. */
  | "repair"
  /** Finding where a rolled-back conversation ends. */
  | "live_end"
  /** Opening the query: the options built, the SDK loaded, and the vendor's process started and held. */
  | "vendor_open"
  /** THE VENDOR'S: its first answer, its own load of the conversation included. */
  | "vendor_live"
  /** Writing the context cuts held until the session had an identity. */
  | "context_cuts"
  /** Waiting for MCP servers to stop connecting, and pushing their status. */
  | "mcp_status"
  /** Reconciling the detached work the store holds. */
  | "live_work"
  /** The cadence, and the model, mode and effort pushes. */
  | "posture"
  /** The conversation's title. */
  | "title";

export class StartTimeline {
  private readonly beganMs: number;
  private stepFromMs: number;
  private readonly steps: Record<string, number> = {};

  constructor(private readonly nowMs: () => number) {
    this.beganMs = nowMs();
    this.stepFromMs = this.beganMs;
  }

  /** STEP ran from the end of the step before it (or the start) until now. */
  ended(step: StartStep): void {
    const now = this.nowMs();
    this.steps[`${step}_ms`] = now - this.stepFromMs;
    this.stepFromMs = now;
  }

  /** How long the start has run. */
  elapsedMs(): number {
    return this.nowMs() - this.beganMs;
  }

  /** The record's fields: `start_ms`, and `<step>_ms` for each step that ran. */
  fields(): Record<string, number> {
    return { start_ms: this.elapsedMs(), ...this.steps };
  }
}
