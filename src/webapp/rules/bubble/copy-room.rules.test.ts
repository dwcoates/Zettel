/**
 * EVERY BUBBLE COPY CONTROL LEAVES ITS ROOM (src/bubble/copy-room.ts): a rule
 * over the sources that draw one.
 */
import { describe, expect, it } from "vitest";
import { srcDir, textUnder } from "../files-under.js";

describe("every bubble copy control's draw", () => {
  /** Every source file under src/, by its path from src/. */
  function sources(): { file: string; code: string }[] {
    return [...textUnder(srcDir)].map(([file, code]) => ({ file, code }));
  }

  it("leaves its room through reserveCopyRoom, wherever a copy control goes in a bubble's corner", () => {
    // Arrange: every file that draws a bubble's copy control into a bubble.
    const drawing = sources().filter(
      ({ file, code }) =>
        file !== "bubble/copy-room.ts" &&
        file !== "feed/rows/blocks.ts" &&
        /\b(?:bubbleCopyControl|drawPromptCopyControl)\(/.test(code),
    );
    // Act
    const without = drawing.filter(({ code }) => !/\breserveCopyRoom\(/.test(code)).map(({ file }) => file);
    // Assert
    expect([drawing.length > 0, without]).toEqual([true, []]);
  });

  it("is never a hand-rolled copy control in a bubble's corner", () => {
    // Act: every other file that builds a bound copy control.
    const rolled = sources()
      .filter(({ file, code }) => file !== "copy-control.ts" && file !== "bubble/copy-room.ts" && /\bboundCopyControl\(/.test(code))
      .map(({ file }) => file);
    // Assert
    expect(rolled).toEqual([]);
  });
});
