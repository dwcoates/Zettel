import { describe, expect, it } from "vitest";
import { countedTo, priced, tell, timesAsked } from "../src/rate.js";

describe("rate", () => {
  it("prices", () => {
    expect(priced(3)).toBe(6);
  });

  it("starts from a fresh module", () => {
    expect(timesAsked()).toBe(1);
  });

  it("is told", async () => {
    await new Promise<void>(tell);
  });

  it("counts", () => {
    expect(countedTo(3)).toBe(3);
  });

  it.skip("is not run", () => {});
});
