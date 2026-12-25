import { describe, expect, it } from "vitest";
import { nameScanner, nameTest } from "../../src/feed/mention-names.js";
import { escapeRegExp } from "../../src/regexp.js";

/** Every match of NAMES in TEXT, as "index:name". */
function found(names: string[], text: string): string[] {
  return nameScanner(names)(text).map(({ index, name }) => `${index}:${name}`);
}

describe("nameScanner", () => {
  const cases: Array<{ name: string; names: string[]; text: string; want: string[] }> = [
    { name: "no names", names: [], text: "alpha", want: [] },
    { name: "an empty text", names: ["alpha"], text: "", want: [] },
    { name: "a text shorter than every name", names: ["alpha"], text: "alph", want: [] },
    { name: "a text that is the name", names: ["alpha"], text: "alpha", want: ["0:alpha"] },
    { name: "a name among other words", names: ["alpha"], text: "see alpha, then alpha.", want: ["4:alpha", "16:alpha"] },
    { name: "a name inside a longer word", names: ["alpha"], text: "alpha-beta xalpha alpha_ alphaé", want: [] },
    { name: "the longer of two names that start together", names: ["alpha", "alpha/beta"], text: "alpha/beta", want: ["0:alpha/beta"] },
    { name: "the shorter where the longer does not end", names: ["alpha", "alpha/beta"], text: "alpha/betas", want: ["0:alpha"] },
    { name: "a name of several words", names: ["Zettel Optimization"], text: "ask Zettel Optimization now", want: ["4:Zettel Optimization"] },
    { name: "a name that ends in punctuation", names: ["main (doom)"], text: "main (doom) and main", want: ["0:main (doom)"] },
    { name: "a name that ends in punctuation before a letter", names: ["main (doom)"], text: "main (doom)s", want: [] },
    { name: "no overlap: the first of two that share a word", names: ["a b", "b c"], text: "a b c", want: ["0:a b"] },
    { name: "a name right after another's end", names: ["a.", ".b"], text: "a..b", want: ["0:a.", "2:.b"] },
    { name: "a name that opens with punctuation", names: ["(x)"], text: "see (x) now", want: ["4:(x)"] },
    { name: "a name that opens with punctuation right behind a word", names: ["(x)"], text: "see(x)", want: [] },
    { name: "a name that opens with punctuation right behind a name", names: ["see", "(x)"], text: "see(x)", want: ["0:see"] },
    { name: "a word beside a name that opens with punctuation", names: ["(x)", "x"], text: "(y) x", want: ["4:x"] },
    { name: "a name outside the basic plane", names: ["🌳tree"], text: "a 🌳tree", want: ["2:🌳tree"] },
  ];
  for (const tc of cases) {
    it(`finds ${tc.name}`, () => {
      expect(found(tc.names, tc.text)).toEqual(tc.want);
    });
  }

  it("answers the same for a text whichever text it read before", () => {
    // ARRANGE
    const scan = nameScanner(["alpha"]);
    // ACT
    scan("alpha alpha alpha");
    // ASSERT
    expect(scan("alpha")).toEqual([{ index: 0, name: "alpha" }]);
  });

  it("refuses an empty name", () => {
    expect(() => nameScanner([""])).toThrow("an empty name");
  });

  it("finds what the rule spelled as one pattern finds, over every text of a few characters", () => {
    // ARRANGE: every text of up to five of these, against names that share, nest and abut.
    const names = ["a", "a-b", "a/b", "a b", "/b", "b/", "ab"];
    const nameChar = String.raw`[\p{L}\p{N}_-]`;
    const longestFirst = [...names].sort((x, y) => y.length - x.length).map(escapeRegExp);
    const pattern = new RegExp(`(?<!${nameChar})(?:${longestFirst.join("|")})(?!${nameChar})`, "gu");
    let texts = [""];
    const scan = nameScanner(names);
    const wrong: string[] = [];
    // ACT
    for (let length = 1; length <= 5; length++) {
      texts = texts.flatMap((text) => ["a", "b", "-", "/", " "].map((next) => text + next));
      for (const text of texts) {
        const want = [...text.matchAll(pattern)].map((m) => `${m.index}:${m[0]}`).join();
        const got = scan(text).map(({ index, name }) => `${index}:${name}`).join();
        if (got !== want) wrong.push(`${JSON.stringify(text)}: ${got}, not ${want}`);
      }
    }
    // ASSERT
    expect(wrong).toEqual([]);
  });
});

/** Whether a scope whose text nodes are PIECES may hold one of NAMES. */
function holds(names: string[], pieces: string[]): boolean {
  return nameTest(names)({ whole: () => pieces.join(""), pieces: () => pieces });
}

describe("nameTest", () => {
  const cases: Array<{ name: string; names: string[]; pieces: string[]; want: boolean }> = [
    { name: "no names", names: [], pieces: ["alpha"], want: false },
    { name: "a scope without the name", names: ["alpha"], pieces: ["beta"], want: false },
    { name: "a name in one text", names: ["alpha"], pieces: ["see alpha now"], want: true },
    { name: "the second of two names", names: ["gamma", "alpha"], pieces: ["see alpha now"], want: true },
    { name: "a name inside a longer one", names: ["alpha"], pieces: ["see alpha-beta and xalpha"], want: false },
    { name: "a name against the next text's letters", names: ["alpha"], pieces: ["alpha", "beta"], want: true },
    { name: "a name broken between its words", names: ["Zettel Optimization"], pieces: ["ask Zettel", "Optimization"], want: true },
    { name: "a name broken between its characters", names: ["alpha-beta"], pieces: ["see", "alph", "a-b", "eta now"], want: true },
    { name: "a longer name over a drawn shorter one's end", names: ["ABC/foo"], pieces: ["see ", "ABC", "/foo"], want: true },
    { name: "a name of one character, which a tree measures alone", names: ["a"], pieces: ["cat"], want: true },
    { name: "a name of one character spelled as two", names: ["e\u0301"], pieces: ["cafe\u0301s"], want: true },
    { name: "a name of no letters", names: ["--"], pieces: ["a -- b"], want: true },
  ];
  for (const tc of cases) {
    it(`answers ${String(tc.want)} for ${tc.name}`, () => {
      expect(holds(tc.names, tc.pieces)).toBe(tc.want);
    });
  }

  it("reads a scope's texts one by one only when its letters hold a name's", () => {
    // ARRANGE
    let read = 0;
    const pieces = (): string[] => {
      read += 1;
      return [];
    };
    const test = nameTest(["alpha"]);
    // ACT
    test({ whole: () => "nothing here", pieces });
    const before = read;
    test({ whole: () => "al\n│   pha", pieces });
    // ASSERT
    expect([before, read]).toEqual([0, 1]);
  });
});
