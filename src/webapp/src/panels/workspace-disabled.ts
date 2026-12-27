/**
 * workspace-disabled — the card a DISABLED workspace's feed carries.
 *
 * The daemon refuses every prompt to a disabled workspace and runs no session
 * for it. The card says so in the daemon's own sentence, verbatim, and is
 * removed when the workspace is enabled.
 */
import type { FeedWorkspaceDisabled } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import type { RowContext } from "../feed/cards/context.js";
import { createLogger } from "../log.js";
import { requireMessage } from "../rpc/strict.js";

const log = createLogger("webapp.panels.workspace-disabled");

/** The disabled workspace's card. */
export function drawFeedWorkspaceDisabled(u: FeedWorkspaceDisabled, _rc: RowContext): HTMLElement {
  const notice = requireMessage(u.notice, "FeedWorkspaceDisabled.notice");
  log.debug("drawing the disabled workspace's card", {
    operation: "panels.workspace-disabled",
    context: {},
  });
  const card = document.createElement("div");
  card.className = "workspace-disabled";
  card.setAttribute("role", "status");
  card.textContent = notice.text;
  return card;
}
