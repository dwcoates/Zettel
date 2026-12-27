/**
 * The page-wide listeners a stretch of a test adds and never removes: every file
 * of an un-isolated run shares one window and one document, so one left on either
 * fires into the files after it.
 */
import { vi } from "vitest";

/** A recording of the listeners added until `stop`. */
export interface ListenerTrack {
  /**
   * End the recording and answer the listeners still standing, each
   * `<target> <event>:<number>`, with ` capture` after one of the capture phase.
   */
  readonly stop: () => string[];
}

/**
 * Records every listener added to TARGET and not removed again, until `stop`,
 * which answers those still on it, each named under NAME.
 */
function trackListeners(name: string, target: Window | Document): ListenerTrack {
  const live = new Set<string>();
  const listenerIds = new WeakMap<object, number>();
  let next = 0;
  // THE PHASE IS PART OF A LISTENER'S IDENTITY, as the DOM has it: a capturing
  // listener removed without its capture flag still stands.
  const key = (type: string, listener: unknown, options: unknown): string => {
    const capture = typeof options === "object" && options !== null ? Reflect.get(options, "capture") === true : options === true;
    return `${name} ${type}:${String(listenerIds.get(listener as object))}${capture ? " capture" : ""}`;
  };
  const realAdd = target.addEventListener.bind(target);
  const realRemove = target.removeEventListener.bind(target);
  const add = vi.spyOn(target, "addEventListener").mockImplementation((type, listener, options) => {
    if (listener !== null && !listenerIds.has(listener)) listenerIds.set(listener, next++);
    live.add(key(type, listener, options));
    realAdd(type, listener, options);
  });
  const remove = vi.spyOn(target, "removeEventListener").mockImplementation((type, listener, options) => {
    live.delete(key(type, listener, options));
    realRemove(type, listener, options);
  });
  return {
    stop: () => {
      add.mockRestore();
      remove.mockRestore();
      return [...live];
    },
  };
}

/** Records the listeners added to the window and to the document. */
export function trackPageListeners(): ListenerTrack {
  const tracks = [trackListeners("window", window), trackListeners("document", document)];
  return { stop: () => tracks.flatMap((track) => track.stop()) };
}
