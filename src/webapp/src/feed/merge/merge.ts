/**
 * merge — THE MERGE BUBBLE'S HEAD: one line for a whole workspace merge.
 *
 * THIS ROW IS THE HEAD ONLY. The bubble is a SUB-FEED addressed by this row's
 * own `FeedId`, opened through exactly the subagent bubble's plumbing
 * (OpenFeed → WatchFeed, collapse → cancel); the tabs and their content are
 * rows of that feed, never fields here. A merge-specific loader would be a
 * defect, and the head is what makes the laziness pay: a settled merge from
 * deep history draws completely without opening anything.
 *
 * THE ARM IS THE STATE OF THE MERGE AS A WHOLE, not of whatever step is
 * running: "what it is doing right now" is the last tab of the sub-feed. So the
 * head badge says waiting / merging / merged / failed / abandoned and no more —
 * no counts (R5), no phase word derived from a table the client would own. A
 * live merge's word is the daemon's stage (`frontend.v1.FeedMergeUpdate.stage`):
 * `waiting` while it waits in line, `merging` once it is worked on.
 *
 * A PAUSED QUEUE SHOWS ON THE HEAD (owner request, 2026-10-23): while the
 * live arm carries `frontend.v1.FeedMergeUpdate.paused`, a "paused" pill in the
 * paused amber follows the stage badge and the head is marked `data-paused`,
 * which the stylesheet tints the whole bubble by, folded and expanded alike.
 *
 * THE CLOCK CLOSES THE HEAD'S RIGHT END, after the landed commit and the
 * switch (`HEAD_CLOCK_CLASS`, owner request 2026-10-18), at the badge's size.
 *
 * THE CLOCK IS THE CLIENT'S: the wire ships `started_at_ms` (the enqueue
 * instant while queued, the admission instant once popped, as the daemon
 * resolves it) and, on the terminal arms only, `ended_at_ms` — because an
 * end instant means nothing while the run is live. A live head counts up through the shared ticker; a
 * settled one shows the span that ran and stops.
 *
 * THE GLYPH NAME IS VOCABULARY, NOT DATA. `glyph.icon` is a name from the
 * shared render vocabulary, and a name this build has not caught up with draws
 * the generic merge glyph with a warning rather than failing the row: the head
 * is the only thing standing between the reader and a merge they cannot see.
 */
import { PAUSED_WORD, liveMerge, mergeRecordWord, type LiveMerge } from "../../merge-record.js";
import { reservedLiveElapsedClock, reservedSettledElapsedClock } from "../../elapsed-clock.js";
import { renderExternalLink, renderMergeCommitLink } from "../../link.js";
import { createLogger } from "../../log.js";
import { msOf, requireCase, requireMessage, unreachableArm } from "../../rpc/strict.js";
import { FEED_MERGE_HEAD_GLYPH } from "../../vocab.js";
import { MERGE_GLYPH, MERGE_GLYPH_NAMES } from "../../merge-glyph.js";
import { asHeadClock } from "../cards/tool-head.js";
import { armName } from "../renderers.js";
import type { RowContext } from "../renderers.js";
import { stopTicking } from "../ticking.js";
import { workspaceName } from "./workspace-name.js";
import { drawPausedMark } from "./paused.js";
import { drawFeedMergeVersion } from "./version.js";
import type {
  FeedMerge,
  FeedMergeError,
  FeedMergeGlyph,
  FeedMergeHead,
  FeedMergeBranchLine,
  FeedMergeBranchLineTarget,
  FeedMergeRuntime,
  FeedMergeSuccess,
} from "../../../../../proto/gen/ts/frontend/v1/feed_pb";
import { decorativeElement } from "../../dom.js";

const log = createLogger("webapp.feed.merge.merge");

const PATH = "FeedMerge";

/** A live head stored with no record says so, never a guessed word. */
export const UNRECORDED_WORD = "status not recorded";

/** The head line. */
export function drawFeedMerge(msg: FeedMerge, rc: RowContext): HTMLElement {
  const result = requireCase(msg.result, `${PATH}.result`);
  const head = requireMessage(msg.head, `${PATH}.head`);
  log.debug("drawing a merge head as {case}", {
    operation: "merge.draw-head",
    context: { arm: result.case },
  }, { case: result.case });

  const el = document.createElement("div");
  el.className = "merge-head";
  el.append(drawFeedMergeHead(head, rc));
  // A BATCH'S BUBBLE LISTS ITS MERGES, each name opening its workspace.
  const members = head.record?.members ?? [];
  if (members.length > 1) {
    const list = document.createElement("span");
    list.className = "merge-members";
    list.append(...members.map((m) => workspaceName(rc, requireMessage(m.workspace, `${PATH}.head.record.members.workspace`))));
    el.append(list);
  }
  // THE HEAD'S RIGHT END: the landed commit, then the clock. One box, pushed right by the stylesheet, so they never split the
  // line's free space between them. Each arm closes the head with it, so the
  // drawn order is the order read.
  const end = document.createElement("span");
  end.className = "merge-head-end";
  const runtime = requireMessage(head.runtime, `${PATH}.head.runtime`);
  switch (result.case) {
    case "update":
      el.setAttribute("data-state", "update");
      appendLiveStanding(el, end, liveMerge(head.record, `${PATH}.head.record`), head, runtime, rc);
      return el;
    case "success": {
      el.setAttribute("data-state", "success");
      // LANDED IS NOT MERGED WHILE ITS DEPLOY RUNS: the record stays live on
      // "deploying", and the head says so until it ends.
      const deploying = liveMerge(head.record, `${PATH}.head.record`);
      if (deploying !== undefined) {
        if (result.value.commit !== "") end.prepend(drawFeedMergeCommit(result.value, rc));
        appendLiveStanding(el, end, deploying, head, runtime, rc);
        return el;
      }
      el.append(mergeBadge(settledWord(head, "merged"), "is-succeeded"));
      end.append(settledClock(runtime, msOf(result.value.endedAtMs, `${PATH}.success.ended_at_ms`)));
      // THE VERSION A MERGE ONTO ZETTEL'S MASTER LANDED AS, when the
      // daemon resolved one (version.ts).
      if (head.version !== undefined) {
        el.append(drawFeedMergeVersion(head.version));
      }
      // THE COMMIT SHOWS ONLY WHILE THE BUBBLE IS EXPANDED (the stylesheet
      // hides it on a folded bubble's head), and opens its branch's log.
      // A landing whose commit is not known draws none.
      if (result.value.commit !== "") end.prepend(drawFeedMergeCommit(result.value, rc));
      el.append(end);
      // A CARD'S TIMER STOPS THE MOMENT ITS UNIT SETTLES: the clock beside a
      // landed merge is the span the MESSAGE reports, and nothing on this
      // element ticks past it.
      stopTicking(el);
      return el;
    }
    case "error":
      el.append(drawFeedMergeError(result.value, head));
      end.append(settledClock(runtime, msOf(result.value.endedAtMs, `${PATH}.error.ended_at_ms`)));
      el.setAttribute(
        "data-state",
        requireCase(result.value.reason, `${PATH}.error.reason`).case,
      );
      el.append(end);
      stopTicking(el);
      return el;
    default:
      return unreachableArm(`${PATH}.result`, armName(result));
  }
}

/**
 * The landed commit: a link to its branch's log when the head says where it
 * landed. A head recorded before heads carried `landed_on` draws the commit as
 * plain text, since there is no log to name.
 */
export function drawFeedMergeCommit(success: FeedMergeSuccess, rc: RowContext): HTMLElement {
  if (success.landedOn !== undefined) {
    return renderMergeCommitLink(rc.ctx, success.commit, success.landedOn);
  }
  return drawMergeCommitText(success.commit);
}

/** A commit drawn as plain text, in the merge bubble's commit face. */
export function drawMergeCommitText(commit: string): HTMLElement {
  const el = document.createElement("span");
  el.className = "merge-commit";
  el.textContent = commit;
  return el;
}

/** The constant props of the head: the kind glyph and the branch line. */
export function drawFeedMergeHead(head: FeedMergeHead, rc: RowContext): HTMLElement {
  const el = document.createElement("span");
  el.className = "merge-head-props";
  el.append(drawFeedMergeGlyph(requireMessage(head.glyph, `${PATH}.head.glyph`)));
  el.append(drawFeedMergeBranchLine(requireMessage(head.branchLine, `${PATH}.head.branchLine`), rc));
  return el;
}

/**
 * The kind glyph.
 *
 * An unknown name is DRAWN GENERICALLY AND LOGGED, never thrown: the name comes
 * from a shared vocabulary both sides evolve, and losing a whole merge row over
 * an icon this build has not learned would trade the substance for decoration.
 */
export function drawFeedMergeGlyph(glyph: FeedMergeGlyph): HTMLElement {
  return drawMergeGlyphIcon(glyph.icon);
}

/**
 * The glyph a merge-styled head draws for the vocabulary's icon NAME: the
 * merge head's, and every head drawn in its look (a child's bubble).
 */
export function drawMergeGlyphIcon(icon: string): HTMLElement {
  const el = decorativeElement("span", "merge-glyph");
  el.setAttribute("data-glyph", icon);
  const known = MERGE_GLYPH_NAMES[icon];
  if (known === undefined) {
    log.warn("merge glyph '{icon}' is not one this build draws; using the generic one", {
      operation: "merge.unknown-glyph",
      context: { known: FEED_MERGE_HEAD_GLYPH },
      dedupKey: `merge.glyph:${icon}`,
    }, { icon });
    el.textContent = MERGE_GLYPH;
    return el;
  }
  el.textContent = known;
  return el;
}

/** The arrow the branch line draws between its source and its target. */
export const BRANCH_LINE_ARROW = " → ";

/**
 * The branch line: the source, the arrow, then the target, each drawn
 * verbatim. A line with no target (what the merge lands could not be read)
 * draws its source alone, with no arrow.
 */
export function drawFeedMergeBranchLine(line: FeedMergeBranchLine, rc: RowContext): HTMLElement {
  const el = document.createElement("span");
  el.className = "merge-label";
  el.append(requireMessage(line.source, `${PATH}.head.branchLine.source`).text);
  if (line.target === undefined) return el;
  el.append(BRANCH_LINE_ARROW, drawFeedMergeBranchLineTarget(line.target, rc));
  return el;
}

/** The class a target that opens its pull request carries. */
export const BRANCH_LINE_TARGET_LINK_CLASS = "merge-label-target";

/**
 * The target: plain text, or, for a merge that deploys through a pull
 * request, a link that opens it through OpenExternal in the Chrome profile of
 * the workspace's login (link.ts), never in the page.
 */
export function drawFeedMergeBranchLineTarget(target: FeedMergeBranchLineTarget, rc: RowContext): Node {
  return drawBranchTarget(target.text, target.pullRequest?.url, rc);
}

/**
 * Where a merge-styled head says the work lands: TEXT, plain, or for work that
 * deploys through a pull request at URL, a link that opens it through
 * OpenExternal (link.ts), never in the page. The merge head's target and every
 * head drawn in its look (a child's bubble) draw it here.
 */
export function drawBranchTarget(text: string, url: string | undefined, rc: RowContext): Node {
  if (url === undefined) return document.createTextNode(text);
  const link = renderExternalLink(rc.ctx, { text, url });
  link.classList.add(BRANCH_LINE_TARGET_LINK_CLASS);
  return link;
}

/**
 * The terminal failure arms: why it did not land. This draws the bubble's
 * HEAD, always visible whether folded or expanded, so it carries only the
 * badge — the daemon's full resolved sentence is long and belongs in the
 * expanded body alone (each tab's own outcome summary, drawSummary in
 * tab-row.ts/merge-body.ts/tab-panels.ts), never duplicated in the collapsed row.
 */
export function drawFeedMergeError(error: FeedMergeError, head: FeedMergeHead): HTMLElement {
  const reason = requireCase(error.reason, `${PATH}.error.reason`);
  const el = document.createElement("span");
  el.className = "merge-error";
  switch (reason.case) {
    case "failed":
      el.append(mergeBadge(settledWord(head, "failed"), "is-failed"));
      return el;
    case "abandoned":
      el.append(mergeBadge(settledWord(head, "abandoned"), "is-abandoned"));
      return el;
    default:
      return unreachableArm(`${PATH}.error.reason`, armName(reason));
  }
}

/**
 * A settled head's word: its record's, or, for a head stored before heads
 * carried one, RESULTWORD, the arm it settled with.
 */
function settledWord(head: FeedMergeHead, resultWord: string): string {
  return head.record === undefined ? resultWord : mergeRecordWord(head.record, `${PATH}.head.record`);
}

/**
 * A live head's badge, paused mark and clock. THE BADGE COMES BEFORE THE CLOCK
 * (owner ruling, 2026-10-11). The clock counts the merge's whole time in its
 * queue, off the record; a head with no record says it has none.
 */
function appendLiveStanding(
  el: HTMLElement,
  end: HTMLElement,
  merge: LiveMerge | undefined,
  head: FeedMergeHead,
  runtime: FeedMergeRuntime,
  rc: RowContext,
): void {
  el.append(mergeBadge(merge?.word ?? UNRECORDED_WORD, "is-live"));
  if (merge?.paused === true) {
    el.setAttribute("data-paused", "");
    el.append(drawPausedMark("merge-badge is-paused", PAUSED_WORD));
  }
  end.append(
    head.record === undefined
      ? drawLiveClock(runtime, rc)
      : liveMergeClock(msOf(head.record.queuedAtMs, `${PATH}.head.record.queued_at_ms`), rc),
  );
  el.append(end);
}

/**
 * A merge-styled head's badge: the word for the work as a whole, in its tone
 * (`is-live`, `is-succeeded`, `is-failed`). No counts (R5). Shared with a
 * child's row (child.ts).
 */
export function mergeBadge(word: string, tone: string): HTMLElement {
  const el = document.createElement("span");
  el.className = `merge-badge ${tone}`;
  el.textContent = word;
  return el;
}

/**
 * The live clock, counting up from the daemon's resolved origin: the enqueue
 * instant while the merge waits, its admission once it is being worked on.
 */
function drawLiveClock(runtime: FeedMergeRuntime, rc: RowContext): HTMLElement {
  return liveMergeClock(msOf(runtime.startedAtMs, `${PATH}.head.runtime.started_at_ms`), rc);
}

/** A merge-styled head's live clock, counting up from STARTEDMS. */
export function liveMergeClock(startedMs: number, rc: RowContext): HTMLElement {
  return asHeadClock(reservedLiveElapsedClock(rc.ctx.ticker, "merge-clock", startedMs));
}

/** The settled clock: the span that ran, stopped where it stopped. */
function settledClock(runtime: FeedMergeRuntime, endedMs: number): HTMLElement {
  return settledMergeClock(endedMs - msOf(runtime.startedAtMs, `${PATH}.head.runtime.started_at_ms`));
}

/** A merge-styled head's settled clock: the SPANMS that ran, stopped. */
export function settledMergeClock(spanMs: number): HTMLElement {
  return asHeadClock(reservedSettledElapsedClock("merge-clock", spanMs));
}
