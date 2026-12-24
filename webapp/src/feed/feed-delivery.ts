/**
 * feed-delivery — HOW A FEED'S PUSHES WAIT TO BE DRAWN, the root feed's and
 * every open sub-feed's alike.
 *
 * A PUSH STATES ITS ROW WHOLE, so of two pushes of one row waiting to be
 * drawn, the older is a state nobody would ever see. The newer one takes its
 * place in the queue, and the row is drawn once, in its newest state
 * (page-streams.ts `FrameDelivery`).
 *
 * WHAT ONE PUSH MAY TAKE THE PLACE OF is ruled here:
 *   - the same row, at the same place in the feed (`FeedRow.order`), of the
 *     same kind (its arm, and its unit when it is activity). A row that moved
 *     or changed kind is drawn in every step it took.
 *   - NOTHING ACROSS A BARRIER. A newer push takes its row's place ahead of
 *     other rows' pushes, which is harmless while they are plain upserts and
 *     is not for anything else. Every push that is not a row upsert (a
 *     selection, a held change, an overlay, a composer entry) is one, and so
 *     are the rows whose drawing does more than draw them: a removal, a
 *     person's prompt (its first live draw parks the feed and ends the prompt
 *     echo) and a separation (its first live draw drops the rows above it).
 *   - A MALFORMED STATE IS REFUSED ONLY WHERE IT WOULD BE DRAWN. A field this
 *     build does not know is refused before any push waits (the page's stream
 *     checks every frame whole), so what is left is a row its card refuses,
 *     and one replaced before its draw is a state no reader would have met.
 *   - a row that names no id, place or kind is a barrier too, so it is drawn,
 *     and refused, exactly where it arrived.
 */
import type { FeedRow } from "../../../proto/gen/ts/frontend/v1/feed_pb";
import type { WatchFeedResponse } from "../../../proto/gen/ts/zettel/v1/endpoint_watch_feed_pb";
import { pageDrawPace, type DrawPace } from "../draw-pace.js";
import type { FrameDelivery, FrameRelation } from "../rpc/page-streams.js";
import type { StreamContext } from "../rpc/streams.js";

/** The rpc a feed's tail stands for, on every record and cost of it. */
export const FEED_STREAM = "WatchFeed";

/** The rows that end an unshown page's rest. */
const ENDS_REST: ReadonlySet<FeedRow["row"]["case"]> = new Set(["userPrompt", "turnEnded"]);

/** The row a push replaces whole and does nothing else to, or null for a barrier. */
function plainUpsert(push: WatchFeedResponse): { id: string; place: string; kind: string } | null {
  const row: FeedRow | undefined = push.row;
  const id = row?.id?.value;
  const place = row?.order?.key;
  if (row === undefined || id === undefined || id === "" || place === undefined || place === "") return null;
  switch (row.row.case) {
    case undefined:
    case "removed":
    case "userPrompt":
    case "separation":
      return null;
    case "activity": {
      const unit = row.row.value.unit.case;
      return unit === undefined ? null : { id, place, kind: `activity.${unit}` };
    }
    default:
      return { id, place, kind: row.row.case };
  }
}

/** What ARRIVING, a feed's newest push, is to WAITING, one not yet drawn. */
export function relateFeedPushes(waiting: WatchFeedResponse, arriving: WatchFeedResponse): FrameRelation {
  const newer = plainUpsert(arriving);
  const older = newer === null ? null : plainUpsert(waiting);
  if (newer === null || older === null) return "barrier";
  if (newer.id !== older.id) return "passes";
  return newer.place === older.place && newer.kind === older.kind ? "supersedes" : "barrier";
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
