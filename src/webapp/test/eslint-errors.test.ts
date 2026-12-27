// @vitest-environment node
import { describe, expect, it } from "vitest";
import { errorLines } from "./eslint-errors.js";

describe("errorLines", () => {
  const file = "/app/src/a.ts";

  it("names each error by file, position, rule and text, the path relative to the root", () => {
    // Arrange
    const results = [{ filePath: file, messages: [{ severity: 2 as const, line: 3, column: 7, ruleId: "no-unused-vars", message: "'x' is unused" }] }];
    // Act / Assert
    expect(errorLines(results, "/app")).toEqual(["src/a.ts:3:7 no-unused-vars: 'x' is unused"]);
  });

  it("skips warnings", () => {
    // Arrange
    const results = [{ filePath: file, messages: [{ severity: 1 as const, line: 1, column: 1, ruleId: "r", message: "m" }] }];
    // Act / Assert
    expect(errorLines(results, "/app")).toEqual([]);
  });

  it("names a message with no rule a parse error", () => {
    // Arrange
    const results = [{ filePath: file, messages: [{ severity: 2 as const, line: 1, column: 2, ruleId: null, message: "Unexpected token" }] }];
    // Act / Assert
    expect(errorLines(results, "/app")).toEqual(["src/a.ts:1:2 parse error: Unexpected token"]);
  });
});
