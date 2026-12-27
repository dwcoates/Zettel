import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { TokenHeatBand, TokenHeatSchema } from "../../../proto/gen/ts/frontend/v1/token_heat_pb";
import { MalformedView } from "../src/rpc/malformed.js";
import { heatColor } from "../src/heat.js";

describe("heatColor", () => {
  it.each([
    ["green", TokenHeatBand.GREEN, "var(--token-heat-0)"],
    ["yellow", TokenHeatBand.YELLOW, "var(--token-heat-1)"],
    ["orange", TokenHeatBand.ORANGE, "var(--token-heat-2)"],
    ["red", TokenHeatBand.RED, "var(--token-heat-3)"],
  ])("colors the %s band", (_name, band, color) => {
    // Act / Assert
    expect(heatColor(create(TokenHeatSchema, { band }), "p")).toBe(color);
  });

  it.each([
    ["an unspecified band", TokenHeatBand.UNSPECIFIED],
    ["an unknown band", 9 as TokenHeatBand],
  ])("refuses %s", (_name, band) => {
    // Act / Assert
    expect(() => heatColor(create(TokenHeatSchema, { band }), "p")).toThrow(MalformedView);
  });
});
