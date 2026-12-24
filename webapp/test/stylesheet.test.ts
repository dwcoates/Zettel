// @vitest-environment jsdom
/**
 * THE REAL STYLESHEET IN A TEST'S DOCUMENT (`test/stylesheet.ts`): the mounts
 * that install it and take it down, and the cascade probes over it. The
 * readers of its text are `rules/stylesheet-text.ts`.
 */
import { describe, expect, it } from "vitest";
import { cascadedValue, cascadedValueIn, coldParseRules, inDocument, inRail, installStylesheet } from "./stylesheet.js";

describe("inDocument", () => {
  it("mounts the drawn element in the document with the real stylesheet", () => {
    // Arrange: a dot carrying a tone, which only the real stylesheet paints.
    const dot = document.createElement("span");
    dot.className = "st tone-green";

    // Act
    const seen = inDocument(dot, (drawn) => ({ same: drawn === dot, attached: document.body.contains(dot), paint: cascadedValue(dot, "color") }));

    // Assert
    expect(seen).toEqual({ same: true, attached: true, paint: "var(--ok)" });
  });

  it("takes the element and the stylesheet down once the check returns", () => {
    // Arrange
    const el = document.createElement("span");
    const sheets = document.styleSheets.length;

    // Act
    inDocument(el, () => undefined);

    // Assert
    expect([el.isConnected, document.styleSheets.length]).toEqual([false, sheets]);
  });

  it("takes the element and the stylesheet down when the check throws", () => {
    // Arrange
    const el = document.createElement("span");
    const sheets = document.styleSheets.length;

    // Act
    const act = (): void =>
      inDocument(el, () => {
        throw new Error("boom");
      });

    // Assert
    expect(act).toThrow("boom");
    expect([el.isConnected, document.styleSheets.length]).toEqual([false, sheets]);
  });
});

describe("installStylesheet", () => {
  /** What the cascade paints a green dot, mounted for the one read. */
  const paintOfGreenDot = (): string => {
    const dot = document.createElement("span");
    dot.className = "st tone-green";
    document.body.append(dot);
    try {
      return cascadedValue(dot, "color");
    } finally {
      dot.remove();
    }
  };

  it("installs the one parsed sheet every time", () => {
    // Arrange
    const first = installStylesheet();
    const sheet = document.styleSheets[document.styleSheets.length - 1];
    first();

    // Act
    const second = installStylesheet();
    const again = document.styleSheets[document.styleSheets.length - 1];
    second();

    // Assert
    expect(again).toBe(sheet);
  });

  it("paints an element drawn before the install, whose style was already read", () => {
    // Arrange: a style read with no stylesheet, which jsdom keeps.
    const dot = document.createElement("span");
    dot.className = "st tone-green";
    document.body.append(dot);
    const before = cascadedValue(dot, "color");

    // Act
    const teardown = installStylesheet();
    const during = cascadedValue(dot, "color");
    teardown();
    const after = cascadedValue(dot, "color");
    dot.remove();

    // Assert
    expect([during, after]).toEqual(["var(--ok)", before]);
  });

  it("stands until the last of two installs is taken down", () => {
    // Arrange
    const outer = installStylesheet();
    const inner = installStylesheet();

    // Act
    inner();
    const between = paintOfGreenDot();
    outer();

    // Assert
    expect([between, document.styleSheets.length]).toEqual(["var(--ok)", 0]);
  });

  it("is taken down once by a teardown called twice", () => {
    // Arrange
    const outer = installStylesheet();
    const inner = installStylesheet();

    // Act
    inner();
    inner();
    const between = paintOfGreenDot();
    outer();

    // Assert
    expect(between).toBe("var(--ok)");
  });
});

describe("cascadedValueIn", () => {
  it("answers the declaration the cascade hands the child inside the parent", () => {
    // Arrange / Act: a verdict's chip, which only the parent-scoped rule rounds.
    const radius = cascadedValueIn("q-verdict", "badge q-chip", "border-radius");

    // Assert
    expect(radius).toBe("var(--tab-radius)");
  });

  it("takes the pair and the stylesheet down once it answers", () => {
    // Arrange
    const sheets = document.styleSheets.length;

    // Act
    cascadedValueIn("q-verdict", "badge q-chip", "color");

    // Assert
    expect([document.body.querySelector(".q-verdict"), document.styleSheets.length]).toEqual([null, sheets]);
  });
});

describe("inRail", () => {
  it("mounts the drawn element in the sidebar rail with the real stylesheet", () => {
    // Arrange: a dot carrying a tone, which only the real stylesheet paints.
    const dot = document.createElement("span");
    dot.className = "st tone-green";

    // Act
    const seen = inRail(dot, (rail) => ({
      id: rail.id,
      attached: document.body.contains(dot),
      paint: cascadedValue(dot, "color"),
    }));

    // Assert
    expect(seen).toEqual({ id: "ws-sidebar", attached: true, paint: "var(--ok)" });
  });

  it("takes the rail and the stylesheet down once the check returns", () => {
    // Arrange
    const dot = document.createElement("span");
    const sheets = document.styleSheets.length;

    // Act
    inRail(dot, () => undefined);

    // Assert
    expect([document.getElementById("ws-sidebar"), document.styleSheets.length]).toEqual([null, sheets]);
  });

  it("takes the rail and the stylesheet down when the check throws", () => {
    // Arrange
    const sheets = document.styleSheets.length;

    // Act
    const act = (): void =>
      inRail(document.createElement("span"), () => {
        throw new Error("boom");
      });

    // Assert
    expect(act).toThrow("boom");
    expect([document.getElementById("ws-sidebar"), document.styleSheets.length]).toEqual([null, sheets]);
  });
});

describe("the cold parse on import", () => {
  it("parsed the real stylesheet before any case ran", () => {
    // Arrange: the rule count a parse inside this case yields.
    const teardown = installStylesheet();
    const rules = document.styleSheets[document.styleSheets.length - 1].cssRules.length;
    teardown();

    // Act / Assert: the import's parse saw the same, non-empty sheet.
    expect([coldParseRules > 0, coldParseRules]).toEqual([true, rules]);
  });

  it("leaves no stylesheet installed in the document", () => {
    // Arrange / Act: the import already parsed once and took it down.
    const left = document.styleSheets.length;

    // Assert
    expect(left).toBe(0);
  });
});
