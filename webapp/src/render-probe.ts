/**
 * render-probe — HOW LONG THE PAGE'S STYLE, LAYOUT AND PAINT TOOK, noted in the
 * work ledger (work-ledger.ts) as `rendering`.
 *
 * No function of the page runs while the engine renders, so the probe times it
 * from outside, by posting itself messages, each a task of its own delivered
 * once the engine's work due before it is done. WebKit renders in two places,
 * and the probe brackets both:
 *
 *   - after a piece of work that changed the page outside a frame, WebKit
 *     styles it in one task and lays it out in the next, BEFORE the frame's
 *     callbacks;
 *   - after a frame's callbacks, it lays out what they changed and paints.
 *
 * TWO MESSAGES, ONE AFTER THE OTHER, because the first can arrive between the
 * style and the layout: it did, with 18ms of style done and 121ms of layout
 * still to come (2026-12-23). The layout is due by then, and WebKit was seen to
 * run what is due before it delivers a message posted later, never promised to:
 * test/webkit/stall-cause.webkit.test.ts holds it.
 *
 * So the ledger's standing cause is `rendering` from the end of such a piece's
 * microtasks, and from the end of a frame's last callback, until the messages
 * arrive. What a piece leaves to its microtasks is still its own
 * (`standForContinuations`), since the engine renders only after them.
 * Whatever the ledger times inside (a resize observer's callback) is that
 * work's. The messages are counted from the last piece that ended, so the
 * stretch always ends after the last one's rendering.
 *
 * ONE INEXACTNESS: a task the ledger does not know that slips in before the
 * messages, and their own delivery, count as rendering.
 *
 * ONLY A PAGE THAT WORKED IS MEASURED. A frame callback the page ran anyway is
 * measured where it is. Any other piece of work also asks for ONE frame, the
 * one its changes are painted in, but a timer's tick too short for the clock
 * to see, so an idle page schedules nothing.
 * A page whose frames are suspended leaves that one ask standing.
 *
 * WHAT IS MISSED: the rendering after work that leaves no piece at all, which
 * is an input handler or such a tick whose change no observer of the page saw.
 */
import { pageWork, type WorkLedger } from "./work-ledger.js";

/** What the probe schedules with, injectable for tests. */
export interface RenderProbeEnv {
  /** Run FN at the next animation frame, before it renders. */
  readonly frame: (fn: () => void) => void;
  /** Run DELIVERED in a task of its own, once per `post`; answers the poster and the close. */
  readonly messages: (delivered: () => void) => { post: () => void; close: () => void };
}

/** The page's own frames, and a message channel to itself. */
const PAGE_ENV: RenderProbeEnv = {
  // Off the ledger, unlike frame.ts: the probe's own callback is no work.
  frame: (fn) => {
    requestAnimationFrame(() => fn());
  },
  messages: (delivered) => {
    const { port1, port2 } = new MessageChannel();
    port1.onmessage = () => delivered();
    return {
      post: () => port2.postMessage(null),
      close: () => {
        port1.close();
        port2.close();
      },
    };
  },
};

/**
 * A timer's piece is measured past this many milliseconds: WebKit's clock steps
 * by one, so a tick that took no time can read as one. Every other source runs
 * only when something happened to the page, and is always measured.
 */
const TICK_MS = 1;

/** The messages that must follow a piece, one after the other, for its style and then its layout to be over. */
const MESSAGES = 2;

/** Measure the rendering after the work LEDGER sees; answers the stop. */
export function installRenderProbe(ledger: WorkLedger = pageWork, env: RenderProbeEnv = PAGE_ENV): () => void {
  const rendering = ledger.causeOf("rendering", "update");
  // The standing pieces this probe owns: the rendering, and the continuations
  // of the piece before it.
  let piece = 0;
  let followed = 0;
  let frameAsked = false;
  let messageOut = false;
  // How many messages are still to be posted before the last piece's rendering is over.
  let toPost = 0;
  let stopped = false;
  const post = (): void => {
    messageOut = true;
    toPost -= 1;
    channel.post();
  };
  const channel = env.messages(() => {
    messageOut = false;
    if (toPost > 0) post();
    else ledger.settle(piece);
  });
  /** Settle the charge once the engine has rendered what ran until now. */
  const awaitRendering = (): void => {
    // A message already out was posted before this piece ended, and counts for nothing.
    toPost = MESSAGES;
    if (!messageOut) post();
  };
  const askFrame = (): void => {
    if (frameAsked) return;
    frameAsked = true;
    env.frame(() => {
      frameAsked = false;
      if (stopped) return;
      awaitRendering();
      piece = ledger.stand(rendering);
    });
  };
  const stopListening = ledger.onWork({
    ran(source, ms, cause, ended) {
      const draws = source !== "timer" || ms > TICK_MS;
      // A TICK BETWEEN THE WORK AND ITS RENDERING ended the charge, as any task
      // does, though the rendering is still to come: the message says when.
      if (!draws && !messageOut) return;
      const standing = ledger.standing();
      // AN OBSERVER RUNS INSIDE OTHER WORK, a rendering update or a piece's
      // continuations, whose charge goes on after it; so does the boot's.
      const inside = source === "observer" && standing !== null;
      if (!inside && standing !== "boot") followed = ledger.standForContinuations(cause, ended);
      if (!draws) return;
      if (!inside) awaitRendering();
      if (source !== "frame") askFrame();
    },
    stood(source, _ms, cause, ended) {
      if (source === "rendering") return;
      if (ended === followed) {
        piece = ledger.stand(rendering);
        return;
      }
      awaitRendering();
      askFrame();
      // A PHASE OF THE BOOT leaves microtasks as a piece does; an answer's
      // handling was followed through its own.
      if (source === "boot") followed = ledger.standForContinuations(cause, ended);
      else piece = ledger.stand(rendering);
    },
  });
  return () => {
    stopped = true;
    stopListening();
    ledger.settle(piece);
    ledger.settle(followed);
    channel.close();
  };
}
