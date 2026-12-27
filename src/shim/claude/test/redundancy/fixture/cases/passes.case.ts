import passes from "passes";
import { expect, it } from "vitest";

it("finds a package whole, and as it was made", () => {
  expect(passes).toEqual({ word: "real", registered: [] });
  passes.registered.push("left");
});
