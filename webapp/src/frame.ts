/**
 * frame — THE ONE WAY A PAGE MODULE WAITS FOR THE NEXT ANIMATION FRAME.
 *
 * A module takes its scheduler here BY NAME, and every callback it runs is
 * noted under that name in the page's work ledger (work-ledger.ts), so a stall
 * says which one held the page.
 *
 * Every module that takes a frame scheduler as a seam (so a test can run the
 * frame by hand) defaults it to `pageFrame`: FN runs at the next frame, before
 * it paints, and is handed nothing. The frame's timestamp is dropped on
 * purpose, so no caller comes to depend on an argument its test double never
 * passes.
 *
 * A module drawing into a view that may have no frames at all (an iframe's
 * window, a test host) asks for `viewFrame` instead, and owns the case where
 * it is missing (type-out.ts, bubble/body.ts).
 */
import { pageWork } from "./work-ledger.js";

/** Run FN at the next animation frame. */
export type Frame = (fn: () => void) => void;

/** What a view schedules its frames with, when it has any. */
interface FrameView {
  requestAnimationFrame?: (fn: FrameRequestCallback) => number;
}

/** The page's own frames, each callback noted as the frame work NAME. */
export function pageFrame(name: string): Frame {
  const cause = pageWork.causeOf("frame", name);
  return (fn) => {
    requestAnimationFrame(() => pageWork.run(cause, fn));
  };
}

/** VIEW's frames, noted as `pageFrame`'s are, or undefined when it has none. */
export function viewFrame(view: FrameView, name: string): Frame | undefined {
  const frame = view.requestAnimationFrame?.bind(view);
  if (frame === undefined) return undefined;
  const cause = pageWork.causeOf("frame", name);
  return (fn) => {
    frame(() => pageWork.run(cause, fn));
  };
}

/**
 * THE ONE WAY A MODULE COALESCES A BURST INTO ONE FRAME: answers an ask that
 * runs FN at the next FRAME, once, however many times it is asked before that
 * frame starts. An ask made while FN runs is the next frame's, so FN always
 * reads the newest state at the frame it runs in.
 */
export function oncePerFrame(frame: Frame, fn: () => void): () => void {
  let asked = false;
  return () => {
    if (asked) return;
    asked = true;
    frame(() => {
      asked = false;
      fn();
    });
  };
}
