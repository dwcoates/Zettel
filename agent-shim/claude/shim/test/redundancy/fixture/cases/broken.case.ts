import { beforeAll, describe, expect, it } from "vitest";

describe("broken", () => {
  describe("readied", () => {
    beforeAll(() => {
      throw new Error("not ready");
    });

    it("waits for it", () => {
      expect(1 + 1).toBe(2);
    });
  });

  it("stands alone", () => {
    expect(1 + 1).toBe(2);
  });
});
