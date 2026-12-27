/**
 * engine/fork-point.ts — where a fork of this shim's conversation would end.
 *
 * A FORK CARRIES ONLY FINISHED TURNS (owner ruling, 2026-10-11): a fork taken
 * while a turn is in flight ends just before that turn began. This shim is the
 * only process that has seen every main-thread record of every turn in order —
 * a turn the vendor started on its own included — so it names the point, and
 * the daemon relays it to the child's ForkSession unchanged
 * (src/proto/src/conversation/v1/fork_point.proto).
 *
 * THE POINT IS THE FINAL RECORD OF THE NEWEST CONCLUDED TURN whenever this
 * process concluded one: everything the parent does after that record — a turn
 * in flight, a turn the vendor starts during the fork — lies outside the fork by
 * construction. A shim that has concluded nothing since its resume names the
 * record that resume started from: whatever was written after it, a branch a
 * rollback dropped included, is not part of the fork. With no such record, or
 * with a turn that was already open when the query was resumed, the point is
 * before the opener of the turn in flight. Only an idle conversation that held
 * no record when this shim took it up is forked whole.
 *
 * A ROTATION FORGETS EVERYTHING: a /clear moves the conversation to a new
 * transcript file, and a record of the old one names nothing in the new.
 */
import { bindLog } from "../log.js";

const LOGGER = bindLog("shim.engine.fork-point", { component: "shim-engine-fork-point", operation: "shim.engine.fork_point" });

/** A turn open at the moment a fork point is asked for. */
export interface OpenForkTurn {
  /** The turn's id. */
  readonly turnId: string;
  /** When the turn opened, epoch ms. */
  readonly startedAtMs: number;
  /**
   * The vendor record that opened it, when this shim knows it: a send's
   * prompt uuid, or the first record of a turn the vendor started.
   */
  readonly openerUuid: string | undefined;
}

/** The answer GetForkPoint is built from. THE KIND IS THE EXTENT. */
export type ForkPointAnswer =
  | {
      readonly kind: "whole";
      readonly throughMs: number;
      readonly uninherited: readonly string[];
    }
  | {
      readonly kind: "through_record";
      readonly recordUuid: string;
      readonly throughMs: number;
      readonly uninherited: readonly string[];
    }
  | {
      readonly kind: "before_record";
      readonly recordUuid: string;
      readonly throughMs: number;
      readonly uninherited: readonly string[];
    }
  | {
      readonly kind: "unresolved";
      readonly detail: string;
    }
  | {
      /** The conversation holds no finished turn: a fork of it would carry nothing. */
      readonly kind: "nothing_finished";
      readonly detail: string;
    };

/** The newest concluded turn whose final record this process saw. */
export interface Concluded {
  readonly turnId: string;
  readonly recordUuid: string;
  readonly atMs: number;
}

/** Where the vendor's query took the conversation up. */
export interface Resumed {
  /** The last record of the conversation it resumed. */
  readonly recordUuid: string;
  readonly atMs: number;
}

/**
 * The bookkeeping behind GetForkPoint: the first and last main-thread record of
 * every real turn still open, and the newest concluded turn's final record.
 *
 * Deliberately not a history. Only the newest conclusion is ever asked for, so
 * a turn's records are dropped the moment it concludes.
 */
export class ForkPointTracker {
  private records = new Map<string, { first: string; last: string }>();
  private concluded: Concluded | undefined;
  private resumed: Resumed | undefined;

  /**
   * The conversation is resumed at `atMs`, and `recordUuid` is the last record of
   * what is resumed: the resume's own cut, or its transcript's last record read
   * BEFORE the vendor's process could write one. Absent when there is none.
   *
   * EVERY TURN UP TO IT HAS ENDED, unless one was open across the resume, which
   * {@link point} tells by its start. A turn may have ended only by being cut
   * short with the process that ran it: it is closed as interrupted, and what
   * continues it is a turn of its own, which lies after this record.
   */
  noteResumed(recordUuid: string | undefined, atMs: number): void {
    this.resumed = recordUuid === undefined ? undefined : { recordUuid, atMs };
  }

  /**
   * The conversation was rolled back, and the vendor resumed it at the cut
   * ({@link noteResumed}). What was concluded or written before that may lie in
   * the branch just dropped, so it names no point any more.
   */
  noteRolledBack(): void {
    LOGGER.info(
      { forgotten_point: this.concluded?.recordUuid ?? "", resumed_at: this.resumed?.recordUuid ?? "", open_turns: this.records.size },
      "the fork point moves to the rollback's cut: a turn concluded before it may be one the rollback dropped",
    );
    this.concluded = undefined;
    this.records.clear();
  }

  /** Whether the point of an idle conversation is where its query was resumed. */
  restsWhereResumed(): boolean {
    return this.concluded === undefined && this.resumed !== undefined;
  }

  /**
   * A main-thread conversation record of a REAL turn: a send's prompt, or a
   * vendor record attributed to the turn. A keep-alive's records never come
   * here: they are housekeeping a fork must not end on.
   */
  noteRecord(turnId: string, uuid: string): void {
    if (turnId === "" || uuid === "") return;
    const held = this.records.get(turnId);
    if (held === undefined) {
      this.records.set(turnId, { first: uuid, last: uuid });
      return;
    }
    held.last = uuid;
  }

  /**
   * A record of a REAL turn that the transcript files BEFORE the turn's
   * newest record (a folded join reported after the reply that answered it).
   * It never becomes the turn's last record; it only stands as the turn's
   * first when the turn holds none.
   */
  noteRecordBehind(turnId: string, uuid: string): void {
    if (turnId === "" || uuid === "") return;
    if (!this.records.has(turnId)) this.records.set(turnId, { first: uuid, last: uuid });
  }

  /**
   * A real turn concluded at `atMs`. Its last record becomes the fork point. A
   * turn that wrote no record leaves the previous point standing, which is
   * still the final record of a concluded turn, but moves the instant forward
   * so the turn's own stored rows (its prompt row, its terminal) are inherited.
   */
  noteConcluded(turnId: string, atMs: number): void {
    const held = this.records.get(turnId);
    this.records.delete(turnId);
    if (held !== undefined) {
      this.concluded = { turnId, recordUuid: held.last, atMs };
      return;
    }
    if (this.concluded !== undefined) {
      this.concluded = { ...this.concluded, turnId, atMs };
      return;
    }
    LOGGER.debug(
      { turn_id: turnId, at_ms: atMs },
      "a turn concluded with no main-thread record and none concluded before it; no fork point is named yet",
    );
  }

  /** The first record a turn wrote, when it wrote any. */
  firstRecord(turnId: string): string | undefined {
    return this.records.get(turnId)?.first;
  }

  /** A /clear moved the conversation to a new transcript: nothing named before it is in the new one. */
  reset(reason: string): void {
    this.resumed = undefined;
    if (this.concluded === undefined && this.records.size === 0) return;
    LOGGER.info(
      { reason, forgotten_point: this.concluded?.recordUuid ?? "", open_turns: this.records.size },
      "the fork point is forgotten: the conversation moved to a new transcript",
    );
    this.concluded = undefined;
    this.records.clear();
  }

  /**
   * The point a fork taken now ends at.
   *
   * `open` is every real turn open now, in no meaningful order; `nowMs` bounds
   * the inherited rows of a fork of an idle conversation.
   */
  point(open: readonly OpenForkTurn[], nowMs: number): ForkPointAnswer {
    const uninherited = open.map((turn) => turn.turnId);
    if (this.concluded !== undefined) {
      return {
        kind: "through_record",
        recordUuid: this.concluded.recordUuid,
        throughMs: this.concluded.atMs,
        uninherited,
      };
    }
    if (open.length === 0) {
      return this.resumed === undefined
        ? { kind: "whole", throughMs: nowMs, uninherited }
        : { kind: "through_record", recordUuid: this.resumed.recordUuid, throughMs: nowMs, uninherited };
    }
    const earliest = open.reduce((a, b) => (b.startedAtMs < a.startedAtMs ? b : a));
    // BEFORE THE OPENER WOULD BE THE RECORD FILED JUST AHEAD OF IT, which after a
    // rollback is the dropped branch's last. A turn open across the resume may
    // have written the resumed record itself, so that one is cut at its opener.
    if (this.resumed !== undefined && earliest.startedAtMs > this.resumed.atMs) {
      return { kind: "through_record", recordUuid: this.resumed.recordUuid, throughMs: earliest.startedAtMs, uninherited };
    }
    if (earliest.openerUuid === undefined || earliest.openerUuid === "") {
      return {
        kind: "unresolved",
        detail: `turn ${earliest.turnId} is in flight, no turn concluded since this shim started, and the record that opened it is unknown`,
      };
    }
    return { kind: "before_record", recordUuid: earliest.openerUuid, throughMs: earliest.startedAtMs, uninherited };
  }

  /** The state a detaching shim hands over (engine/carry.ts). */
  carry() {
    return { records: this.records, concluded: this.concluded, resumed: this.resumed };
  }

  /** Take over the state {@link carry} answered in the shim before this one. */
  adopt(carried: ReturnType<ForkPointTracker["carry"]>): void {
    ({ records: this.records, concluded: this.concluded, resumed: this.resumed } = carried);
  }
}
