// @vitest-environment jsdom
// The spare page: a workspace page whose boot waits for Emacs to say whose it
// is. See src/host/spare.ts.
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ClientLogResponseSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_client_log_pb";
import {
  WatchPageResponseSchema,
  type WatchPageRequest,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_watch_page_pb";
import { Zettel } from "../../../../proto/gen/ts/zettel/v1/service_pb";
import { HOST_CHANNEL } from "../../src/host/protocol.js";
import { awaitAssignment, type SpareAssignment } from "../../src/host/spare.js";
import { beginPage, tearDownPage } from "../../src/page-teardown.js";
import { createZettelClient } from "../../src/rpc/client.js";
import { captureLogRecords, forwardedRecord } from "../log-capture.js";
import { settle } from "../settled.js";

const BUILD = "sparebuild";
const QUERY = "?workspace=ws-1&dir=%2Fw";
type Frame = MessageInitShape<typeof WatchPageResponseSchema>;
const ATTACHED: Frame = {
  frame: { case: "attached", value: { webappBuild: BUILD, attachment: { instance: "d-1", sequence: 1n } } },
};

/** What Emacs was posted, oldest first. */
let posted: unknown[] = [];

beforeEach(() => {
  posted = [];
  window.history.replaceState(null, "", "/?spare=1");
  const entry = document.createElement("script");
  entry.setAttribute("type", "module");
  entry.setAttribute("src", `/assets/index-${BUILD}.js`);
  document.head.append(entry);
  vi.stubGlobal("webkit", {
    messageHandlers: { zettel: { postMessage: (body: string) => posted.push(JSON.parse(body)) } },
  });
});
afterEach(() => {
  tearDownPage();
  beginPage();
  vi.unstubAllGlobals();
  delete window.zettelPage;
  document.head.innerHTML = "";
  window.history.replaceState(null, "", "/");
});

/**
 * Begin a spare whose daemon pushes FRAMES and then keeps the stream open, or
 * ends it when ENDS; the suite's own logger stays page-wide.
 */
function begin(frames: readonly Frame[], ends = false) {
  const requests: WatchPageRequest[] = [];
  let aborted = false;
  const transport = createRouterTransport(({ service }) => {
    service(Zettel, {
      clientLog: () => create(ClientLogResponseSchema, { result: { case: "success", value: {} } }),
      async *watchPage(request, context) {
        requests.push(request);
        for (const frame of frames) yield create(WatchPageResponseSchema, frame);
        if (ends) return;
        await new Promise<void>((resolve) => context.signal.addEventListener("abort", () => resolve()));
        aborted = true;
      },
    });
  });
  const assigned = awaitAssignment(window, { client: createZettelClient(transport), installLogger: () => undefined });
  return { assigned, requests, streamAborted: () => aborted };
}

/** Post MESSAGE as Emacs does, answering what it would record. */
function post(message: unknown): Record<string, unknown> {
  const page = window.zettelPage;
  if (page === undefined) throw new Error("the spare installed no endpoint");
  return JSON.parse(page.post(message)) as Record<string, unknown>;
}

const kinds = (): unknown[] => posted.map((message) => (message as { kind: unknown }).kind);

describe("awaitAssignment", () => {
  it("opens one stream, as the spare page", async () => {
    // Act
    const { requests } = begin([ATTACHED]);
    await settle();

    // Assert
    expect(requests.map((request) => request.document.case)).toEqual(["sparePage"]);
    expect(requests[0].page).not.toBe("");
  });

  it("says it is ready once its daemon attached it, and not before", async () => {
    // Arrange
    begin([]);
    await settle();
    const before = [...posted];
    tearDownPage();

    // Act
    begin([ATTACHED]);
    await settle();

    // Assert
    expect(before).toEqual([]);
    expect(posted).toEqual([{ channel: HOST_CHANNEL, kind: "spareReady" }]);
  });

  it("takes the workspace's address, ends its stream and settles when it is assigned", async () => {
    // Arrange
    const { assigned, streamAborted } = begin([ATTACHED]);
    await settle();

    // Act
    const answer = post({ channel: HOST_CHANNEL, kind: "assign", query: QUERY });
    const settled: SpareAssignment = await assigned;
    await settle();

    // Assert
    expect(answer).toMatchObject({ op: "post", outcome: "applied", kind: "assign" });
    expect(window.location.search).toBe(QUERY);
    expect(settled.atMs).toBeGreaterThan(0);
    expect(streamAborted()).toBe(true);
    expect(window.zettelPage).toBeUndefined();
    expect(kinds()).toEqual(["spareReady"]);
  });

  it("refuses any other message and goes on waiting", async () => {
    // Arrange
    const capture = captureLogRecords();
    begin([ATTACHED]);
    await settle();

    // Act
    const answer = post({ channel: HOST_CHANNEL, kind: "quiet", quiet: true });

    // Assert
    expect(answer).toMatchObject({ outcome: "unreadable", notes: [{ level: "info" }] });
    expect(window.location.search).toBe("?spare=1");
    expect(window.zettelPage).toBeDefined();
    expect((await forwardedRecord(capture, "spare.message-unreadable")).level.case).toBe("info");
  });

  it.each<[string, Frame[], boolean, string]>([
    ["its daemon stands down", [ATTACHED, { frame: { case: "ending", value: {} } }], false, "its daemon is standing down"],
    ["its stream ends", [ATTACHED], true, "its stream ended"],
    [
      "its daemon serves another build",
      [{ frame: { case: "attached", value: { webappBuild: "newer", attachment: { instance: "d-1", sequence: 1n } } } }],
      false,
      `its daemon serves the webapp newer, and it runs ${BUILD}`,
    ],
    ["a frame of no arm arrives", [{}], false, "its stream carried the frame with no arm"],
  ])("tells Emacs it is lost when %s", async (_name, frames, ends, cause) => {
    // Arrange
    const capture = captureLogRecords();

    // Act
    begin(frames, ends);
    await settle();

    // Assert
    expect(posted.at(-1)).toEqual({ channel: HOST_CHANNEL, kind: "spareLost", cause });
    expect((await forwardedRecord(capture, "spare.lost")).message).toContain(cause);
  });

  it("is never ready on a daemon that serves another build", async () => {
    // Act
    begin([{ frame: { case: "attached", value: { webappBuild: "newer", attachment: { instance: "d-1", sequence: 1n } } } }]);
    await settle();

    // Assert
    expect(kinds()).toEqual(["spareLost"]);
    expect(window.zettelPage).toBeUndefined();
  });

  it("can still be assigned when Emacs hands it out before it read the loss", async () => {
    // Arrange
    const { assigned } = begin([ATTACHED], true);
    await settle();

    // Act
    post({ channel: HOST_CHANNEL, kind: "assign", query: QUERY });
    await assigned;

    // Assert
    expect(kinds()).toEqual(["spareReady", "spareLost"]);
    expect(window.location.search).toBe(QUERY);
  });

  it("refuses to wait outside an Emacs web view, recording it", async () => {
    // Arrange
    vi.unstubAllGlobals();
    const capture = captureLogRecords();

    // Act / Assert
    await expect(begin([ATTACHED]).assigned).rejects.toThrow("a spare page stands in no web view of Emacs");
    expect((await forwardedRecord(capture, "spare.no-emacs")).level.case).toBe("error");
  });
});
