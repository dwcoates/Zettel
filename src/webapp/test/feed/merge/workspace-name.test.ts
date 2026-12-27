// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import { SelectInEditorResponseSchema } from "../../../../../proto/gen/ts/zettel/v1/endpoint_select_in_editor_pb";
import { WorkspaceRefSchema } from "../../../../../proto/gen/ts/workspace/v1/workspace_pb";
import { scriptedAppContext } from "../../rpc/app-context.js";
import { workspaceName } from "../../../src/feed/merge/workspace-name.js";
import { settle } from "../../settled.js";
import { RecordingSink } from "../harness.js";
import { harness, mergeRow, rowContext } from "../harness.js";
import { installStylesheet, cascadedValue } from "../../stylesheet.js";
import { record } from "./record-fixtures.js";

const named = () => record([], { members: ["other"] }).members[0].workspace!;

function drawn() {
  return { el: workspaceName(rowContext(harness().ctx, mergeRow("m1")), named()) };
}

describe("workspaceName", () => {
  it("draws the workspace's name", () => {
    expect(drawn().el.textContent).toBe("other");
  });

  it("selects the workspace in the editor on click", async () => {
    const calls: string[] = [];
    const ctx = scriptedAppContext(
      {
        selectInEditor: (req) => {
          calls.push(JSON.stringify(req, (_k, v: unknown) => (typeof v === "bigint" ? String(v) : v)));
          return create(SelectInEditorResponseSchema, { result: { case: "success", value: {} } });
        },
      },
      { workspace: create(WorkspaceRefSchema, { id: "mine", dir: "/w/mine" }), failures: new RecordingSink() },
    );
    workspaceName(rowContext(ctx, mergeRow("m1")), named()).click();
    await settle();
    expect([calls.length, calls[0]?.includes('"other"')]).toEqual([1, true]);
  });

  it("is drawn in the merge purple", () => {
    const teardown = installStylesheet();
    const { el } = drawn();
    document.body.append(el);
    try {
      expect(cascadedValue(el, "color")).toBe("var(--blocked)");
    } finally {
      el.remove();
      teardown();
    }
  });
});
