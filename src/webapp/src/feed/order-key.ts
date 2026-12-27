/**
 * order-key — WHERE A ROW SITS IN ITS FEED (`FeedRow.order`), read by the feed
 * that places it (feed-view.ts) and by the proof that a waiting push of it may
 * be replaced undrawn (feed-delivery.ts).
 */
import type { FeedRow } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { MalformedView } from "../rpc/malformed.js";
import { requireMessage } from "../rpc/strict.js";

/**
 * ROW's place in its feed: the daemon's `FeedRow.order` key, verbatim.
 *
 * REQUIRED on every row a page or a push carries, a removal included; a row
 * without it, or with an empty key, is a malformed view — refused, never
 * defaulted to where it happened to arrive.
 */
export function orderKeyOf(row: FeedRow): string {
  const key = requireMessage(row.order, "FeedRow.order").key;
  if (key === "")
    throw new MalformedView(
      "FeedRow.order.key",
      "a feed row's order key is empty",
    );
  return key;
}
