/**
 * THE REAL PAGE ON THE REAL CHAIN: the one page the e2e suite's gate mounts,
 * from its first ask to the daemon that succeeds its own.
 *
 * It is driven from the Go side
 * (`TestLanding/ADeployOverARunningTurnHandsItOverAndEndsNothing`), which owns
 * the world, the deploy and the successor daemon; this file is the page half.
 * Everything a fake daemon can show a page is held in the unit and integration
 * suites. This file keeps the three things only the real chain has:
 *
 *  1. a click in the page answers a real vendor's ask, through the daemon and
 *     the shim, and the answered card comes back on the feed push;
 *  2. a record the page logs lands in the daemon's own file, carrying the
 *     identity that joins it to the other runtimes' records;
 *  3. the mounted page is carried across a handover to a live successor.
 *
 * ONE PAGE, IN ORDER. The tests share one mount and run top to bottom: the
 * handover replaces the daemon under the page, so it comes last.
 *
 * WHAT THE HANDOVER HOLDS THE PAGE TO (`src/lifecycle/lifecycle.ts`, "THE PAGE
 * MOVES ITSELF", owner ruling 2026-11-22): no handover reloads a page. On the
 * `transferred` push the mounted page adopts its workspace IN PLACE, through
 * the one shared address every daemon serves (the incumbent forwards the call
 * to the successor), and keeps every stream where it stands until the
 * incumbent ends the page's stream at the promotion; the page then attaches
 * once, at the successor (docs/design/protobuf-design/feed-resume.md). So the
 * contract's promises to THIS end are:
 *
 *  1. the page attaches again, and no stream is moved by the adoption;
 *  2. it never goes quiet and never draws the moved notice;
 *  3. its views are drawn again, from the successor, with no failure filed.
 *
 * Its in-place adoption is the rendezvous's web participant, which the Go side
 * pairs with the host adopt Emacs would make.
 */
import { afterAll, beforeAll, expect, it } from "vitest";

import { createLogger, restampRecordIdentity } from "../../src/log";
import { type MountedApp } from "../integration/harness";
import {
  DRIVEN_TEST_MS,
  awaitDrawn,
  awaitDriven,
  bootLayer,
  drawn,
  layerRecord,
  rows,
  submit,
  textOf,
} from "./drive";

/**
 * The operations this page's own records carry. THE GO SIDE MATCHES ON THEM
 * VERBATIM (`wlPageMountedOperation`, `wlPlantedOperation` and
 * `wlPageReadyOperation` in `tests/e2e/webapplayer_e2e_test.go`); each is documented
 * on its counterpart and moves with it.
 *
 * THEY ARE THE RENDEZVOUS, in place of any timing assumption on either side:
 * the Go side bounds the page's boot by the first, and replaces the daemon only
 * once the last says the page's streams stand, or the `transferred` push would
 * have no subscriber to reach.
 */
const PAGE_MOUNTED = "webapp-layer.page-mounted";
const PLANTED = "webapp-layer.client-log-round-trip";
const PAGE_READY = "webapp-layer.handover.page-ready";

const log = createLogger("webapp.test.webapp-layer.page");

/** The one page, carried across the handover. */
let app: MountedApp;

/** Log a record the Go side waits on, through the daemon's own ClientLog. */
async function tellTheDriver(operation: string, message: string): Promise<void> {
  await app.ctx.client.clientLog({
    source: { case: "workspace", value: app.ctx.workspace },
    record: layerRecord(operation, message),
  });
}

beforeAll(async () => {
  // Production's own ClientLog sink: the page forwards every record it emits.
  app = await bootLayer({ clientLog: true });
  await tellTheDriver(PAGE_MOUNTED, "the webapp layer's page is mounted");
}, DRIVEN_TEST_MS);

afterAll(async () => {
  await app?.stop();
}, DRIVEN_TEST_MS);

/** Drive an asking scenario and answer the one card it drew. */
async function ask(scenario: string, kind: "permission" | "question"): Promise<HTMLElement> {
  await submit(app, `!${scenario}`);
  await awaitDriven(app, `the ${kind} card for !${scenario}`, drawn(() => rows(app, kind).length > 0));
  return rows(app, kind)[0];
}

/**
 * Wait for the vendor's closing words, which it says only once its ask was
 * answered, and for the COUNTth turn to end, so no later prompt is held.
 */
async function awaitVendorWentOn(words: string, count: number): Promise<void> {
  await awaitDriven(
    app,
    `the vendor's words ${JSON.stringify(words)}`,
    drawn(() => rows(app, "activity", "response").some((row) => textOf(row).includes(words))),
  );
  await awaitDriven(app, `${String(count)} ended turn(s)`, drawn(() => rows(app, "turnEnded").length === count));
}

it(
  "answers a permission from the card, and draws the answered state pushed back onto the same row",
  async () => {
    // Arrange
    const card = await ask("perm-allow-once", "permission");
    const id = card.dataset.feedRow;
    expect(id).toBeDefined();
    const allow = card.querySelector<HTMLElement>('[data-permission="allowOnce"]');
    expect(allow, "the open card drew no allow-once button").not.toBeNull();

    // Act — the app's own AnswerPermission call.
    await app.clickElement(allow as HTMLElement);

    // Assert — the ANSWERED state arrives on the feed push and is drawn on the
    // same row, with the verdict, the head's badge, naming its own arm.
    const verdict = `[data-feed-row="${id}"] .tool-head [data-permission-verdict]`;
    await awaitDriven(app, `the answered state on permission row ${id}`, drawn(() => app.$(verdict) !== null));
    expect(app.$(verdict)?.getAttribute("data-permission-verdict")).toBe("allowedOnce");
    // The controls are gone: an answered card is not answerable twice.
    expect(app.$$(`[data-feed-row="${id}"] [data-permission]`)).toHaveLength(0);
    // The answer reached the vendor, which ran the gated command.
    await awaitVendorWentOn("Ran the command.", 1);
  },
  DRIVEN_TEST_MS,
);

it(
  "answers a question from the card, and draws the answered state on the same row",
  async () => {
    // Arrange
    const card = await ask("ask-single", "question");
    const id = card.dataset.feedRow;
    const option = card.querySelector<HTMLElement>("[data-question-option]");
    expect(option, "the open card drew no option to pick").not.toBeNull();

    // Act — the pick answers the batch's one question, which delivers it.
    await app.clickElement(option as HTMLElement);

    // Assert — the card states its new state with the pick, and its open
    // batch is gone.
    await awaitDriven(
      app,
      `the answered state on question row ${id}`,
      drawn(() => app.$(`[data-feed-row="${id}"] .q-tabbed`) === null),
    );
    expect(app.$(`[data-feed-row="${id}"] [data-state]`)).not.toBeNull();
    expect(textOf(app.$(`[data-feed-row="${id}"]`))).toContain("New worktree off master");
    // The answer reached the vendor.
    await awaitVendorWentOn("The setup question was answered.", 2);
  },
  DRIVEN_TEST_MS,
);

it(
  "adopts its workspace in place and attaches again at the successor when its daemon hands the workspace over, never going quiet",
  async () => {
    // Arrange — ONE RECORD FOR THE DRIVER TO FIND, through the page's own
    // logger and sink. It is read back on the Go side, which joins its
    // identity to the daemon's and the shim's records for this session: the
    // turns above gave the workspace both, and the page stamps a record with
    // whatever it has bound, so it is planted once both are bound. `error` is
    // the level the page's throttle releases at once.
    // The identity is no markup, so the page is asked again after each settle;
    // the Go side bounds this wait as it does every other (DRIVEN_TEST_MS).
    await awaitDrawn(
      app,
      "the page binding its session's two identities",
      () => Object.keys(restampRecordIdentity({})).length === 2,
      Infinity,
    );
    log.error("the webapp layer planted a record for the round trip", {
      operation: PLANTED,
      context: { planted_by: "restart-handover.layer" },
    });

    // Arrange — THE RENDEZVOUS. The page is mounted and every stream the
    // mounts opened is standing (that is what `bootLayer` returning means),
    // so the marker below is the honest signal that a handover fired now will
    // be observed rather than missed.
    await awaitDriven(
      app,
      "the footer, so the page's streams are standing",
      drawn(() => textOf(app.$(".footer-status")) !== ""),
    );
    // A page that goes quiet never attaches again, so that ends the wait too.
    const reattached = new Promise<void>((resolve, reject) => {
      app.ctx.streams.onAttached(resolve);
      app.ctx.onQuiesced(() => {
        reject(new Error("the page went quiet, instead of attaching at the successor"));
      });
    });
    let moved = 0;
    app.ctx.onDaemonMoved(() => {
      moved += 1;
    });
    await tellTheDriver(PAGE_READY, "the webapp layer's page is ready for its daemon's handover");

    // Act — the Go side, woken by that record, asks for a deploy that finds
    // the daemon stale, which starts a real blue-green handover, and adopts the
    // host half on the successor. The page's own `transferred` handling is the
    // web half. Nothing here drives it.

    // Assert (1) — the page attached again, at the promotion, and the
    // adoption moved no stream. Two real process lifecycles come first, which
    // the Go side drives and bounds.
    await awaitDriven(app, "the page attaching at the successor", reattached);
    expect(moved).toBe(0);

    // Assert (2) — never quiet, never the moved notice.
    expect(app.ctx.isQuiesced()).toBe(false);
    expect(app.$("[data-moved]")).toBeNull();

    // Assert (3) — its views drawn again from the successor, nothing filed.
    await awaitDriven(
      app,
      "the reattached page's footer status",
      drawn(() => textOf(app.$(".footer-status")) !== ""),
    );
    expect(app.feedContainer(), "the reattached page drew no root feed").not.toBeNull();
    expect(app.failureArms()).toHaveLength(0);
  },
  DRIVEN_TEST_MS,
);
