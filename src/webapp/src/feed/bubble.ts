/**
 * bubble — the chrome every sub-feed wears, and the ONE expansion path.
 *
 * PARITY INVARIANT (stated in feed.proto and in the merge-flow ruling): a merge
 * bubble uses the SAME sub-feed plumbing as a subagent bubble. Expand →
 * `OpenFeed` on the bubble row's own `FeedId` → `WatchFeed` on the minted
 * token; collapse → cancel the watch. A merge-specific loader is a DEFECT, so
 * there is exactly one implementation here and the two kinds differ only in
 * which HEAD renderer and which BODY renderer they are handed.
 *
 * COLLAPSE CANCELS ONLY THE CLIENT LEG. Closing a watch stream is a normal
 * client act that ends nothing: the work goes on daemon-side, and stopping it
 * is always the `Interrupt` rpc.
 *
 * COLLAPSE WIPES THE SUB-FEED (owner ruling, 2026-09-23). An expansion renders
 * ONLY the sub-feed's newest page (`OpenFeed`) and then streams new rows in
 * while the bubble stays open; a collapse disposes the child controller, every
 * row it holds and the bubble's composer, so nothing of the sub-feed remains.
 * The next expansion starts fresh from a new `OpenFeed` page — never from the
 * history an earlier expansion accumulated. A collapse moves nothing the
 * reader is looking at: the one case that would, a bubble whose sub-feed lies
 * wholly ABOVE the viewport, is compensated through the scroll module's
 * content-preserving cause (`prependCompensation`).
 *
 * A SUBAGENT BUBBLE STARTS FOLDED and is the reader's to fold. A MERGE BUBBLE
 * IS ALWAYS OPEN AND CANNOT BE FOLDED, a landed one included (owner ruling,
 * 2026-12-26): it opens on its first draw, its head is no toggle, and nothing
 * on this end closes it.
 */
import { createListeners } from "../listeners.js";
import { drawToolHead } from "./cards/tool-head.js";
import { armButtonRole, CONTROL_SELECTOR } from "../control.js";
import { createConnectHookElement } from "../connect-hook.js";
import { createLogger } from "../log.js";
import { announceReaderToggle } from "../expand.js";
import { applyFeedTextScalePush } from "./feed-text-scale.js";
import { reportClientFailure } from "../rpc/link.js";
import { requireCase, requireMessage, unreachableArm } from "../rpc/strict.js";
import { callUnary } from "../rpc/unary.js";
import { DEFAULT_BACKOFF_INITIAL_MS, DEFAULT_BACKOFF_MAX_MS, watchStream, type StreamHandle } from "../rpc/streams.js";
import type { ZettelClient } from "../rpc/client.js";
import {
  OpenFeedResponseSchema,
  type OpenFeedResponse,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_open_feed_pb";
import {
  WatchFeedResponseSchema,
  type WatchFeedResponse,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_watch_feed_pb";
import type { FeedId, FeedRow } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import type { WorkspaceRef } from "../../../../proto/gen/ts/workspace/v1/workspace_pb";
import type { FeedWatchToken } from "../../../../proto/gen/ts/zettel/v1/feed_token_pb";
import type { AppContext } from "../rpc/context.js";
import { FEED_STREAM, describeFeedPush, feedDelivery } from "./feed-delivery.js";
import { buildOpenFeedRequest, buildWatchFeedRequest } from "./requests.js";
import {
  createFeedController,
  type BubbleFactory,
  type BubbleLike,
  type FeedController,
} from "./feed-view.js";
import { armName } from "./renderers.js";
import type {
  BubbleBodyRenderer,
  ComposerFactory,
  Handle,
  RowContext,
  RowRenderers,
} from "./renderers.js";
import { stopTicking } from "./ticking.js";
import { MERGE_BUBBLE_ATTRIBUTE } from "./merge-bubble.js";
import { refreshTitleFolds } from "./title-fold.js";
import type { TailFollow } from "../scroll.js";
import { queryAll } from "../dom.js";
import { FEED_ROW_SELECTOR, feedRowOf } from "./row-id.js";
import { pageSightObserver } from "../sight-observer.js";
import { asWork } from "../work-ledger.js";
import { pageAfter } from "../every.js";

const log = createLogger("webapp.feed.bubble");

export interface BubbleOptions {
  ctx: AppContext;
  /** The bubble row, as the parent feed served it. */
  row: FeedRow;
  /** The bubble row's own context, handed to the head and the body renderer. */
  rc: RowContext;
  /** The collapsed head: the subagent head, or the merge head renderer. */
  head(row: FeedRow, rc: RowContext): HTMLElement;
  /** The body: the default row list, or the merge tab strip. */
  body: BubbleBodyRenderer;
  renderers: RowRenderers;
  readonly revealRow: (id: FeedId) => Promise<boolean>;
  /** How a bubble nested INSIDE this sub-feed is built. */
  bubble: BubbleFactory;
  /** The per-bubble composer, when this build has one (R7). */
  composerFactory?: ComposerFactory;
  /**
   * Whether this is a MERGE bubble, marked `data-merge-bubble` on its element.
   * A merge bubble is always open and has no fold: its head toggles nothing
   * and `collapse` leaves it open. Its updates never move the feed's scroll.
   */
  merge?: boolean;
  /**
   * Whether a merge bubble drawn from ROW waits to come into view before it
   * opens: an ended merge's detail is not loaded for a bubble nobody has
   * scrolled to. Unset opens at once, as does a page with no observer.
   */
  deferOpen?: (row: FeedRow) => boolean;
  /**
   * The feed the bubble opens in place of its own, as ROW names it, undefined
   * for its own (a merge of a batch opens its batch's bubble,
   * `FeedMergeHead.shared_bubble`). It may change with a push: an open bubble
   * then moves to the feed now named.
   */
  sharedFeed?: (row: FeedRow) => SharedFeed | undefined;
  /**
   * A question drawn IN PLACE OF the sub-feed while the row carries one (a
   * merge bubble's merge-queue question). Its first appearance takes focus.
   */
  overlay?: BubbleOverlay;
  /**
   * The page's scroll box and its one tail owner, so a collapse whose sub-feed
   * lies wholly above the viewport keeps the reader's content where it was.
   * Absent with the scroll box (a fixture rendering a feed on its own).
   */
  scroll?: { readonly box: Element; readonly tail: TailFollow };
}

/**
 * A question a bubble draws over its sub-feed. `keyOf` answers the question's
 * identity as the row states it, undefined while the row carries none; the
 * overlay is drawn again only when the key changes, so a re-push of the same
 * question keeps the drawn overlay and its focus.
 */
export interface BubbleOverlay {
  keyOf(row: FeedRow): string | undefined;
  draw(row: FeedRow, controls: OverlayControls): HTMLElement;
}

/**
 * What a drawn overlay may do to itself: close at once on an answer, and come
 * back when that answer is refused. Neither outlives the question: a row that
 * no longer carries it removes the overlay, and a new one is drawn afresh.
 */
export interface OverlayControls {
  dismiss(): void;
  restore(): void;
}

/** The attribute focus lands on when an overlay first appears. */
export const OVERLAY_AUTOFOCUS_ATTRIBUTE = "data-autofocus";

/** The overlay slot's tag: a connect-hook element, so its focus waits for the page. */
const OVERLAY_SLOT_TAG = "ar-bubble-overlay";

/** Another workspace's sub-feed, opened as a page of that workspace opens it. */
export interface SharedFeed {
  readonly workspace: WorkspaceRef;
  readonly feed: FeedId;
}

/** Build the bubble chrome for one bubble row. */
export function mountBubble(opts: BubbleOptions): BubbleLike {
  const id = requireMessage(opts.row.id, "FeedRow.id");

  // A DETACHED/SUBAGENT BUBBLE IS FRAMED AS A NORMAL TOOL-CALL CARD (owner
  // ruling, 2026-09-14). The outer wears `.tool-card`, so it takes the SAME
  // chrome (border, radius, `--card` fill) and the SAME track cap every other
  // feed tool card takes (`.feed-item > .tool-card`) rather than the old
  // full-width async spread. `.bubble-fold` adds only the head-over-sub-feed
  // stacking; the teal wash and the dashed fold separator are gone.
  const el = document.createElement("div");
  el.className = "tool-card bubble-fold";
  if (opts.merge === true) el.setAttribute(MERGE_BUBBLE_ATTRIBUTE, "");

  // The collapsed head reads as a tool-call card's head row (`.tool-head`),
  // not the old async pill: the whole head IS the fold's toggle now (owner
  // ruling, 2026-09-15). The chevron is gone; clicking anywhere on the head
  // that is not itself an interactive control expands or collapses the bubble.
  // The head is therefore the accessible toggle in its own right — `role`,
  // `tabIndex`, `aria-expanded` and Enter/Space activation all ride it, the
  // affordance the removed `<button>` used to carry.
  const headLine = drawToolHead("bubble-head");
  // A merge bubble's head is no toggle: it has no fold to say anything about.
  const merge = opts.merge === true;
  if (!merge) {
    headLine.setAttribute("data-expand", id.value);
    armButtonRole(headLine);
    headLine.setAttribute("aria-expanded", "false");
  }

  const headSlot = document.createElement("span");
  headSlot.className = "bubble-head-slot";

  headLine.append(headSlot);

  const panel = document.createElement("div");
  panel.className = "agent-panel bubble-subfeed";
  panel.setAttribute("data-subfeed", "");

  // THE OVERLAY STANDS WHERE THE SUB-FEED IS DRAWN, and hides it while shown:
  // the sub-feed itself stays open underneath, so the tabs come back as they
  // were the moment the question goes.
  //
  // ITS FOCUS LANDS WHEN THE SLOT IS ON THE PAGE. A question can arrive with
  // the bubble's first draw, before the feed has placed the row, and focusing
  // a detached element does nothing; so the focus is asked for here and taken
  // as the slot joins the document (connect-hook.ts), or at once when it
  // already has.
  const overlaySlot = createConnectHookElement(OVERLAY_SLOT_TAG);
  overlaySlot.className = "bubble-overlay";
  overlaySlot.hidden = true;
  let overlayFocusPending = false;
  overlaySlot.onConnect(takeOverlayFocus);

  el.append(headLine, overlaySlot, panel);

  let row = opts.row;
  // Told of each push of the row, for the body drawn from it.
  const rowListeners = createListeners();
  // THE SUB-FEED THE BUBBLE OPENS: its own, or the shared one its row names,
  // whose every request is addressed to the workspace that holds it.
  let sub = subFeedOf(row);
  let expanded = false;
  // WHETHER THE BUBBLE IS STILL WANTED OPEN. An open is a round trip, and the
  // reader can fold the bubble while it is in flight. Every expand sets this
  // and every fold clears it, and an open that completes finds it cleared and
  // closes again, so the fold that arrived mid-open is the one that stands.
  let wantOpen = false;
  let child: FeedController | null = null;
  let watch: StreamHandle | null = null;
  let composer: Handle | null = null;
  let opening: Promise<boolean> | null = null;
  let disposed = false;
  // AN OPEN THAT NEVER REACHED THE DAEMON IS TRIED AGAIN, on the shared
  // stream backoff and at once when the page's link comes back, for as long as
  // the bubble is wanted open. A merge bubble takes no click, so without this
  // a transport blip during a daemon handover left its head
  // saying "the daemon could not be reached" for good (2026-10-17).
  const retryAfter = pageAfter("bubble-open-retry");
  let cancelRetry: (() => void) | null = null;
  let retryMs = DEFAULT_BACKOFF_INITIAL_MS;
  const stopRetryOnRestore = opts.ctx.onLinkRestored(() => retryOpenNow());
  // The overlay drawn now, the key it was drawn for, and whether an answer
  // closed it ahead of the push that retires its question.
  let overlayKey: string | undefined;
  let overlayDismissed = false;

  drawHead();
  applyExpanded(false);
  drawOverlay();

  // CLICKING THE HEAD IS THE TOGGLE. A click that lands on an interactive
  // control the head carries — the stop button (`data-interrupt`), a link — is
  // that control's own act and never the fold's, so those are ignored here and
  // do their own thing. Keyboard parity comes from `armButtonRole` above:
  // Enter and Space click the head.
  if (!merge) {
    headLine.addEventListener("click", (event) => {
      if (isInteractiveTarget(event.target)) return;
      toggleFold();
    });
  }

  // A merge bubble opens itself, and is never anything but open.
  let seen: IntersectionObserver | null = null;
  if (merge) {
    const Observer = opts.deferOpen?.(row) === true ? pageSightObserver() : null;
    if (Observer !== null) {
      seen = new Observer(
        asWork("observer", "merge-bubble-sight", (entries: IntersectionObserverEntry[]) => {
          if (!entries.some((entry) => entry.isIntersecting)) return;
          stopWatchingForView();
          void expand();
        }),
      );
      seen.observe(el);
    } else {
      void expand();
    }
  }

  function stopWatchingForView(): void {
    seen?.disconnect();
    seen = null;
  }

  return {
    element: el,
    update(next: FeedRow): void {
      row = next;
      followSubFeed();
      drawHead();
      rowListeners.notify();
      // A merge bubble whose open was refused is asked for again by the next
      // push: nobody can click it open.
      if (merge && !expanded && seen === null) void expand();
      drawOverlay();
    },
    expand,
    isExpanded: () => expanded,
    collapse: () => {
      if (expanded && !merge) collapse();
    },
    child: () => child,
    dispose,
  };

  /** The sub-feed CURRENT names, and the context its requests are made in. */
  function subFeedOf(current: FeedRow): { readonly ctx: AppContext; readonly id: FeedId } {
    const shared = opts.sharedFeed?.(current);
    if (shared === undefined) return { ctx: opts.ctx, id };
    return { ctx: { ...opts.ctx, workspace: shared.workspace }, id: shared.feed };
  }

  /** Move to the sub-feed the row now names, an open bubble staying open. */
  function followSubFeed(): void {
    const next = subFeedOf(row);
    if (next.id.value === sub.id.value) return;
    log.info("a bubble's row names another sub-feed; the bubble opens that one", {
      operation: "feed.bubble-subfeed-moved",
      context: { row: id.value, from: sub.id.value, to: next.id.value, expanded },
    });
    sub = next;
    // An open in flight finds the move when it is answered (`open`).
    if (!expanded) return;
    watch?.cancel();
    watch = null;
    applyExpanded(false);
    discardSubFeed();
    void expand();
  }

  /** The collapsed head, redrawn whole from the row's latest push. */
  function drawHead(): void {
    const previous = headSlot.firstElementChild;
    if (previous !== null) stopTicking(previous);
    // The previous head is the redraw's `previous`, as a card's previous body
    // is: a head reads what its last draw carried (a title's type-out) off it.
    const head = opts.head(row, {
      ...opts.rc,
      row,
      ...(previous instanceof HTMLElement ? { previous } : {}),
    });
    headSlot.replaceChildren(head);
    // THE HEAD'S STATE IS THE BUBBLE'S. The head states the arm (live, settled
    // succeeded, …); the bubble is the element the feed hands upward, so it
    // repeats what the head said rather than deciding anything of its own.
    const state = head.getAttribute("data-state");
    if (state === null) el.removeAttribute("data-state");
    else el.setAttribute("data-state", state);
  }

  /**
   * Draw, keep or remove the overlay as the row now states it. A key that
   * did not change keeps the drawn overlay; a new key draws it afresh and
   * focuses it, and a row with no question removes it.
   */
  function drawOverlay(): void {
    if (opts.overlay === undefined) return;
    const key = opts.overlay.keyOf(row);
    if (key === undefined) {
      if (overlayKey !== undefined) {
        log.debug("a bubble's overlay question was retired", {
          operation: "feed.bubble-overlay-retired",
          context: { row: id.value },
        });
      }
      overlayKey = undefined;
      overlayDismissed = false;
      overlaySlot.replaceChildren();
      applyOverlayShown();
      return;
    }
    if (key === overlayKey) return;
    overlayKey = key;
    overlayDismissed = false;
    overlaySlot.replaceChildren(
      opts.overlay.draw(row, {
        dismiss: () => {
          overlayDismissed = true;
          applyOverlayShown();
        },
        restore: () => {
          overlayDismissed = false;
          applyOverlayShown();
        },
      }),
    );
    applyOverlayShown();
    log.info("a bubble's overlay question was drawn; focusing it", {
      operation: "feed.bubble-overlay-drawn",
      context: { row: id.value, attached: overlaySlot.isConnected },
    });
    overlayFocusPending = true;
    if (overlaySlot.isConnected) takeOverlayFocus();
  }

  /**
   * Focus the drawn question's autofocus control, once per question: the
   * slot re-joining the document later (a page re-layout) takes no focus
   * back from wherever the reader has moved it.
   */
  function takeOverlayFocus(): void {
    if (!overlayFocusPending) return;
    overlayFocusPending = false;
    if (overlaySlot.hidden) return;
    overlaySlot.querySelector<HTMLElement>(`[${OVERLAY_AUTOFOCUS_ATTRIBUTE}]`)?.focus();
  }

  /** Show the overlay in place of the sub-feed, or the sub-feed again. */
  function applyOverlayShown(): void {
    const shown = overlayKey !== undefined && !overlayDismissed;
    overlaySlot.hidden = !shown;
    el.setAttribute("data-overlay", shown ? "true" : "false");
    panel.hidden = shown || !expanded;
  }

  /** Show or hide the sub-feed, and say so on the element and the head. */
  function applyExpanded(next: boolean): void {
    expanded = next;
    el.setAttribute("data-expanded", next ? "true" : "false");
    // The ROW says it too. A fold is a fact about the row a reader is looking
    // at, and every query — the reveal walk included — starts from the row
    // rather than from the bubble element inside it. (The first call happens
    // before the bubble is mounted; the feed copies the attribute up when it
    // adopts the row, and this keeps the two agreeing on every toggle after.)
    feedRowOf(el)?.setAttribute("data-expanded", next ? "true" : "false");
    // `aria-expanded` rides the head where the head is the toggle.
    if (!merge) headLine.setAttribute("aria-expanded", next ? "true" : "false");
    panel.hidden = !next || (overlayKey !== undefined && !overlayDismissed);
    // The head's title fold follows this fold (title-fold.ts): re-measure it on
    // the toggle, which lifts or restores its one-line cap.
    refreshTitleFolds(headLine);
  }

  /**
   * The fold's one activation, shared by a head click and Enter/Space on the
   * focused head.
   */
  function toggleFold(): void {
    clearRefusal();
    // THE READER'S FOLD MAKES THE ENTRY THEIRS: announced, so the root feed
    // drops any jump's claim to close it (`announceReaderToggle`). The view is
    // already held: the click that got here held it on its way in
    // (`holdViewOnClicks`, scroll.ts). A jump that opens bubbles calls
    // `expand` directly and announces nothing.
    announceReaderToggle(el);
    if (expanded) {
      collapse();
      return;
    }
    void expand();
  }

  /**
   * Whether an event's target is an interactive control (the head's stop
   * button, a link, a merge bubble's tab), which owns the event rather than
   * the fold, and whose press on a merge bubble holds the view. The head
   * itself is a `<div>` and matches none of these, so a bare head click always
   * falls through to the toggle.
   */
  function isInteractiveTarget(target: EventTarget | null): boolean {
    return (
      target instanceof Element &&
      target.closest(`${CONTROL_SELECTOR}, a[href], input, select, textarea, [data-interrupt]`) !== null
    );
  }

  /**
   * Open the sub-feed: page first, then tail.
   *
   * The page/tail seam cannot gap because the token OpenFeed minted pins the
   * tail to begin exactly after the page it answered with — so the page is
   * painted first and the watch is opened on that token, never the other way
   * around.
   *
   * A second call while an open is in flight joins the first rather than
   * issuing a second `OpenFeed`: two opens would mint two tokens and leave one
   * watch running with nothing cancelling it.
   */
  async function expand(): Promise<boolean> {
    if (disposed) return false;
    wantOpen = true;
    if (expanded) return true;
    if (opening !== null) return opening;
    opening = open();
    try {
      return await opening;
    } finally {
      opening = null;
    }
  }

  async function open(): Promise<boolean> {
    log.info("expanding a bubble", {
      operation: "feed.bubble-expand",
      context: { row: id.value, kind: row.row.case ?? "unset" },
    });
    const opened = sub;
    let response: OpenFeedResponse;
    try {
      response = await callUnary(
        opened.ctx,
        "OpenFeed",
        (client) => client.openFeed(buildOpenFeedRequest(opened.ctx.workspace, opened.id)),
        OpenFeedResponseSchema,
      );
    } catch {
      drawRefusal("transport", "the daemon could not be reached");
      scheduleOpenRetry();
      return false;
    }
    if (opened !== sub) return open();
    // THE DAEMON ANSWERED, so whatever the last failed attempt said about
    // reaching it no longer stands.
    clearRefusal();
    cancelOpenRetry();
    retryMs = DEFAULT_BACKOFF_INITIAL_MS;
    const result = requireCase(response.result, "OpenFeedResponse.result");
    switch (result.case) {
      case "success": {
        const controller = ensureChild();
        controller.applyPage(
          requireMessage(result.value.page, "OpenFeedSuccess.page"),
          "replace",
        );
        openWatch(requireMessage(result.value.watch, "OpenFeedSuccess.watch"));
        applyExpanded(true);
        if (!wantOpen) {
          log.info("a bubble was folded while its open was in flight; the open is closed again", {
            operation: "feed.bubble-open-superseded",
            context: { row: id.value },
          });
          collapse();
          return false;
        }
        return true;
      }
      case "error":
        // The refusal is this click's own answer, so it marks the control that
        // made the call rather than appearing as pushed state anywhere else.
        log.warn("the daemon refused to open a sub-feed", {
          operation: "feed.bubble-open-refused",
          context: { row: id.value },
        });
        drawRefusal("error", "this bubble's feed could not be opened");
        return false;
      default:
        return unreachableArm("OpenFeedResponse.result", armName(result));
    }
  }

  /** The sub-feed's controller, built on an expansion and disposed by the collapse. */
  function ensureChild(): FeedController {
    if (child !== null) return child;
    const composerSlot = mountComposerSlot();
    child = createFeedController({
      ctx: sub.ctx,
      host: panel,
      feed: sub.id,
      renderers: opts.renderers,
      body: opts.body,
      revealRow: opts.revealRow,
      bubble: opts.bubble,
      bodyContext: {
        ...opts.rc,
        ctx: sub.ctx,
        bubbleRow: {
          row: () => row,
          own: opts.ctx.workspace,
          subscribe: (fn) => {
            return rowListeners.add(fn);
          },
        },
      },
      composerSlot,
    });
    return child;
  }

  /** The bubble's own composer, when this build mounts one (R7). */
  function mountComposerSlot(): HTMLElement | undefined {
    if (opts.composerFactory === undefined) return undefined;
    const slot = document.createElement("div");
    slot.className = "bubble-composer";
    composer = opts.composerFactory(slot, sub.id);
    return slot;
  }

  /**
   * The tail.
   *
   * STANDING: it spans turns and ends only when this client cancels it, so an
   * end this bubble did not ask for is a transport failure the shared stream
   * machinery reports and reopens — never a bubble quietly going dead.
   *
   * A REOPEN GOES BACK THROUGH `OpenFeed`, exactly as the root feed's tail does
   * (feed.ts). `FeedWatchToken` pins a tail to begin exactly after the page the
   * open answered with, so re-echoing the DEAD token after a transport death
   * would resume a tail pinned to a page painted before the link broke: every
   * row produced during the outage silently missing, and the stale page still
   * standing as though it were current. So the FIRST attempt tails the token
   * the expanding click already minted, and every attempt after it opens the
   * feed again, PAINTS THE FRESH PAGE OVER THE ROWS, and tails that page's own
   * token.
   *
   * A REFUSED REOPEN DRAWS NOTHING HERE. Where such a refusal belongs is an
   * open UX question — the expanding click's refusal marks the toggle, but a
   * reopen has no click to mark — so this logs it and lets the shared backoff
   * try again, which is what the root feed does with the same case.
   */
  function openWatch(first: FeedWatchToken): void {
    watch?.cancel();
    let pending: FeedWatchToken | null = first;
    watch = watchStream<WatchFeedResponse>(opts.ctx, {
      name: FEED_STREAM,
      describe: describeFeedPush,
      schema: WatchFeedResponseSchema,
      open: (client, signal) => tail(client, signal),
      onPush: (response) => {
        // THE FEED TEXT ZOOM RIDES EVERY FEED'S WATCH, sub-feeds included
        // (endpoint_watch_feed.proto), and the daemon replays the current
        // scale the instant a tail is accepted. So a sub-feed's first frame is
        // ordinarily a scale push with no row, and it must be routed BEFORE
        // `requireMessage(response.row)`. Regression, 2026-09-28: every merge
        // bubble's tail filed `rpc.stream-frame-undecodable` on
        // `WatchFeedResponse.row` for exactly that frame. A selection push is
        // root-only by contract, so one here still fails loudly below.
        if (response.feedTextScale !== undefined) {
          applyFeedTextScalePush(response.feedTextScale);
          return;
        }
        child?.upsert(requireMessage(response.row, "WatchFeedResponse.row"));
      },
    });

    async function* tail(
      client: ZettelClient,
      signal: AbortSignal,
    ): AsyncGenerator<WatchFeedResponse> {
      const token = pending ?? (await reopen(signal));
      pending = null;
      if (token === null || disposed || signal.aborted) return;
      yield* opts.ctx.streams.watch("feed", buildWatchFeedRequest(token), signal, feedDelivery(opts.ctx));
    }
  }

  /**
   * One reopen attempt: `OpenFeed` on this bubble's own `FeedId`, the fresh
   * page painted over the sub-feed's rows, and the token that page came with.
   */
  async function reopen(signal: AbortSignal): Promise<FeedWatchToken | null> {
    // A PAGE NOBODY SEES ASKS NOTHING (page-streams.ts `awake`), and a reopen
    // resumes from what the sub-feed holds rather than redrawing it.
    await opts.ctx.streams.awake(signal);
    if (disposed || signal.aborted) return null;
    // THE REOPEN IS A STEP OF THE SUB-FEED'S WALK QUEUE
    // (FeedController.reopen), so no walk pages above a predecessor's keys.
    const response = await ensureChild().reopen(async (resume) => {
      if (disposed || signal.aborted) return null;
      const answer: OpenFeedResponse = await callUnary(
        sub.ctx,
        "OpenFeed",
        (client) => client.openFeed(buildOpenFeedRequest(sub.ctx.workspace, sub.id, resume)),
        OpenFeedResponseSchema,
      );
      return disposed || signal.aborted ? null : answer;
    });
    if (response === null) return null;
    const result = requireCase(response.result, "OpenFeedResponse.result");
    switch (result.case) {
      case "success": {
        return requireMessage(result.value.watch, "OpenFeedSuccess.watch");
      }
      case "error":
        log.error("the daemon refused to re-open a sub-feed after its tail died", {
          operation: "feed.bubble-reopen-refused",
          context: { row: id.value },
        });
        // The sub-feed stops tailing here and the bubble looks merely idle
        // (the audit's N3 row 15), so the footer carries the fact instead.
        reportClientFailure(
          "feed_not_tailing",
          "the daemon refused to re-open a sub-feed after its tail died",
        );
        return null;
      default:
        return unreachableArm("OpenFeedResponse.result", armName(result));
    }
  }

  /**
   * Collapse: abandon the token AND the sub-feed. The watch is cancelled, the
   * child controller disposed with every row it drew, and the composer with
   * it, so the next expansion begins from a fresh `OpenFeed` page.
   */
  function collapse(): void {
    wantOpen = false;
    const above = heightWhollyAboveViewport();
    log.info("collapsing a bubble", {
      operation: "feed.bubble-collapse",
      context: { row: id.value, above_viewport_px: above },
    });
    watch?.cancel();
    watch = null;
    applyExpanded(false);
    discardSubFeed();
    // THE READER'S CONTENT STAYS PUT. Hiding a sub-feed that lies wholly above
    // the viewport shrinks the content above the reader by its height, which
    // would slide what they are reading up; the content-preserving cause moves
    // the feed back by exactly that. Anything at or below the viewport's top
    // is the reader's own view, and a collapse there moves nothing.
    if (above > 0) opts.scroll?.tail.prependCompensation(-above);
  }

  /**
   * The sub-feed's height when it lies WHOLLY above the scroll box's top, else
   * 0. Read before the collapse hides it, off the live layout (reading moves
   * nothing).
   */
  function heightWhollyAboveViewport(): number {
    if (opts.scroll === undefined || !expanded) return 0;
    const box = opts.scroll.box.getBoundingClientRect();
    const sub = panel.getBoundingClientRect();
    return sub.bottom <= box.top ? sub.height : 0;
  }

  /** Dispose the child controller, its rows and the composer: nothing remains. */
  function discardSubFeed(): void {
    const rows = child === null ? 0 : queryAll(panel, FEED_ROW_SELECTOR).length;
    composer?.dispose();
    composer = null;
    child?.dispose();
    child = null;
    log.debug("a collapsed bubble's sub-feed was discarded", {
      operation: "feed.bubble-subfeed-discarded",
      context: { row: id.value, rows },
    });
  }

  /** The refusal, drawn at the control that made the call. */
  function drawRefusal(arm: string, text: string): void {
    clearRefusal();
    const el2 = document.createElement("span");
    el2.className = "refusal";
    el2.setAttribute("data-arm", arm);
    el2.textContent = text;
    // The refusal marks the head, which is the control the reader clicked.
    headLine.append(el2);
  }

  function clearRefusal(): void {
    for (const stale of queryAll(headLine, ".refusal")) stale.remove();
  }

  /** Try the failed open again after the backoff, unless one is already due. */
  function scheduleOpenRetry(): void {
    if (disposed || !wantOpen || cancelRetry !== null) return;
    const delay = retryMs;
    retryMs = Math.min(retryMs * 2, DEFAULT_BACKOFF_MAX_MS);
    cancelRetry = retryAfter(() => {
      cancelRetry = null;
      retryOpen("backoff", delay);
    }, delay);
  }

  /** The link came back: a retry that is due runs now. */
  function retryOpenNow(): void {
    if (cancelRetry === null) return;
    cancelOpenRetry();
    retryOpen("link_restored", 0);
  }

  function retryOpen(cause: string, delayMs: number): void {
    if (disposed || !wantOpen || expanded) return;
    log.info("re-trying a bubble's open that never reached the daemon", {
      operation: "feed.bubble-open-retry",
      context: { row: id.value, cause, delay_ms: delayMs },
    });
    void expand();
  }

  function cancelOpenRetry(): void {
    cancelRetry?.();
    cancelRetry = null;
  }

  function dispose(): void {
    if (disposed) return;
    disposed = true;
    cancelOpenRetry();
    stopWatchingForView();
    stopRetryOnRestore();
    watch?.cancel();
    composer?.dispose();
    child?.dispose();
    stopTicking(el);
    el.remove();
  }
}
