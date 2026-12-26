/**
 * The enablement chip: one power glyph opening the topbar's status run,
 * stating whether THIS WORKSPACE is enabled, i.e. accepts prompts.
 *
 * THE SAME LOOK AND FEEL AS THE REMOTE-CONTROL CHIP, ANOTHER SYMBOL. The glyph
 * is always black and the state arm paints the disc: enabled → green, disabled
 * → white. It is drawn through the topbar's one disc drawing
 * (src/topbar/disc-glyph.ts), and the stylesheet's chip rules name its hooks
 * beside the other chips'.
 *
 * A CONTROL AS WELL AS A STATUS: a click sends
 * `zettel.v1.SetWorkspaceDisabled` with the arm opposite to the one drawn. The
 * endpoint has no toggle, and asking for the state a workspace already holds is
 * not refused, so a click on a stale chip still ends where the reader meant.
 */
import { createControl, type Control } from "../control.js";
import { SetWorkspaceDisabledResponseSchema } from "../../../proto/gen/ts/zettel/v1/endpoint_set_workspace_disabled_pb";
import type { TopbarEnablement } from "../../../proto/gen/ts/frontend/v1/topbar_pb";
import { createLogger } from "../log.js";
import type { SentenceTable } from "../rpc/refuse.js";
import { requireCase, requireMessage, unreachableArm } from "../rpc/strict.js";
import { sendChipToggle } from "./chip-toggle.js";
import type { TopbarContext } from "./context.js";
import { drawDiscGlyph, type DiscGlyph } from "./disc-glyph.js";

const log = createLogger("webapp.topbar.enablement");

/** The power glyph: a broken ring and its stem, on the disc glyphs' 24-unit grid. */
export const POWER_GLYPH_PATHS: readonly string[] = ["M12 3v9", "M17.7 6.3a8 8 0 1 1-11.4 0"];

/** The power glyph on its disc, drawn through the topbar's one disc drawing. */
const POWER_GLYPH: DiscGlyph = {
  glyphClass: "topbar-enablement-glyph",
  discClass: "topbar-enablement-disc",
  paths: POWER_GLYPH_PATHS,
};

/** The state arm's attribute value. The state is REQUIRED, so an unset arm is malformed. */
function stateArm(u: TopbarEnablement): "enabled" | "disabled" {
  const state = requireCase(u.state, "TopbarEnablement.state");
  switch (state.case) {
    case "enabled":
      return "enabled";
    case "disabled":
      return "disabled";
    default: {
      const other: { case: string } = state;
      return unreachableArm("TopbarEnablement.state", other.case);
    }
  }
}

/** SetWorkspaceDisabled answers with the cross-cutting causes alone. */
const SET_WORKSPACE_DISABLED_CAUSES = {} as unknown as SentenceTable;

/** The chip, painted from its state arm, with the daemon's tooltip. */
export function drawTopbarEnablement(u: TopbarEnablement, tc: TopbarContext): HTMLElement {
  const state = stateArm(u);
  const chip = document.createElement("span");
  chip.className = "topbar-enablement";
  chip.setAttribute("data-state", state);
  chip.title = requireMessage(u.tooltip, "TopbarEnablement.tooltip").text;

  const button = createControl();
  button.className = "topbar-enablement-button";
  button.setAttribute("aria-label", state === "enabled" ? "disable workspace" : "enable workspace");
  button.append(drawDiscGlyph(POWER_GLYPH));
  button.addEventListener("click", () => {
    void setWorkspaceDisabled(tc, chip, button, state === "enabled");
  });
  chip.append(button);

  log.debug("drawing the enablement chip", {
    operation: "topbar.enablement",
    context: { state },
  });
  return chip;
}

/** Send `SetWorkspaceDisabled` for this page's workspace and state what it answered. */
async function setWorkspaceDisabled(
  tc: TopbarContext,
  chip: HTMLElement,
  button: Control,
  disable: boolean,
): Promise<void> {
  // AT INFO: a disable ends the workspace's session, the edge someone asks
  // about afterwards.
  log.info("the reader asked to change whether the workspace is disabled", {
    operation: "topbar.enablement-set",
    context: { disable },
  });
  await sendChipToggle(tc, chip, button, {
    rpc: "SetWorkspaceDisabled",
    operation: "topbar.enablement",
    send: (client) =>
      client.setWorkspaceDisabled({
        workspace: tc.ctx.workspace,
        state: disable ? { case: "disable", value: {} } : { case: "enable", value: {} },
      }),
    schema: SetWorkspaceDisabledResponseSchema,
    causes: SET_WORKSPACE_DISABLED_CAUSES,
    onSuccess: () => {
      log.info("whether the workspace is disabled was changed", {
        operation: "topbar.enablement-changed",
        context: { disabled: disable },
      });
    },
  });
}
