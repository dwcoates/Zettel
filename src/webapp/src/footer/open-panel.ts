/**
 * open-panel — WHICH PANEL OF THE FOOTER THE READER LEFT OPEN, and who keeps
 * it between loads of the page.
 *
 * THE DAEMON KEEPS IT, per workspace. The page is told it once, with its
 * adoption (`WebWorkspacePageAgent.footer_panel`), and tells the daemon each
 * change of it (`SetFooterPanel`). It was the page's own `localStorage` before,
 * which belongs to the page's host name: a spare page (host/spare.ts) becomes
 * its workspace's page at another host name than the workspace's own, and has
 * none of what that one stored.
 *
 * NEVER TOLD IS NOT CLOSED. The daemon says so for a workspace whose choice no
 * page has told it, and the page then opens on what its own storage holds from
 * before and tells that once, closed included. So no footer opens closed for
 * having been remembered in the old place.
 *
 * A DAEMON THAT KEEPS NONE (one from before the field, met in a rollback or
 * before a deploy reaches it) leaves the choice in `localStorage`, as before.
 *
 * ONE CALL AT A TIME, THE LATEST CHOICE NEXT: the daemon keeps the last word
 * it is told, so two calls in flight could land in the wrong order.
 */
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import type { WebWorkspacePageFooterPanel } from "../../../../proto/gen/ts/zettel/v1/endpoint_adopt_web_workspace_pb";
import {
  SetFooterPanelRequestSchema,
  SetFooterPanelResponseSchema,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_set_footer_panel_pb";
import type { FooterPanelSchema } from "../../../../proto/gen/ts/frontend/v1/footer_pb";
import { createLogger } from "../log.js";
import type { AppContext } from "../rpc/context.js";
import { controlCall } from "../rpc/control-call.js";
import { requireCase, unreachableArm } from "../rpc/strict.js";
import { FOOTER_PANELS, type FooterPanel } from "./expanded.js";

const log = createLogger("webapp.footer.open-panel");

/**
 * What the daemon keeps of the workspace's open panel: the panel (null for a
 * closed section), or that no page ever told it one. A daemon that keeps none
 * at all is `undefined` wherever this is optional.
 */
export type KeptPanel = "never-told" | { readonly panel: FooterPanel | null };

/** The reader's open panel, as the footer reads and changes it. */
export interface OpenPanel {
  /** The panel the reader left open before this page booted, or null. */
  readonly initial: FooterPanel | null;
  /** The reader has PANEL open now, or nothing. Kept from here on. */
  choose(panel: FooterPanel | null): void;
  /**
   * The page moved to another daemon, which keeps KEPT: tell it the page's own
   * choice when that differs, since the choice stands and only its keeper is
   * new.
   */
  settle(kept: KeptPanel | undefined): void;
}

/** STANDING, as the adoption's answer carries it, read into what the page keeps. */
export function keptPanel(standing: WebWorkspacePageFooterPanel): KeptPanel {
  const path = "WebWorkspacePageFooterPanel.standing";
  const arm = requireCase(standing.standing, path);
  switch (arm.case) {
    case "neverTold":
      return "never-told";
    case "closed":
      return { panel: null };
    case "open": {
      // A PANEL THIS BUILD DOES NOT KNOW was told by a newer one: it opens as
      // nothing (frontend.v1.FooterPanel).
      const named = arm.value.panel.case;
      if (named === undefined) {
        log.info("the reader's open footer panel is one this build does not draw", {
          operation: "footer.kept-panel-unknown",
          context: {},
        });
        return { panel: null };
      }
      return { panel: named };
    }
    default: {
      const other: { case: string } = arm;
      return unreachableArm(path, other.case);
    }
  }
}

/** Where the open panel was remembered, per workspace, before the daemon kept it. */
export function panelStorageKey(workspaceId: string): string {
  return `zettel.footer.panel.${workspaceId}`;
}

/**
 * Keep the open panel of CTX's workspace, KEPT being what the daemon holds of
 * it as the page boots.
 */
export function createOpenPanel(ctx: AppContext, kept: KeptPanel | undefined): OpenPanel {
  const initial = kept === undefined || kept === "never-told" ? readSelection(ctx) : kept.panel;
  /** The reader's choice now. */
  let wanted = initial;
  /** What the daemon holds; undefined while it was never told one. */
  let told: FooterPanel | null | undefined;
  /** Whether the daemon keeps the choice, rather than the page's storage. */
  let daemonKeeps = false;
  /** Whether a call is in flight. */
  let telling = false;

  /** Tell the daemon until it holds what the reader wants, or a call fails. */
  async function tell(): Promise<void> {
    if (telling) return;
    telling = true;
    try {
      while (daemonKeeps && told !== wanted) {
        const choice = wanted;
        if (await setFooterPanel(ctx, choice)) {
          told = choice;
          // THE OLD COPY GOES once the daemon holds the choice, so a page the
          // daemon answers `never-told` again can only be one it never had.
          writeSelection(ctx, null);
        } else if (choice === wanted) {
          // RECORDED AND FILED by the call. The next choice asks again.
          return;
        }
      }
    } finally {
      telling = false;
    }
  }

  function keep(standing: KeptPanel | undefined): void {
    daemonKeeps = standing !== undefined;
    if (standing === undefined) {
      writeSelection(ctx, wanted);
      return;
    }
    told = standing === "never-told" ? undefined : standing.panel;
    void tell();
  }

  if (kept !== undefined) keep(kept);

  return {
    initial,
    choose(panel) {
      wanted = panel;
      if (daemonKeeps) void tell();
      else writeSelection(ctx, panel);
    },
    settle: keep,
  };
}

/** Tell the daemon PANEL is the reader's open one; whether it holds it now. */
async function setFooterPanel(ctx: AppContext, panel: FooterPanel | null): Promise<boolean> {
  const success = await controlCall(ctx, {
    rpc: "SetFooterPanel",
    what: "remember the footer's open panel",
    send: (client) =>
      client.setFooterPanel(
        create(SetFooterPanelRequestSchema, {
          workspace: ctx.workspace,
          choice:
            panel === null
              ? { case: "closed", value: {} }
              : { case: "open", value: { panel: panelNamed(panel) } },
        }),
      ),
    schema: SetFooterPanelResponseSchema,
    result: (response) => response.result,
    refusals: {},
    refusedOperation: "footer.set-panel-refused",
    context: { panel: panel ?? "closed" },
  });
  return success !== undefined;
}

/** PANEL as the wire names it: the arm is the name. */
function panelNamed(panel: FooterPanel): NonNullable<MessageInitShape<typeof FooterPanelSchema>["panel"]> {
  return { case: panel, value: {} };
}

/**
 * Panel names an older build stored and this one no longer draws: the merge
 * tests panel (`mergeTests`), retired when a merge stopped drawing anything in
 * the expanded footer.
 */
export const RETIRED_FOOTER_PANELS: readonly string[] = ["mergeTests"];

/**
 * The panel remembered in the page's storage, or null.
 *
 * BEHIND try/catch: a webview with site data disabled throws on the accessor
 * itself, and a lost preference is not worth a footer that fails to mount. A
 * stored value that is not a panel name (an older bundle's spelling, a hand-
 * edited entry) is discarded rather than trusted into the panel switch.
 */
export function readSelection(ctx: AppContext): FooterPanel | null {
  try {
    const stored = window.localStorage.getItem(
      panelStorageKey(ctx.workspace.id),
    );
    if (stored === null) return null;
    if (RETIRED_FOOTER_PANELS.includes(stored)) {
      // A PANEL THIS BUILD RETIRED is a preference an older build wrote, not
      // a corrupt one: it is forgotten quietly, so a page that last showed it
      // raises no warning after the deploy that removed it.
      log.debug("forgetting the retired footer panel {stored}", {
        operation: "footer.selection-retired",
        context: {},
      }, { stored });
      window.localStorage.removeItem(panelStorageKey(ctx.workspace.id));
      return null;
    }
    if (!FOOTER_PANELS.includes(stored as FooterPanel)) {
      log.warn("discarding an unrecognized stored footer panel: {stored}", {
        operation: "footer.selection-unrecognized",
        context: {},
      }, { stored });
      return null;
    }
    return stored as FooterPanel;
  } catch (err) {
    log.warn("could not read the footer's panel preference: {err}", {
      operation: "footer.selection-read-failed",
      context: { cause: err },
    }, { err: String(err) });
    return null;
  }
}

/** Remember the panel in the page's storage, or forget it when nothing is open. */
export function writeSelection(
  ctx: AppContext,
  selection: FooterPanel | null,
): void {
  try {
    const key = panelStorageKey(ctx.workspace.id);
    if (selection === null) {
      window.localStorage.removeItem(key);
      return;
    }
    window.localStorage.setItem(key, selection);
  } catch (err) {
    log.warn("could not store the footer's panel preference: {err}", {
      operation: "footer.selection-write-failed",
      context: { cause: err },
    }, { err: String(err) });
  }
}
