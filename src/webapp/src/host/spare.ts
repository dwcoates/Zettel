/**
 * spare — THE SPARE PAGE: a workspace page loaded for no workspace, its bundle
 * run and its boot held back, until Emacs says whose page it becomes
 * (docs/optimization/SPARE-PAGE.md).
 *
 * A first switch to a workspace used to pay for a web view, its WebKit process,
 * the document and the bundle before the page could ask the daemon for anything.
 * Emacs keeps one spare (src/emacs/lisp/webhost.el) that has paid for all of it, and hands
 * it the workspace the user switches to: the page then takes that workspace's
 * address and boots exactly as a page loaded at it.
 *
 * WHAT A WAITING SPARE HOLDS is one stream, `WatchPage` as `spare_page`, which
 * subscribes nothing. It is how the daemon counts the spare apart from the
 * workspaces' pages, and how the spare learns that its daemon is gone or serves
 * another build: it then tells Emacs (`spareLost`), which ends it. It never
 * dials again, since a spare is remade rather than mended.
 *
 * A SPARE THAT WAS LOST CAN STILL BE ASSIGNED, when Emacs handed it out before
 * it read the loss: the page boots and meets its daemon's change as any page
 * loaded in that instant would.
 */
import type { MessageInitShape } from "@bufbuild/protobuf";
import type { WatchPageRequestSchema, WatchPageResponse } from "../../../../proto/gen/ts/zettel/v1/endpoint_watch_page_pb";
import { startPageRuntime } from "../document-runtime.js";
import { errorCause } from "../error-cause.js";
import { bindLogContext, createLogger, type ForwardingLogger } from "../log.js";
import { endPageAtPagehide, stopAtPageTeardown, tearDownPage } from "../page-teardown.js";
import type { ZettelClient } from "../rpc/client.js";
import { readWebappBuild } from "../webapp-build.js";
import { createCallAnswers } from "./answers.js";
import { emacsMessageHandler, HOST_CHANNEL, parseAssign, type PageToHost } from "./protocol.js";

const log = createLogger("webapp.host.spare");

/** How a page that was the spare came by its workspace. */
export interface SpareAssignment {
  /** When it was assigned, on the page's own clock (`performance.now()`). */
  readonly atMs: number;
}

/** What the wait may have injected, for a suite that drives it. */
export interface SpareDeps {
  /** The daemon client; the real one dials the document's own origin. */
  readonly client?: ZettelClient;
  /** Install the document's logger; the real one is the page-wide logger. */
  readonly installLogger?: (logger: ForwardingLogger) => void;
}

/** The longest a run of notes grows: one refused message is all a spare notes. */
const NOTE_LIMIT = 10;

/**
 * Begin the document in WIN as the spare page, and settle once Emacs has
 * assigned it: its address is the workspace's by then, and nothing of the wait
 * is left but what its records still have in flight.
 */
export async function awaitAssignment(win: Window, deps: SpareDeps = {}): Promise<SpareAssignment> {
  const { connectionId, client } = startPageRuntime({
    win,
    daemon: win.location.origin,
    kind: "spare",
    source: { case: "webhost", value: {} },
    context: { webhost_document: "spare" },
    level: "info",
    client: deps.client,
    installLogger: deps.installLogger,
  });
  endPageAtPagehide(win);
  const handler = emacsMessageHandler(win);
  if (handler === undefined) {
    const refused = "a spare page stands in no web view of Emacs, so nothing can assign it";
    log.error("{refused}", { operation: "spare.no-emacs", context: {} }, { refused });
    throw new Error(refused);
  }
  const send = (message: PageToHost): void => handler.postMessage(JSON.stringify(message));
  const webappBuild = readWebappBuild();
  const waiting = new AbortController();
  stopAtPageTeardown(() => waiting.abort());

  return new Promise<SpareAssignment>((resolve) => {
    void holdStream(client, connectionId, webappBuild, waiting.signal, () => {
      installEndpoint(win, () => {
        const atMs = win.performance.now();
        // THE WAIT ENDS BEFORE THE BOOT BEGINS: its stream, its pagehide watch
        // and its uncaught-error listeners. Its records in flight are let land.
        tearDownPage();
        bindLogContext({ webhost_document: undefined });
        resolve({ atMs });
      });
      log.info("the spare page is ready to become a workspace's", {
        operation: "spare.ready",
        context: { ready_ms: Math.round(win.performance.now()) },
      });
      send({ channel: HOST_CHANNEL, kind: "spareReady" });
    }).then((cause) => {
      if (waiting.signal.aborted) return;
      log.info("the spare page is no longer one to use: {cause}", { operation: "spare.lost", context: {} }, { cause });
      send({ channel: HOST_CHANNEL, kind: "spareLost", cause });
    });
  });
}

/**
 * Hold the spare's one stream open until SIGNAL aborts it or the daemon ends
 * it, READY called once it is attached to a daemon serving WEBAPP_BUILD.
 * Answers why the stream is over.
 */
async function holdStream(
  client: ZettelClient,
  page: string,
  webappBuild: string,
  signal: AbortSignal,
  ready: () => void,
): Promise<string> {
  const request: MessageInitShape<typeof WatchPageRequestSchema> = { page, document: { case: "sparePage", value: {} } };
  try {
    for await (const response of client.watchPage(request, { signal })) {
      const lost = readFrame(response, webappBuild);
      if (lost !== null) return lost;
      ready();
    }
    return "its stream ended";
  } catch (err) {
    return errorCause(err);
  }
}

/** Why RESPONSE ends the spare, or null when it attached it. A spare subscribes nothing, so no other frame is its own. */
function readFrame(response: WatchPageResponse, webappBuild: string): string | null {
  const frame = response.frame;
  if (frame.case === "ending") return "its daemon is standing down";
  if (frame.case !== "attached") return `its stream carried the frame ${frame.case ?? "with no arm"}`;
  if (frame.value.webappBuild !== webappBuild) {
    return `its daemon serves the webapp ${frame.value.webappBuild}, and it runs ${webappBuild}`;
  }
  return null;
}

/**
 * Take one assignment at `window.zettelPage`, then stand aside: the address
 * becomes the workspace's, and what Emacs calls from then on is queued for the
 * booted page (host/embed.ts).
 */
function installEndpoint(win: Window, assigned: () => void): void {
  const { note, answer } = createCallAnswers(NOTE_LIMIT);
  win.zettelPage = {
    post(data) {
      const message = parseAssign(data);
      if (message === null) {
        log.info("Emacs sent a waiting spare page a message it does not take", {
          operation: "spare.message-unreadable",
          context: { message: JSON.stringify(data) },
        });
        note("info", `the spare page cannot read the message ${JSON.stringify(data)}`);
        return answer("post", null, "unreadable");
      }
      delete win.zettelPage;
      win.history.replaceState(null, "", message.query);
      assigned();
      return answer("post", null, "applied", { kind: message.kind });
    },
  };
}
