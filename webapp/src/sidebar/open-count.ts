/**
 * open-count — THE OPEN HEADING'S COUNT (owner request, 2026-11-19):
 * "(unfolded/total)", where the total is every workspace the Open section
 * lists, folded or not, and unfolded is how many of them have a tab that is not folded.
 *
 * A space's header and a row draw no count of this kind: a row draws its fold
 * indicator instead (`fold-hides.ts`, owner ruling 2026-12-01), and a space
 * its own count of hidden workspaces (`space-count.ts`).
 */
import type { RosterOpenCount, RosterOpenRow } from "../../../proto/gen/ts/frontend/v1/sidebar_pb";
import { MalformedView } from "../rpc/malformed.js";
import { requireCase, requireMessage, unreachableArm } from "../rpc/strict.js";

/** An Open-section count: every workspace a part lists, and the ones whose tab is not folded. */
export interface OpenCount {
  workspaces: number;
  unfolded: number;
}

/** COUNT as drawn: "(unfolded/workspaces)". */
export function openCountText(count: OpenCount): string {
  return `(${count.unfolded}/${count.workspaces})`;
}

/**
 * The daemon's count U at PATH. More unfolded workspaces than workspaces is
 * malformed.
 */
export function drawRosterOpenCount(u: RosterOpenCount, path: string): OpenCount {
  if (u.unfolded > u.workspaces) {
    throw new MalformedView(`${path}.unfolded`, `${u.unfolded} unfolded of ${u.workspaces} workspaces`);
  }
  return { workspaces: u.workspaces, unfolded: u.unfolded };
}

/**
 * Whether the open row ROW (at PATH) is unfolded, as the daemon counts it: its
 * tab is numbered or unnumbered, or folded with no fold hiding the row (a
 * merge waiting in its queue: `fold_cover` is not `hidden`). A header's
 * untabbed one is not. EVERY tab arm is named; a missing tab or arm is
 * malformed, as is a missing cover under a folded tab.
 */
export function rowUnfolded(row: RosterOpenRow, path: string): boolean {
  const arm = requireCase(requireMessage(row.tab, `${path}.tab`).tab, `${path}.tab.tab`);
  switch (arm.case) {
    case "numbered":
    case "unnumbered":
      return true;
    case "folded": {
      const cover = requireMessage(row.foldCover, `${path}.fold_cover`).cover;
      return requireCase(cover, `${path}.fold_cover.cover`).case !== "hidden";
    }
    case "untabbed":
      return false;
    default: {
      const other: { case: string } = arm;
      return unreachableArm(`${path}.tab`, other.case);
    }
  }
}
