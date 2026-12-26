/**
 * THE SIDEBAR'S HANDOVER CALL SITES go through `handover.ts`: no other sidebar
 * source dials another daemon or tests a handover arm by hand.
 */
import path from "node:path";
import { describe, expect, it } from "vitest";
import { HANDOVER_ARMS } from "../../src/sidebar/handover.js";
import { codeUnder, srcDir } from "../files-under.js";

describe("the sidebar's handover call sites", () => {
  const sources = codeUnder(path.join(srcDir, "sidebar"));
  const others = [...sources].filter(([file]) => file !== "handover.ts");

  it("dial another daemon only through contextAt", () => {
    // Act
    const handRolled = others.filter(([, source]) => /\.clientAt\(/.test(source)).map(([file]) => file);

    // Assert
    expect(handRolled).toEqual([]);
  });

  it.each(HANDOVER_ARMS)("never test the %s arm by hand", (arm) => {
    // Act
    const handRolled = others.filter(([, source]) => source.includes(`=== "${arm}"`)).map(([file]) => file);

    // Assert
    expect(handRolled).toEqual([]);
  });
});
