/**
 * draw-pace — WHEN A PAGE MAY DRAW WHAT ITS STREAMS QUEUED, so it paints and
 * answers input between draws.
 *
 * WHY IT EXISTS. A queue read in one chain of microtasks never gives the
 * event loop back: about 330 pushes of one growing response were drawn whole,
 * one after another, in a single block of 4,351 ms (2026-12-23), and no reader
 * saw any draw but the last. Pushes that wait here are the ones a newer state
 * can still replace (page-streams.ts `FrameDelivery`).
 *
 * A TURN is one stretch of drawing. It begins at the first draw after the
 * page was at rest, and it ends at the next animation frame, before that frame
 * paints. In one turn the whole page draws for `DRAW_BUDGET_MS`, and each
 * queue is drawn once: a queue that ran dry draws what arrives later at the
 * turn's end. So nothing is seen later than before: a push that waits is still
 * drawn ahead of the paint that would have shown it, and the first push after
 * a quiet spell is drawn at once.
 *
 * WHERE NOTHING IS PAINTED THERE IS NO FRAME TO WAIT FOR. WebKit suspends the
 * animation frames of a hidden document, and slows its timers to about one a
 * second, while Emacs can report a page hidden that is still on screen
 * (page-seen.ts). There a turn ends at the next task of the event loop, which
 * nothing throttles. A page macOS has covered still calls itself visible and
 * gets no frames either: the first turn no frame ends is ended by
 * `FRAME_FALLBACK_MS`, and from then on the page's turns end by tasks too,
 * until a frame comes again.
 *
 * AN UNSHOWN PAGE RESTS BETWEEN DRAWS. The host shows one page of many
 * (presence.ts), and 82% of the feed's drawing was on the others (2026-12-23).
 * A queue on such a page, once drawn, is not drawn again for
 * `UNSHOWN_REST_MS`. ONLY ONE STATE RESTS IN A QUEUE: a second frame that did
 * not replace the first ends the rest, since neither is spared by waiting on. So
 * what a resting queue holds is the newest state of the row being written.
 * Drawing it at the end of a long rest costs what drawing it after a short one
 * does, and every state it replaced meanwhile costs nothing.
 *
 * SHOWING THE PAGE ENDS EVERY REST AT ONCE, and the state that rested in each
 * queue is drawn in the show's own turn whatever that turn's budget says: the
 * first frame of a switch holds the page's newest state, and nothing catches up
 * in front of the reader. It is drawn as the unseen page it arrived on would
 * have drawn it (`drawsUnseen`): text a switch finds is whole, not typing itself
 * out.
 *
 * A SHOW NEVER DRAWS A BACKLOG BEFORE ITS FIRST FRAME: the switch waits for
 * that frame. A queue that did not rest (a burst of rows being drawn turn by
 * turn) draws within the budget at the show as anywhere, and the first frame
 * after a show ends no turn: it paints the one drawn at the show, and each
 * frame after it draws one more. A page that was behind when shown says once
 * how far (`onCaughtUp`).
 *
 * ONE QUEUE DRAWS AT A TIME, in the order they asked, so the budget is read
 * again after every row whichever queue drew it, and no queue starves another.
 *
 * A PIECE IS DRAWING NO PUSH ASKED FOR (`nextPiece`): the older rows of a page
 * already open at its tail (feed/feed-view.ts, `placeNextPiece`). It draws in
 * the turn after the one it was asked in, once that turn's queues have drawn
 * what they may, and with what they left of the same budget. A piece always
 * draws at least once, so pushes that fill every turn never hold it up.
 */
import { pageFrame } from "./frame.js";
import { createListeners, type Listeners } from "./listeners.js";
import { createLogger } from "./log.js";
import { perDocument } from "./per-document.js";
import { pagePresence, type Presence } from "./presence.js";
import { pageTimers, type Timers } from "./timers.js";

/**
 * How long one turn draws: half of a 60 Hz frame (16.7 ms), which leaves the
 * other half for the style, layout and paint of what was drawn, and for input.
 * A row's draw is never cut in two, so a turn can pass this by one row.
 */
export const DRAW_BUDGET_MS = 8;

/**
 * How long a turn waits for its animation frame after its last draw: three
 * frames at 60 Hz, so the turn of a page that paints (at 60 Hz, or at the
 * 30 Hz of low power mode) is ended by its frame. It is counted from the draw's
 * END, or a row slower than this would find it due before the frame came.
 */
export const FRAME_FALLBACK_MS = 50;

/**
 * How long a queue on a page the host does not show rests between draws. No
 * reader waits for the end of one, since a show ends it, so it is no bound on
 * anything: it is how often a page nobody sees is drawn while an answer grows.
 */
export const UNSHOWN_REST_MS = 10_000;

/**
 * How long the turn of a show waits for the page's first frame. A late first
 * frame must not let a second turn in ahead of it, so this is no guess at how
 * long that frame takes: a page that paints does so many times a second, and
 * one that has painted nothing for a whole second is treated as painting none.
 */
export const FIRST_FRAME_FALLBACK_MS = 1000;

const log = createLogger("webapp.draw-pace");

/** The clock, frames, timers and tasks the pace runs on, injectable for tests. */
export interface DrawPaceEnv {
  /** Monotonic milliseconds. */
  readonly now: () => number;
  /** Run FN at the next animation frame. */
  readonly frame: (fn: () => void) => void;
  /** Run FN in a later task of the event loop. */
  readonly task: (fn: () => void) => void;
  readonly timers: Timers;
  /** Whether the document says it is visible, so its frames run. */
  readonly visible: () => boolean;
  /** Whether the host shows the page, and its changes. */
  readonly presence: Pick<Presence, "shown" | "onChange">;
  /** Told once when a page that was behind when the host showed it has drawn what waited. */
  readonly onCaughtUp: (caughtUp: ShowCatchUp) => void;
}

/** What a page that was behind when it was shown took to catch up. */
export interface ShowCatchUp {
  /** How many frames waited, over every queue, at the show. */
  readonly frames: number;
  /** How many turns drew until all of them were drawn. */
  readonly turns: number;
  /** Milliseconds from the show to the last of them drawn. */
  readonly ms: number;
}

/** One queue's place in the page's pace. */
export interface DrawPass {
  /** A frame arrived, and WAITING of them now wait in the queue. */
  filled(waiting: number): void;
  /** Resolve when the queue's next frame may be drawn. */
  admitted(): Promise<void>;
  /** Everything that waited was drawn. */
  ranDry(): void;
  /** Draw what waits now without resting first, on an unshown page too: its rest is over. */
  hurry(): void;
  /** The queue is over: every wait resolves, now and from here on. Idempotent. */
  release(): void;
}

/** The page's one pace, shared by every queue on it. */
export interface DrawPace {
  /** Join the pace with one queue; its `release` leaves it. */
  pass(): DrawPass;
  /** Whether a frame waits to be drawn in any queue. */
  behind(): boolean;
  /**
   * Whether the row being drawn now waited on a page the host did not show, so
   * it is drawn as on an unseen page though the reader has just switched in.
   */
  drawsUnseen(): boolean;
  /** Draw everything waiting now, resting for none of it, and resolve once it is drawn. */
  caughtUp(): Promise<void>;
  /**
   * Run DRAW once in the next turn, after the queues' draws of that turn.
   * SPENT says whether the turn's budget is gone: DRAW draws one thing whatever
   * it answers, and asks before each one more. Answers how to take it back.
   */
  nextPiece(draw: (spent: () => boolean) => void): () => void;
  /** End the page's pace: nothing waiting is drawn any more. */
  dispose(): void;
}

/** One turn: when it began, and who waits for its end. */
interface Turn {
  readonly startedAt: number;
  readonly waiting: Listeners<[]>;
  readonly end: () => void;
  /** Whether an animation frame ends it, rather than a task. */
  readonly byFrame: boolean;
  /** Count the wait for the animation frame from here: a draw ended, or a frame came that ends no turn. */
  readonly awaitFrame: () => void;
}

/** A pass, with what the pace itself reads of it. */
interface HeldPass extends DrawPass {
  readonly behind: () => boolean;
  /** How many frames wait in the queue. */
  readonly depth: () => number;
  /** Whether anything in the queue waited while the host did not show the page. */
  readonly waitedUnshown: () => boolean;
  /** The host just showed the page: the state that rested in the queue is drawn in the show's own turn. */
  readonly shownNow: () => void;
  /** The host stopped showing the page. */
  readonly hidden: () => void;
  /** The page ended: take back the wait the queue is in, telling no one. */
  readonly abandon: () => void;
  /** Read again whether the page still rests. */
  readonly recheck: () => void;
  /** Call FN once the queue next runs dry, or is released with DROPPED frames undrawn. */
  readonly onDry: (fn: (dropped: number) => void) => void;
}

/** A pace over ENV. */
export function createDrawPace(env: DrawPaceEnv): DrawPace {
  const passes = new Set<HeldPass>();
  let turn: Turn | null = null;
  let disposed = false;
  /** The queue whose row is being drawn: from its admission until it asks again. */
  let drawing: HeldPass | null = null;
  /** The queues with something to draw this turn, in the order they asked. */
  const line: HeldPass[] = [];
  /** Who waits for the line to move. */
  const inLine = createListeners();

  /** The line moved: whoever waits in it looks again. */
  const moveLine = (): void => {
    inLine.notify();
  };

  /** PASS is no longer in the line. */
  const leaveLine = (pass: HeldPass): void => {
    const at = line.indexOf(pass);
    if (at < 0) return;
    line.splice(at, 1);
    moveLine();
  };

  /** PASS came back from the draw it was admitted for, if it was in one. */
  const drawEnded = (pass: HeldPass): void => {
    if (drawing !== pass) return;
    drawing = null;
    turn?.awaitFrame();
    moveLine();
  };

  /** Whether the page paints what it draws: the host shows it and its document is visible. */
  const paints = (): boolean => env.presence.shown() && env.visible();
  let painted = paints();
  let shown = env.presence.shown();
  /** Whether the page has begun to paint and its first frame has not come yet. */
  let owesFirstFrame = false;
  /** Whether an animation frame has been asked for and has not come yet. */
  let frameAsked = false;
  /** Whether a turn ran out waiting for a frame, and none has come since. */
  let framesStopped = false;

  /** Ask to be told of the next animation frame. */
  const askFrame = (): void => {
    if (frameAsked) return;
    frameAsked = true;
    env.frame(frameCame);
  };

  /** An animation frame came: it ends the turn standing, unless it is a show's first. */
  function frameCame(): void {
    frameAsked = false;
    framesStopped = false;
    const first = owesFirstFrame;
    owesFirstFrame = false;
    if (turn === null || !turn.byFrame) return;
    if (first) {
      askFrame();
      turn.awaitFrame();
      return;
    }
    turn.end();
  }

  /** The catching up under way since the last show, if the page was behind at it. */
  let catchUp: { turns: number; lastTurn: Turn | null } | null = null;

  /** The host just showed the page: account for what waits, if anything does. */
  const beginCatchUp = (): void => {
    const owing = new Set([...passes].filter((pass) => pass.behind()));
    if (owing.size === 0) return;
    const shownAt = env.now();
    let frames = 0;
    const begun: NonNullable<typeof catchUp> = { turns: 0, lastTurn: null };
    catchUp = begun;
    for (const pass of owing) {
      pass.shownNow();
      const waited = pass.depth();
      frames += waited;
      pass.onDry((dropped) => {
        owing.delete(pass);
        // A queue that ended with frames undrawn did not catch up, and is no
        // part of the account.
        if (dropped > 0) frames -= waited;
        // A page hidden again meanwhile did not catch up: its next show counts anew.
        if (owing.size > 0 || catchUp !== begun) return;
        catchUp = null;
        if (frames === 0) return;
        env.onCaughtUp({ frames, turns: begun.turns, ms: env.now() - shownAt });
      });
    }
  };

  const stopFollowing = env.presence.onChange(() => {
    if (paints() !== painted) {
      painted = !painted;
      owesFirstFrame = painted;
      framesStopped = false;
      // A TURN ENDS AS IT BEGAN, by a frame or by a task, so one begun under
      // the other state ends here: the show's own turn is a fresh one.
      turn?.end();
      if (painted) askFrame();
    }
    if (env.presence.shown() !== shown) {
      shown = !shown;
      catchUp = null;
      if (shown) beginCatchUp();
      else for (const pass of passes) pass.hidden();
    }
    for (const pass of [...passes]) pass.recheck();
  });

  /** The turn standing now, begun here when none stands. */
  const currentTurn = (): Turn => {
    if (turn !== null) return turn;
    let fallback: number | null = null;
    const byFrame = painted && !framesStopped;
    const awaitFrame = (): void => {
      if (!byFrame) return;
      if (fallback !== null) env.timers.clearTimeout(fallback);
      fallback = env.timers.setTimeout(
        () => {
          framesStopped = true;
          owesFirstFrame = false;
          begun.end();
        },
        owesFirstFrame ? FIRST_FRAME_FALLBACK_MS : FRAME_FALLBACK_MS,
      );
    };
    const begun: Turn = {
      startedAt: env.now(),
      waiting: createListeners(),
      end: () => {
        if (fallback !== null) env.timers.clearTimeout(fallback);
        fallback = null;
        // A task that comes once the page's presence ended its turn ends nothing.
        if (turn !== begun) return;
        turn = null;
        begun.waiting.notify();
      },
      byFrame,
      awaitFrame,
    };
    turn = begun;
    awaitFrame();
    if (byFrame) askFrame();
    else env.task(begun.end);
    return begun;
  };

  /** Whether TURN's budget is gone. */
  const spent = (of: Turn): boolean => env.now() - of.startedAt >= DRAW_BUDGET_MS;

  /**
   * AFTER THE QUEUES BY CONSTRUCTION. The end of a turn wakes every queue, and
   * they draw in the microtasks of the callback that ended it. The piece is a
   * callback of its own, asked for after that one: the same frame's next one
   * (`currentTurn` asks for its frame first), or the task after the turn's end
   * where no frame comes. Microtasks run out between two callbacks.
   */
  const nextPiece = (draw: (spent: () => boolean) => void): (() => void) => {
    if (disposed) return () => undefined;
    let over = false;
    let askedIn: Turn;
    /** Have RUN called once the turn standing now is over. */
    const arm = (): void => {
      const standing = currentTurn();
      askedIn = standing;
      if (standing.byFrame) env.frame(run);
      standing.waiting.add(() => {
        if (!painted || framesStopped) env.task(run);
        else if (!standing.byFrame) env.frame(run);
      });
    };
    const run = (): void => {
      if (over || disposed) return;
      // A show's first frame ends no turn, and paints before anything more is drawn.
      if (turn === askedIn || owesFirstFrame) {
        arm();
        return;
      }
      over = true;
      const own = currentTurn();
      draw(() => spent(own));
      own.awaitFrame();
    };
    arm();
    return () => {
      over = true;
    };
  };

  const createPass = (): HeldPass => {
    let behind = false;
    let depth = 0;
    let released = false;
    let hurried = false;
    /** Whether a frame was drawn since the queue last ran dry. */
    let drew = false;
    /** The turn the queue ran dry in: it draws nothing more in that one. */
    let dryIn: Turn | null = null;
    let restUntil = Number.NEGATIVE_INFINITY;
    let waitedUnshown = false;
    /** Whether the queue owes the show's turn the state that rested in it, whatever the budget. */
    let owed = false;
    /** The wait the queue is in, if it is in one: end it, or take it back. */
    let waiting: { readonly end: () => void; readonly disarm: () => void } | null = null;
    let onDry: ((dropped: number) => void)[] = [];

    /** Wait until ARM's wake is called; ARM answers how to take it back. */
    const wait = (arm: (wake: () => void) => () => void): Promise<void> =>
      new Promise<void>((resolve) => {
        const end = (): void => {
          waiting = null;
          disarm();
          resolve();
        };
        const disarm = arm(end);
        waiting = { end, disarm };
      });

    /** Wait to be told by one of WAKES. */
    const waitIn = (wakes: Listeners<[]>): Promise<void> => wait((end) => wakes.add(end));

    const tellDry = (): void => {
      const dropped = depth;
      behind = false;
      depth = 0;
      waitedUnshown = false;
      owed = false;
      const told = onDry;
      onDry = [];
      for (const fn of told) fn(dropped);
    };

    const pass: HeldPass = {
      behind: () => behind,
      depth: () => depth,
      waitedUnshown: () => waitedUnshown,
      shownNow() {
        owed = !hurried;
      },
      hidden() {
        if (behind) waitedUnshown = true;
        if (depth > 1) pass.hurry();
      },
      recheck: () => waiting?.end(),
      abandon: () => waiting?.disarm(),
      onDry: (fn) => {
        onDry.push(fn);
      },
      filled(waiting) {
        if (released) return;
        behind = true;
        depth = waiting;
        if (env.presence.shown()) return;
        waitedUnshown = true;
        if (depth > 1) pass.hurry();
      },
      async admitted() {
        drawEnded(pass);
        while (!released) {
          if (disposed) {
            // Nothing ends this wait but the queue's own release.
            await waitIn(createListeners());
            continue;
          }
          const rest = hurried || env.presence.shown() ? 0 : restUntil - env.now();
          if (rest > 0) {
            leaveLine(pass);
            await wait((end) => {
              const timer = env.timers.setTimeout(end, rest);
              return () => env.timers.clearTimeout(timer);
            });
            continue;
          }
          const standing = currentTurn();
          if (standing === dryIn) {
            await waitIn(standing.waiting);
            continue;
          }
          if (!line.includes(pass)) line.push(pass);
          if (drawing !== null || line[0] !== pass) {
            await waitIn(inLine);
            continue;
          }
          if (!owed && spent(standing)) {
            await waitIn(standing.waiting);
            continue;
          }
          owed = false;
          line.shift();
          drawing = pass;
          drew = true;
          depth -= 1;
          if (catchUp !== null && catchUp.lastTurn !== standing) {
            catchUp.lastTurn = standing;
            catchUp.turns += 1;
          }
          return;
        }
      },
      ranDry() {
        drawEnded(pass);
        if (drew) {
          drew = false;
          dryIn = turn;
          restUntil = env.now() + UNSHOWN_REST_MS;
        }
        hurried = false;
        depth = 0;
        tellDry();
      },
      hurry() {
        hurried = true;
        waiting?.end();
      },
      release() {
        released = true;
        passes.delete(pass);
        drawEnded(pass);
        leaveLine(pass);
        waiting?.end();
        tellDry();
      },
    };
    return pass;
  };

  return {
    pass() {
      const pass = createPass();
      passes.add(pass);
      return pass;
    },
    behind: () => [...passes].some((pass) => pass.behind()),
    drawsUnseen: () => drawing?.waitedUnshown() === true,
    async caughtUp() {
      const late = [...passes].filter((pass) => pass.behind());
      await Promise.all(
        late.map(
          (pass) =>
            new Promise<void>((resolve) => {
              pass.onDry(() => resolve());
              pass.hurry();
            }),
        ),
      );
    },
    nextPiece,
    dispose() {
      stopFollowing();
      // A PAGE THAT ENDED DRAWS NOTHING (page-teardown.ts), so every wait is
      // taken back with no one told: its turn, its rest and its place in line.
      disposed = true;
      const standing = turn;
      turn = null;
      standing?.end();
      for (const pass of passes) pass.abandon();
      passes.clear();
    },
  };
}

/** Run FN in a later task: a message's, which a hidden document's throttling leaves alone. */
export function nextTask(fn: () => void): void {
  const { port1, port2 } = new MessageChannel();
  port1.onmessage = () => {
    port1.close();
    fn();
  };
  port2.postMessage(null);
}

/** The pace of each page, keyed by its document: one per page. */
const paceOf = perDocument(
  (doc) =>
    createDrawPace({
      now: () => performance.now(),
      frame: pageFrame("draw-pace"),
      task: nextTask,
      timers: pageTimers("draw-pace"),
      visible: () => doc.visibilityState === "visible",
      presence: pagePresence(),
      onCaughtUp: ({ frames, turns, ms }) => {
        log.info("the page was behind when it was shown and has caught up", {
          operation: "page.show-caught-up",
          context: { frames, turns, ms: Math.round(ms * 10) / 10 },
        });
      },
    }),
  (pace) => pace.dispose(),
);

/** The draw pace of this page: one per page (per document), made on first use. */
export function pageDrawPace(): DrawPace {
  return paceOf(document);
}
