/**
 * workspace-name — a merge record's workspace, drawn as its name in the merge
 * purple, opening that workspace on a click.
 */
import { createControl } from "../../control.js";
import { guardMalformed } from "../../rpc/guard.js";
import { requireMessage } from "../../rpc/strict.js";
import type { MergeWorkspace } from "../../../../proto/gen/ts/frontend/v1/merge_record_pb";
import type { RowContext } from "../renderers.js";
import { selectQueueEntryWorkspace } from "./queue.js";

/** A workspace's name, merge purple, opening that workspace. */
export function workspaceName(rc: RowContext, workspace: MergeWorkspace): HTMLElement {
  const el = createControl();
  el.className = "merge-workspace-name";
  el.textContent = workspace.name;
  const ref = requireMessage(workspace.ref, "MergeWorkspace.ref");
  el.addEventListener("click", (event) => {
    event.preventDefault();
    event.stopPropagation();
    void guardMalformed(rc.ctx, "merge.open-workspace", selectQueueEntryWorkspace(el, rc, ref));
  });
  return el;
}
