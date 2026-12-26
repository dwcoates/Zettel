/** src/main.ts ends in the one boot the switch bench holds for a spare page (test/switch-bench/spare.ts). */
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { holdBootUntilAssigned } from "../../test/switch-bench/spare";
import { srcDir } from "../files-under.js";

describe("the boot the switch bench holds", () => {
  it("is the one boot of a workspace page in src/main.ts", () => {
    // Arrange
    const main = readFileSync(join(srcDir, "main.ts"), "utf8");

    // Act
    const held = holdBootUntilAssigned(main, "/bench/spare.ts");

    // Assert
    expect(held).toContain("    : assigned(window).then(boot);\n");
    expect(held).not.toContain("    : boot();\n");
  });
});
