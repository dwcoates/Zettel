// The one class a folded sidebar box wears, held to the stylesheet that hides
// it and to the sidebar sources that spell it. See src/sidebar/folded-class.ts.
import path from "node:path";
import { describe, expect, it } from "vitest";
import { FOLDED_CLASS } from "../../src/sidebar/folded-class.js";
import stylesheet from "../../src/styles.css?raw";
import { srcDir, textUnder } from "../files-under.js";
import { rulesOf } from "../stylesheet-text.js";

/** Every sidebar source module, by path, as text. */
function sidebarSources(): ReadonlyMap<string, string> {
  return textUnder(path.join(srcDir, "sidebar"));
}

describe("FOLDED_CLASS", () => {
  it("is the class the stylesheet hides a folded subsection's rows under", () => {
    // Arrange / Act
    const hiding = rulesOf(stylesheet).filter((rule) => rule.selectors.includes(`#ws-sidebar .sb-subsection.${FOLDED_CLASS} > .rows:not(:has(.surfaced))`));

    // Assert
    expect(hiding.map((rule) => /display:\s*none/.test(rule.declarations))).toEqual([true]);
  });

  it("is the one spelling of the fold class: no sidebar module names it as a literal", () => {
    // Arrange
    const sources = [...sidebarSources()].filter(([file]) => file !== "folded-class.ts");

    // Act
    const spelled = sources.filter(([, src]) => /classList\.\w+\(\s*["']folded["']/.test(src)).map(([file]) => file);

    // Assert
    expect([sources.length > 0, spelled]).toEqual([true, []]);
  });
});
