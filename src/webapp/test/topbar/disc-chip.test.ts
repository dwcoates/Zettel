// @vitest-environment jsdom
//
// The one shape of a disc chip: the wrap's state and tooltip, and its button
// holding the glyph.
import { describe, expect, it } from "vitest";
import { drawDiscChip } from "../../src/topbar/disc-chip.js";

const draw = () =>
  drawDiscChip({
    className: "topbar-x",
    state: { mode: "on", lid: "open" },
    tooltip: "the daemon's words",
    label: "toggle x",
    glyph: { glyphClass: "x-glyph", discClass: "x-disc", paths: ["M0 0"] },
  });

describe("drawDiscChip", () => {
  it("states the class, every state attribute and the tooltip on the wrap", () => {
    const { chip } = draw();
    expect([chip.className, chip.getAttribute("data-mode"), chip.getAttribute("data-lid"), chip.title])
      .toEqual(["topbar-x", "on", "open", "the daemon's words"]);
  });

  it("holds one labeled button, classed after the wrap, with the glyph in it", () => {
    const { chip, button } = draw();
    expect([
      [...chip.children],
      button.className,
      button.getAttribute("aria-label"),
      button.querySelector("svg.x-glyph > circle.x-disc") !== null,
    ]).toEqual([[button], "topbar-x-button", "toggle x", true]);
  });
});
