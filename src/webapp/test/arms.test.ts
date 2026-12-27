import { describe, expect, it } from "vitest";
import { InterruptErrorSchema } from "../../../proto/gen/ts/zettel/v1/endpoint_interrupt_pb";
import { KillWorkspaceErrorSchema } from "../../../proto/gen/ts/zettel/v1/endpoint_kill_workspace_pb";
import { SetWorkspaceNameErrorSchema } from "../../../proto/gen/ts/zettel/v1/endpoint_set_workspace_name_pb";
import { CROSS_CUTTING_REFUSAL_ARMS } from "../src/rpc/refusal.js";
import { oneofArms, ownRefusalArms } from "./arms.js";

describe("ownRefusalArms", () => {
  it("answers an error's arms without the cross-cutting four", () => {
    expect([...ownRefusalArms(SetWorkspaceNameErrorSchema), ...CROSS_CUTTING_REFUSAL_ARMS].sort()).toEqual(
      [...oneofArms(SetWorkspaceNameErrorSchema, "cause")].sort(),
    );
  });

  it("answers none for an error that declares only the cross-cutting four", () => {
    expect(ownRefusalArms(KillWorkspaceErrorSchema)).toEqual([]);
  });

  it("refuses an error whose oneof is not named cause", () => {
    expect(() => ownRefusalArms(InterruptErrorSchema)).toThrow("has no oneof named cause");
  });
});
