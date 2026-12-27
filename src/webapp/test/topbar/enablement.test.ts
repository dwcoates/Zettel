// @vitest-environment jsdom
//
// The enablement chip: one test per arm of its state oneof, the malformed
// arms, the tooltip, the glyph, and the click that sends SetWorkspaceDisabled
// with the arm opposite to the one drawn.
import { describe, expect, it } from "vitest";
import { create, equals } from "@bufbuild/protobuf";
import { TopbarEnablementSchema, type TopbarEnablement } from "../../../../proto/gen/ts/frontend/v1/topbar_pb";
import {
  SetWorkspaceDisabledResponseSchema,
  type SetWorkspaceDisabledRequest,
  type SetWorkspaceDisabledResponse,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_set_workspace_disabled_pb";
import { WorkspaceRefSchema } from "../../../../proto/gen/ts/workspace/v1/workspace_pb";
import { type Control } from "../../src/control.js";
import { MalformedView } from "../../src/rpc/malformed.js";
import { POWER_GLYPH_PATHS, drawTopbarEnablement } from "../../src/topbar/enablement.js";
import { appContext, topbarContext, WORKSPACE } from "./fixtures.js";
import { settle } from "../settled.js";

/** A chip with the given state arm and a tooltip. */
function chip(state: TopbarEnablement["state"]): TopbarEnablement {
  return { ...create(TopbarEnablementSchema, { tooltip: { text: "the daemon's words" } }), state };
}

const enabled = { case: "enabled", value: {} } as TopbarEnablement["state"];
const disabled = { case: "disabled", value: {} } as TopbarEnablement["state"];

/** Draw the chip over a context whose rpcs nothing scripts. */
const draw = (u: TopbarEnablement): HTMLElement => drawTopbarEnablement(u, topbarContext().tc);

describe("drawTopbarEnablement", () => {
  it.each([
    ["enabled", enabled, "disable workspace"],
    ["disabled", disabled, "enable workspace"],
  ])("marks the %s state and labels the button with what a click does", (name, state, label) => {
    // Act
    const el = draw(chip(state));
    // Assert
    expect([el.getAttribute("data-state"), el.querySelector(".topbar-enablement-button")?.getAttribute("aria-label")])
      .toEqual([name, label]);
  });

  it.each([
    ["unset", { case: undefined }],
    ["unnameable", { case: "half", value: {} }],
  ])("refuses a chip whose state is %s", (_name, state) => {
    expect(() => draw(chip(state as never))).toThrow(MalformedView);
  });

  it("carries the daemon's tooltip verbatim", () => {
    expect(draw(chip(enabled)).title).toBe("the daemon's words");
  });

  it("refuses a chip with no tooltip", () => {
    expect(() => draw({ ...create(TopbarEnablementSchema, {}), state: enabled })).toThrow(MalformedView);
  });

  it("draws the power glyph on its disc", () => {
    const svg = draw(chip(enabled)).querySelector("svg.topbar-enablement-glyph");
    expect([
      svg?.querySelector("circle.topbar-enablement-disc") !== null,
      [...(svg?.querySelectorAll("path") ?? [])].map((p) => p.getAttribute("d")),
    ]).toEqual([true, [...POWER_GLYPH_PATHS]]);
  });
});

/** Mount the chip in STATE, click it, and let the answer land. */
async function click(
  state: TopbarEnablement["state"],
  answer: () => SetWorkspaceDisabledResponse,
): Promise<{ host: HTMLElement; button: Control; sent: SetWorkspaceDisabledRequest[] }> {
  const sent: SetWorkspaceDisabledRequest[] = [];
  const { host, tc } = topbarContext(
    appContext({
      setWorkspaceDisabled: (req: SetWorkspaceDisabledRequest) => {
        sent.push(req);
        return answer();
      },
    }),
  );
  host.append(drawTopbarEnablement(chip(state), tc));
  const button = host.querySelector<Control>(".topbar-enablement-button")!;
  button.click();
  await settle();
  return { host, button, sent };
}

const success = (): SetWorkspaceDisabledResponse =>
  create(SetWorkspaceDisabledResponseSchema, { result: { case: "success", value: {} } });

describe("clicking the enablement chip", () => {
  it.each([
    ["an enabled", enabled, "disable"],
    ["a disabled", disabled, "enable"],
  ])("on %s workspace asks for the opposite state, for this page's workspace", async (_name, state, arm) => {
    // Act
    const { sent } = await click(state, success);
    // Assert
    expect([sent.map((r) => r.state.case), equals(WorkspaceRefSchema, sent[0].workspace!, WORKSPACE)])
      .toEqual([[arm], true]);
  });

  it("draws nothing on success and gives the button back", async () => {
    const { host, button } = await click(enabled, success);
    expect([host.querySelector(".refusal"), button.disabled]).toEqual([null, false]);
  });

  it("states a refusal at the chip", async () => {
    // Act
    const { host } = await click(enabled, () =>
      create(SetWorkspaceDisabledResponseSchema, {
        result: { case: "error", value: { cause: { case: "unknownWorkspace", value: {} } } },
      }),
    );
    // Assert
    expect(host.querySelector(".topbar-enablement > .refusal")?.getAttribute("data-arm")).toBe("unknownWorkspace");
  });
});
