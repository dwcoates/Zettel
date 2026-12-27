/**
 * feed-delivery — HOW A FEED'S PUSHES WAIT TO BE DRAWN, the root feed's and
 * every open sub-feed's alike.
 *
 * A PUSH STATES ITS ROW WHOLE, so of two pushes of one row waiting to be
 * drawn, the older is a state nobody would ever see. The newer one takes its
 * place in the queue, and the row is drawn once, in its newest state
 * (page-streams.ts `FrameDelivery`).
 *
 * A PUSH IS REPLACED ONLY WHEN ITS DRAW IS PROVEN TO REFUSE NOTHING, so a
 * malformed one is always drawn, refused and reported where it arrived, and
 * never goes unsaid because a newer push came first. What may be replaced:
 *   - AN ARRIVING RESPONSE AND NOTHING ELSE: a push of `activity.response`
 *     still in its `update` arm (an answer or a thought being typed). They are
 *     nearly all of a feed's pushes (338,835 of 355,120 on the day this was
 *     ruled, 2026-12-23), and every other kind is drawn in every step it took,
 *     so its card needs no proof here. A vendor's notice is another card, and
 *     a revision's draw ends a selection, so neither is one.
 *   - by a newer push of the same response, arriving still or settled, at the
 *     same place in the feed (`FeedRow.order`).
 *   - ONCE PROVEN (`provenToDraw`). The proof is the drawing's own reading: it
 *     calls the readers the draw calls (the row's place and hover stamp, the
 *     response, its answers, every block of its prose), so what the draw would
 *     refuse, the proof refuses. A CHECK ADDED TO THE DRAW GOES IN ONE OF
 *     THOSE READERS, never beside it, or this rule loses its report.
 *   - WITH NOTHING BETWEEN THE TWO BUT OTHER SUCH PUSHES. Everything else (a
 *     push of any other kind or of no row, one not proven) is a barrier: it is
 *     drawn where it arrived, and nothing crosses it.
 *
 * WHAT THE PROOF CANNOT SAY is what the page itself refuses whatever the push
 * holds: a bubble with no width to measure, and a row's place held against the
 * rows on the page. The newer push is drawn on the same page and at the same
 * place, so it meets the same refusal.
 */
import { toBinary } from "@bufbuild/protobuf";
import type { FeedResponse, FeedRow } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { WatchFeedResponseSchema, type WatchFeedResponse } from "../../../../proto/gen/ts/zettel/v1/endpoint_watch_feed_pb";
import { proveProse } from "../bubble/body.js";
import { pageDrawPace, type DrawPace } from "../draw-pace.js";
import { errorCause } from "../error-cause.js";
import { createLogger } from "../log.js";
import type { FrameDelivery, FrameRelation } from "../rpc/page-streams.js";
import type { StreamContext } from "../rpc/streams.js";
import type { PushShape } from "../stream-cost.js";
import { readAnswers } from "./entries.js";
import { readRowHover } from "./hover-stamp.js";
import { orderKeyOf } from "./order-key.js";
import { readFeedResponse } from "./response-read.js";

const log = createLogger("webapp.feed.feed-delivery");

/** The rpc a feed's tail stands for, on every record and cost of it. */
export const FEED_STREAM = "WatchFeed";

/** What PUSH was, for the record of a feed's slowest one: the kind of row it carried, or what it carried beside one. */
export function describeFeedPush(push: WatchFeedResponse): PushShape {
  return { kind: kindOf(push), bytes: toBinary(WatchFeedResponseSchema, push).byteLength };
}

/** The kind of thing PUSH carries. A thought and an answer are one arm of the wire, and are told apart. */
function kindOf(push: WatchFeedResponse): string {
  const arm = push.row?.row;
  if (arm === undefined) return BESIDE_THE_ROW.find((name) => push[name] !== undefined) ?? "none";
  if (arm.case !== "activity") return arm.case ?? "unset";
  const { unit } = arm.value;
  const thought = unit.case === "response" && unit.value.thinking;
  return `activity.${thought ? "thinking" : (unit.case ?? "unset")}`;
}

/** The rows that end an unshown page's rest. */
const ENDS_REST: ReadonlySet<FeedRow["row"]["case"]> = new Set(["userPrompt", "turnEnded"]);

/** Every field a push may carry beside its row, each of which its draw acts on. */
const BESIDE_THE_ROW = WatchFeedResponseSchema.fields
  .map((field) => field.localName as keyof WatchFeedResponse)
  .filter((name) => name !== "row");

/** A push that draws a response's bubble and does nothing else. */
interface ResponsePush {
  readonly id: string;
  readonly place: string;
  readonly row: FeedRow;
  readonly response: FeedResponse;
}

/** PUSH as one that only draws a response's bubble, or null when it is any other. */
function responsePush(push: WatchFeedResponse): ResponsePush | null {
  const { row } = push;
  const id = row?.id?.value ?? "";
  const place = row?.order?.key ?? "";
  if (row === undefined || id === "" || place === "") return null;
  if (row.row.case !== "activity" || row.row.value.unit.case !== "response") return null;
  if (BESIDE_THE_ROW.some((name) => push[name] !== undefined)) return null;
  const response = row.row.value.unit.value;
  if (response.result.case === undefined || response.notice !== undefined) return null;
  return { id, place, row, response };
}

/** Each push asked about once, and whether its draw is proven to refuse nothing. */
const proven = new WeakMap<WatchFeedResponse, boolean>();

/**
 * Whether drawing PUSH, whose response ITS is, is proven to refuse nothing.
 * Asked again it answers what it found, since a push never changes. What the
 * proof throws on is REPORTED BY THE DRAW, which the push then gets: here it is
 * only noted at debug, so a refusal is never reported twice.
 */
function provenToDraw(push: WatchFeedResponse, its: ResponsePush): boolean {
  const known = proven.get(push);
  if (known !== undefined) return known;
  let draws = true;
  try {
    orderKeyOf(its.row);
    readRowHover(its.row);
    const { prose } = readFeedResponse(its.response, "FeedResponse");
    readAnswers(its.response.answers);
    proveProse(prose);
  } catch (err) {
    draws = false;
    log.debug("a waiting push is not proven to draw; it is drawn where it arrived", {
      operation: "feed.push-unproven",
      context: { row: its.id, cause: errorCause(err) },
    });
  }
  proven.set(push, draws);
  return draws;
}

/** What ARRIVING, a feed's newest push, is to WAITING, one not yet drawn. */
export function relateFeedPushes(waiting: WatchFeedResponse, arriving: WatchFeedResponse): FrameRelation {
  const newer = responsePush(arriving);
  const older = newer === null ? null : responsePush(waiting);
  if (newer === null || older === null) return "barrier";
  if (older.response.result.case !== "update" || older.response.revision !== undefined) return "barrier";
  if (newer.id === older.id && newer.place !== older.place) return "barrier";
  if (!provenToDraw(waiting, older)) return "barrier";
  return newer.id === older.id ? "supersedes" : "passes";
}

/** How the pushes of a feed on CTX's page wait to be drawn, at PACE, the page's own. */
export function feedDelivery(
  ctx: Pick<StreamContext, "noteStreamSuperseded">,
  pace: DrawPace = pageDrawPace(),
): FrameDelivery<WatchFeedResponse> {
  return {
    relate: relateFeedPushes,
    // A PERSON'S PROMPT ENDS AN UNSHOWN PAGE'S REST: its draw is the end of
    // the prompt echo (prompt-echo.ts), which a reader who sent it and
    // switched away would otherwise be charged the rest for. So does the end of
    // a turn, with all that waited before it: a reader who switches in once the
    // turn is over finds it drawn, at a tail that does not move. So does a push
    // that is no row: it is rare, and a selection drawn after the switch that
    // showed the page would move the view the switch had just placed.
    urgent: (arriving) => arriving.row === undefined || ENDS_REST.has(arriving.row.row.case),
    superseded: () => ctx.noteStreamSuperseded?.(FEED_STREAM),
    pace,
  };
}
