/**
 * uncaught-errors — THE RECORD OF AN ERROR NOTHING CAUGHT.
 *
 * An error thrown out of a listener, a frame, a timer or a custom element's
 * `connectedCallback`, and a rejection nobody handled, end at the window. The
 * browser prints them on a console nobody reads. index.html's inline hook
 * keeps the first twenty for Emacs, which reads them once, at a web view's
 * load, so one thrown later, or in a workspace's page (a frame inside the
 * host's web view), was written nowhere. From the moment a document's logger
 * stands (document-runtime.ts), each is a record of that document's own.
 *
 * AN OWNER THAT RECORDED AN ERROR AND THROWS IT TO THE WINDOW SAYS SO FIRST
 * (`recordedBeforeThrown`), and it is not recorded again: a failed boot and a
 * row asked of a chat thread are (main.ts). An invariant that logs and throws
 * for its caller to meet cannot know that nobody will catch it, so one that
 * gets here has a second record, which says that it did and with what stack.
 *
 * ONE THAT KEEPS BEING THROWN IS NOT WRITTEN EVERY TIME. A frame callback that
 * throws does so sixty times a second, and a record each would bury the log
 * under one defect. The 1st, 10th, 100th and so on are written at ERROR with
 * how many there have been, and the ones between at DEBUG. Errors are one when
 * their cause and their stack are, numbers in the cause aside (`sameError`).
 *
 * NO FAILURE IS FILED (failure/sink.ts): each arm a page may file says what
 * stopped working, and an error seen only here says no such thing.
 */
import { errorCause } from "./error-cause.js";
import { createLogger } from "./log.js";
import { stopAtPageTeardown } from "./page-teardown.js";

const log = createLogger("webapp.uncaught-errors");

/** What the browser's notice of a resize it put off to the next frame begins with, in WebKit and Chromium. */
const RESIZE_DEFERRED = "ResizeObserver loop";

/** The errors their owners recorded and are about to throw to the window. */
const recorded = new Set<unknown>();

/** Say that ERR has its record already, just before it is thrown to the window. */
export function recordedBeforeThrown(err: unknown): void {
  recorded.add(err);
}

/** Whether the TIMES-th of one error is written at ERROR: the 1st, 10th, 100th and so on. */
export function writesRepeat(times: number): boolean {
  let left = times;
  while (left >= 10 && left % 10 === 0) left /= 10;
  return left === 1;
}

/**
 * What two sightings of one error share. THE CAUSE IS PART OF IT: WebKit's
 * stacks hold the frames alone, so errors with nothing in common but the place
 * that made them have equal ones. Its numbers are not, or an error naming a
 * size or a count would be a new one every frame.
 */
function sameError(kind: string, cause: string, raisedAt: string): string {
  return `${kind} ${cause.replace(/\d+/g, "0")} ${raisedAt}`;
}

/**
 * Record every error and unhandled rejection that reaches WIN from now until
 * the page is torn down. The document's logger must be installed first.
 */
export function recordUncaughtErrors(win: Window): void {
  /** How often each error was seen (`sameError`). */
  const seen = new Map<string, number>();

  const count = (key: string): number => {
    const times = (seen.get(key) ?? 0) + 1;
    seen.set(key, times);
    return times;
  };

  /** Record THROWN, which reached the window as KIND, at WHERE when the browser said. */
  const record = (kind: "error" | "rejection", thrown: unknown, cause: string, where: string): void => {
    if (recorded.delete(thrown)) return;
    const stack = thrown instanceof Error ? (thrown.stack ?? "") : "";
    const times = count(sameError(kind, cause, stack === "" ? where : stack));
    log.log(writesRepeat(times) ? "error" : "debug", log.message("an uncaught {kind} reached the window: {cause}", { kind, cause }), {
      operation: "page.uncaught-error",
      context: { where, stack, times },
    });
  };

  const onError = (event: ErrorEvent): void => {
    const thrown: unknown = event.error;
    if ((thrown === null || thrown === undefined) && event.message.startsWith(RESIZE_DEFERRED)) {
      // NOT AN ERROR: the browser says a resize observer's callback changed a
      // size it watches, and that it delivers the rest with the next frame.
      // Nothing is lost, but it costs a second layout, so it stays readable.
      log.debug("a resize observer's callback resized what it watches: {notice}", {
        operation: "page.resize-deferred",
        context: { times: count(RESIZE_DEFERRED) },
      }, { notice: event.message });
      return;
    }
    const where = `${event.filename}:${String(event.lineno)}:${String(event.colno)}`;
    // A script of another origin's error reaches the page as its message alone.
    record("error", thrown, thrown === null || thrown === undefined ? event.message : errorCause(thrown), where);
  };
  const onRejection = (event: PromiseRejectionEvent): void => {
    record("rejection", event.reason, errorCause(event.reason), "");
  };

  win.addEventListener("error", onError);
  win.addEventListener("unhandledrejection", onRejection);
  stopAtPageTeardown(() => {
    win.removeEventListener("error", onError);
    win.removeEventListener("unhandledrejection", onRejection);
  });
}
