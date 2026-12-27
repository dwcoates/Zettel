/**
 * work-ledger — WHAT THIS PAGE'S MAIN THREAD DID, piece by piece, so a stall
 * can say what caused it.
 *
 * A stall probe only sees that a beat arrived late; it cannot see what ran
 * instead. So every seam that hands work to the main thread notes its piece
 * here: its cause (a SOURCE and a NAME), its start and its length. When a
 * stall is found, `attribute` takes the pieces that overlap the blocked window
 * and answers how long each cause held it, and how long nothing here did.
 *
 *   stream     one frame of a standing stream, by rpc (rpc/streams.ts)
 *   unary      a unary call's answer, from its arrival through the caller's
 *              own handling of it, by rpc (rpc/unary.ts)
 *   frame      an animation-frame callback (frame.ts)
 *   timer      a timer's callback, the shared ticker's included (timers.ts)
 *   observer   a mutation, resize or intersection observer's callback, wrapped
 *              in `asWork` where it is observed
 *   editor     a call Emacs made into the document (host/)
 *   boot       the page's own start, by phase (page-start.ts)
 *   rendering  style, layout and paint after work that drew (render-probe.ts)
 *
 * NOTHING IS COUNTED TWICE. One cause is charged at a time: a piece that runs
 * inside another pauses the outer one, so the ledger holds disjoint stretches
 * and their sum never exceeds the wall time.
 *
 * TWO WAYS A CAUSE IS CHARGED. `run` times one synchronous call. `stand` names
 * the cause of whatever runs OUTSIDE every `run` from now until it is settled:
 * a rendering update, and the continuations a piece leaves to its microtask
 * checkpoint, run no function this page could wrap. A stream's frame is
 * followed by the decoding of the next one that came with it, so that decoding
 * is a stream's: the one whose frame ran last, which on a page is often the view
 * WatchPage handed its frame to and not WatchPage, whose message it is.
 *
 * WHAT IS LEFT OUT, and so reads as unattributed: decoding the first message
 * of a network read, the handlers of the browser's own input events, and what
 * the engine does by itself outside a rendering update (a garbage collection
 * inside a piece is charged to that piece).
 *
 * THE COST IS BOUNDED. The stretches sit in a fixed ring of typed arrays, so
 * noting one allocates nothing, and one the clock reads as no time at all is
 * not stored (WebKit's clock steps by a whole millisecond, so a stored stretch
 * is a millisecond or more and the ring holds seconds of the busiest page).
 * Timing never throws and never changes what the work answers or throws.
 */

/** The kinds of work the page times. */
export type WorkSource = "stream" | "unary" | "frame" | "timer" | "observer" | "editor" | "boot" | "rendering";

/** One cause of main-thread work. */
export interface WorkCause {
  readonly source: WorkSource;
  /** Which one of its source: an rpc's method, a timer's or a phase's name. */
  readonly name: string;
}

/** CAUSE as a record names it: `source:name`, such as `stream:WatchFeed`. */
export function causeLabel({ source, name }: WorkCause): string {
  return `${source}:${name}`;
}

/** What one cause took of a window. */
export interface CauseShare extends WorkCause {
  /** Its time inside the window, milliseconds. */
  readonly ms: number;
  /** How many of its pieces took measurable time inside the window. */
  readonly count: number;
  /** The most any one of those pieces took of the window. */
  readonly longestMs: number;
}

/** What the ledger knows of a window. */
export interface Attribution {
  /** The window's length, milliseconds. */
  readonly windowMs: number;
  /** Every cause that ran inside it, the longest first. */
  readonly causes: readonly CauseShare[];
  /** The part of the window no cause covers. */
  readonly unattributedMs: number;
  /**
   * Whether the ring had already dropped stretches this window may have held,
   * so `unattributedMs` may count work that was in fact timed.
   */
  readonly truncated: boolean;
}

/** How many stretches the ledger keeps: 22 bytes each, about 180KB a page. */
export const LEDGER_CAPACITY = 8_192;

/** No cause at all. */
const NONE = -1;

/** The sources whose work is always a task (or a frame callback) of its own. */
const TASKS: ReadonlySet<WorkSource> = new Set(["frame", "timer", "editor"]);

/**
 * How many microtasks a piece's continuations are followed for. Each async
 * function an answer passes through on its way to the code that draws it costs
 * one, or three when it returns the promise itself.
 */
const CONTINUATION_HOPS = 24;

/**
 * What the count waits on, one microtask a turn. Not `queueMicrotask`: in this
 * page that is how the boot re-raises what ended it (main.ts), and a test reads
 * everything queued there as such.
 */
const SETTLED = Promise.resolve();

/** Told of every piece of work as it ends, with how long it took and everything it ran. */
export interface WorkListener {
  /** PIECE, a `run` of CAUSE, ended. */
  ran(source: WorkSource, ms: number, cause: number, piece: number): void;
  /** PIECE, which stood, was settled. One another replaced is not told. */
  stood(source: WorkSource, ms: number, cause: number, piece: number): void;
}

/** The page's ledger; one per document (`pageWork`). */
export class WorkLedger {
  private readonly causes: WorkCause[] = [];
  private readonly ids = new Map<WorkSource, Map<string, number>>();

  // The ring: stretch I ran cause CAUSE[I], as part of piece PIECE[I], from
  // FROM[I] to UNTIL[I]. Stretches are stored as they end, so both edges
  // only ever grow.
  private readonly from: Float64Array;
  private readonly until: Float64Array;
  private readonly cause: Uint16Array;
  private readonly piece: Uint32Array;
  private stored = 0;

  /** The cause charged now, the piece it belongs to, and since when. */
  private openCause = NONE;
  private openPiece = 0;
  private since = 0;
  /** How many `run`s are on the stack. */
  private depth = 0;
  /** What is charged outside every `run`. */
  private standingCause = NONE;
  private standingPiece = 0;
  private standingSince = 0;
  private pieces = 0;
  /** The standing piece charged for continuations, and the microtasks it has left. */
  private followed = 0;
  private hopsLeft = 0;
  private listener: WorkListener | null = null;

  constructor(
    private readonly now: () => number = () => performance.now(),
    private readonly capacity: number = LEDGER_CAPACITY,
  ) {
    this.from = new Float64Array(capacity);
    this.until = new Float64Array(capacity);
    this.cause = new Uint16Array(capacity);
    this.piece = new Uint32Array(capacity);
  }

  /**
   * The id of the cause NAME of SOURCE, the same for every ask. A seam asks
   * once and keeps it. NAME is one of a set the code bounds, never a value.
   */
  causeOf(source: WorkSource, name: string): number {
    let names = this.ids.get(source);
    if (names === undefined) this.ids.set(source, (names = new Map<string, number>()));
    let id = names.get(name);
    if (id === undefined) {
      id = this.causes.push({ source, name }) - 1;
      names.set(name, id);
    }
    return id;
  }

  /** The cause ID names, as `source:name`. */
  describe(id: number): string {
    return causeLabel(this.causes[id]);
  }

  /** Run FN as a piece of CAUSE; answers what FN answers, and throws what it throws. */
  run<T>(cause: number, fn: () => T): T {
    const began = this.now();
    this.charge(began);
    const source = this.causes[cause].source;
    // A TASK STARTING ends whatever stood before it: a rendering update and a
    // piece's continuations are over before the next task begins. The boot is
    // not: it steps out before it waits, so a call that runs while it stands is
    // one the boot itself made (the editor's calls queued before it).
    if (this.depth === 0 && TASKS.has(source) && this.standing() !== "boot") this.standingCause = NONE;
    const outerCause = this.openCause;
    const outerPiece = this.openPiece;
    const piece = this.nextPiece();
    this.openCause = cause;
    this.openPiece = piece;
    this.depth += 1;
    try {
      return fn();
    } finally {
      const ended = this.now();
      this.charge(ended);
      this.depth -= 1;
      if (this.depth === 0) {
        this.openCause = this.standingCause;
        this.openPiece = this.standingPiece;
      } else {
        this.openCause = outerCause;
        this.openPiece = outerPiece;
      }
      this.listener?.ran(source, ended - began, cause, piece);
    }
  }

  /**
   * Charge CAUSE for whatever runs outside every `run`, from now until it is
   * settled, replaced, or a task begins. PIECE is the one it goes on, a new
   * one by default. Answers the piece to settle.
   */
  stand(cause: number, piece: number = this.nextPiece()): number {
    this.standingCause = cause;
    this.standingPiece = piece;
    this.standingSince = this.now();
    this.openStanding();
    return this.standingPiece;
  }

  /** The source charged for what runs outside every `run` now; null for none. */
  standing(): WorkSource | null {
    return this.standingCause === NONE ? null : this.causes[this.standingCause].source;
  }

  /** End the standing PIECE; one already replaced or ended is left alone. */
  settle(piece: number): void {
    if (this.standingCause === NONE || this.standingPiece !== piece) return;
    const cause = this.standingCause;
    this.standingCause = NONE;
    this.openStanding();
    this.listener?.stood(this.causes[cause].source, this.now() - this.standingSince, cause, piece);
  }

  /**
   * Charge CAUSE for whatever runs in the rest of this microtask checkpoint: a
   * caller's handling of the answer about to reach it, or what PIECE, which
   * just ran, left to its continuations. Never for time spent waiting, since
   * no task runs before the checkpoint ends. Answers the piece it charges.
   */
  standForContinuations(cause: number, piece?: number): number {
    this.followed = this.stand(cause, piece);
    // ONE CHAIN OF MICROTASKS COUNTS for every piece followed in a checkpoint,
    // each starting the count over, so a burst of frames queues no chain each.
    const counting = this.hopsLeft > 0;
    this.hopsLeft = CONTINUATION_HOPS;
    if (!counting) void SETTLED.then(this.hop);
    return this.followed;
  }

  private readonly hop = (): void => {
    this.hopsLeft -= 1;
    if (this.hopsLeft === 0) this.settle(this.followed);
    else void SETTLED.then(this.hop);
  };

  /** Tell LISTENER of every piece as it ends, run or settled; answers the stop. One at a time. */
  onWork(listener: WorkListener): () => void {
    this.listener = listener;
    return () => {
      if (this.listener === listener) this.listener = null;
    };
  }

  /** What held the main thread between FROM and UNTIL (this ledger's clock). */
  attribute(from: number, until: number): Attribution {
    this.charge(this.now());
    const pieces = new Map<number, { cause: number; ms: number }>();
    const oldest = Math.max(0, this.stored - this.capacity);
    let covered = 0;
    let reached = false;
    for (let i = this.stored - 1; i >= oldest; i--) {
      const at = i % this.capacity;
      if (this.until[at] <= from) {
        reached = true;
        break;
      }
      const ms = Math.min(this.until[at], until) - Math.max(this.from[at], from);
      if (ms <= 0) continue;
      covered += ms;
      const piece = pieces.get(this.piece[at]);
      if (piece === undefined) pieces.set(this.piece[at], { cause: this.cause[at], ms });
      else piece.ms += ms;
    }
    const windowMs = Math.max(0, until - from);
    return {
      windowMs,
      causes: this.shares(pieces.values()),
      unattributedMs: Math.max(0, windowMs - covered),
      truncated: !reached && oldest > 0,
    };
  }

  /** PIECES added up by cause, the longest cause first. */
  private shares(pieces: Iterable<{ cause: number; ms: number }>): CauseShare[] {
    const byCause = new Map<number, { ms: number; count: number; longestMs: number }>();
    for (const { cause, ms } of pieces) {
      const share = byCause.get(cause);
      if (share === undefined) {
        byCause.set(cause, { ms, count: 1, longestMs: ms });
        continue;
      }
      share.ms += ms;
      share.count += 1;
      share.longestMs = Math.max(share.longestMs, ms);
    }
    return [...byCause].map(([cause, share]) => ({ ...this.causes[cause], ...share })).sort((a, b) => b.ms - a.ms);
  }

  private nextPiece(): number {
    // Kept to the ring's 32 bits; a piece repeats only four billion later.
    this.pieces = (this.pieces + 1) >>> 0;
    return this.pieces;
  }

  /** Charge the standing cause from now on, when no `run` is on the stack. */
  private openStanding(): void {
    if (this.depth > 0) return;
    this.charge(this.now());
    this.openCause = this.standingCause;
    this.openPiece = this.standingPiece;
  }

  /** Store the open cause's stretch up to NOW, and start the next one there. */
  private charge(now: number): void {
    if (this.openCause !== NONE && now > this.since) {
      const at = this.stored % this.capacity;
      this.from[at] = this.since;
      this.until[at] = now;
      this.cause[at] = this.openCause;
      this.piece[at] = this.openPiece;
      this.stored += 1;
    }
    this.since = now;
  }
}

/** This document's ledger, which every seam notes its work in. */
export const pageWork = new WorkLedger();

/** FN, each call of it noted in the page's ledger as a piece of NAME of SOURCE. */
export function asWork<A extends unknown[], R>(source: WorkSource, name: string, fn: (...args: A) => R): (...args: A) => R {
  const cause = pageWork.causeOf(source, name);
  return (...args) => pageWork.run(cause, () => fn(...args));
}
