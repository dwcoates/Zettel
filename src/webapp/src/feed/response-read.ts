/**
 * response-read — WHAT A RESPONSE'S BUBBLE IS DRAWN FROM, read off the wire
 * with everything its card refuses refused, and nothing drawn or recorded.
 *
 * TWO CALLERS, ONE READING. The card reads a response through here before it
 * draws any of it (cards/response.ts), and so does the proof that a waiting
 * push may be replaced undrawn (feed-delivery.ts). A check added here is in
 * both; a check added to the card alone is one the proof does not know, so the
 * push it would refuse could go unreported.
 *
 * It is its own module because the feed core reads it, and the core never
 * imports a card (row-renderers.ts).
 */
import type { FeedResponse, FeedResponseRevision } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import type { ParsedProse } from "../../../../proto/gen/ts/frontend/v1/prose_pb";
import { proseSource } from "../bubble/body.js";
import { revealPaceOf, type RevealPace } from "../reveal-pace.js";
import { requireCase, requireMessage, unreachableArm } from "../rpc/strict.js";

/** Where a revision of a response stands, as the bubble draws it. */
export interface DrawnRevision {
  readonly pending: boolean;
  /** Why the last revision failed, in the daemon's words. */
  readonly failed?: string;
}

/** A response, read. */
export interface ReadResponse {
  readonly prose: ParsedProse;
  /** The pace its text types out at; none for a draw that shows it whole. */
  readonly pace: RevealPace | undefined;
  readonly revision: DrawnRevision;
}

/** Read U, the response at PATH, refusing what its bubble cannot be drawn from. */
export function readFeedResponse(u: FeedResponse, path: string): ReadResponse {
  const result = requireCase(u.result, `${path}.result`);
  const revision = readResponseRevision(u.revision, `${path}.revision`);
  switch (result.case) {
    case "update":
    case "success": {
      const at = `${path}.${result.case}`;
      const prose = readProseOf(result.value, at);
      return { prose, pace: revealPaceOf(result.value.revealPace, `${at}.reveal_pace`), revision };
    }
    case "error":
      return { prose: readProseOf(result.value, `${path}.error`), pace: undefined, revision };
    default: {
      // The narrowed value is `never` here, which is the compile-time half of
      // the guarantee; the run-time half still needs the arm's NAME, and an arm
      // a NEWER daemon set is exactly the case that reaches this line.
      const other: { case: string } = result;
      return unreachableArm(`${path}.result`, other.case);
    }
  }
}

/** The prose of ARM, a response's state at PATH, with the source it was parsed from. */
function readProseOf(arm: { readonly prose?: { readonly prose?: ParsedProse } }, path: string): ParsedProse {
  const prose = requireMessage(requireMessage(arm.prose, `${path}.prose`).prose, `${path}.prose.prose`);
  proseSource(prose);
  return prose;
}

/** Read FeedResponse.revision; an arm a newer daemon set is refused. */
export function readResponseRevision(u: FeedResponseRevision | undefined, path: string): DrawnRevision {
  if (u === undefined) return { pending: false };
  const state = requireCase(u.state, `${path}.state`);
  switch (state.case) {
    case "pending":
      return { pending: true };
    case "failed":
      return { pending: false, failed: state.value.text };
    default: {
      const other: { case: string } = state;
      return unreachableArm(`${path}.state`, other.case);
    }
  }
}
