/**
 * mention-names — FINDING SERVED WORKSPACE NAMES IN TEXT, the two questions
 * feed/workspace-mentions.ts asks of it:
 *
 *   - `nameScanner`: where in one text node a name is a WHOLE OCCURRENCE, with
 *     no name character (`NAME_CHAR`) on either side, the longest name winning
 *     where several start at one place. It runs over every text of every paint,
 *     so it reads the text once, word by word, and looks each word up, rather
 *     than trying every name at every character;
 *   - `nameTest`: whether a whole mention scope can hold an occurrence of any
 *     of a few names, however its text is cut into elements or lines. It runs
 *     over every scope of the page on a push, and may answer yes wrongly but
 *     never no.
 */
import { GRAPHEMES } from "../metaprompt-tree.js";
import { escapeRegExp } from "../regexp.js";

/** A character a workspace name is made of: a plain-text mention has none on either side. */
const NAME_CHAR = String.raw`[\p{L}\p{N}_-]`;

/** One whole occurrence of NAME, starting at INDEX. */
export interface NameMatch {
  readonly index: number;
  readonly name: string;
}

/** Every whole occurrence of the names in a text, in order, none overlapping. */
export type NameScanner = (text: string) => readonly NameMatch[];

const NO_MATCHES: readonly NameMatch[] = [];

/**
 * The scanner of NAMES.
 *
 * A text is read as WORDS, its longest runs of name characters, and each name
 * is filed under the word it opens with: a whole occurrence of it can start
 * only where that word does. A name that opens with any other character is
 * filed under that one character, and only then are such characters read too.
 */
export function nameScanner(names: Iterable<string>): NameScanner {
  const opening = new RegExp(`${NAME_CHAR}+|[^]`, "uy");
  const word = new RegExp(`^${NAME_CHAR}`, "u");
  const endsInWord = new RegExp(`${NAME_CHAR}$`, "u");
  const byOpening = new Map<string, string[]>();
  let shortest = Number.POSITIVE_INFINITY;
  let wordsAlone = true;
  for (const name of names) {
    opening.lastIndex = 0;
    const key = opening.exec(name)?.[0];
    if (key === undefined) throw new Error("nameScanner: an empty name occurs nowhere");
    byOpening.set(key, [...(byOpening.get(key) ?? []), name]);
    shortest = Math.min(shortest, name.length);
    if (!word.test(key)) wordsAlone = false;
  }
  for (const filed of byOpening.values()) filed.sort((a, b) => b.length - a.length);
  const openings = new RegExp(wordsAlone ? `${NAME_CHAR}+` : `${NAME_CHAR}+|[^]`, "gu");
  const nameCharAt = new RegExp(NAME_CHAR, "uy");
  return (text) => {
    // Most texts of a tree's measured pieces are single characters.
    if (text.length < shortest) return NO_MATCHES;
    const matches: NameMatch[] = [];
    // Where the last word read ends: a name may not start right behind it.
    let wordEnd = -1;
    openings.lastIndex = 0;
    for (let at = openings.exec(text); at !== null; at = openings.exec(text)) {
      const { index } = at;
      const end = openings.lastIndex;
      const filed = index === wordEnd ? undefined : byOpening.get(at[0]);
      const name = filed?.find((candidate) => {
        if (!text.startsWith(candidate, index)) return false;
        nameCharAt.lastIndex = index + candidate.length;
        return !nameCharAt.test(text);
      });
      if (name === undefined) {
        if (word.test(at[0])) wordEnd = end;
        continue;
      }
      matches.push({ index, name });
      openings.lastIndex = index + name.length;
      wordEnd = endsInWord.test(name) ? openings.lastIndex : -1;
    }
    return matches;
  };
}

/** What `nameTest` reads of a mention scope. */
export interface ScopeText {
  /** Its whole text, cut nowhere. */
  whole(): string;
  /** The texts a mention is searched in, one for each text node, in order. */
  pieces(): readonly string[];
}

/** Whether a scope may hold a whole occurrence of one of the names. */
export type NameTest = (scope: ScopeText) => boolean;

/** TEXT's letters and digits alone, which every cut of it into lines and elements keeps in order. */
function squeezed(text: string): string {
  return text.replace(/[^\p{L}\p{N}]+/gu, "");
}

/** What finds NAME whole in a scope's texts, with anything a tree puts between its characters. */
function wholeOccurrence(name: string): RegExp {
  // The gap allowed between characters stands for the name's own spaces too.
  const characters = [...name.replace(/\s+/gu, "")];
  const spread = characters.map(escapeRegExp).join(String.raw`\s*`);
  const single = [...GRAPHEMES.segment(name)].length === 1;
  return new RegExp(single ? spread : `(?<!${NAME_CHAR})${spread}(?!${NAME_CHAR})`, "u");
}

/**
 * The test for NAMES. IT NEVER ANSWERS NO WRONGLY: a tree breaks a name of
 * several words between its words, and one too wide for a line between its
 * characters, with the next line's rails in the gap, so a name is looked for
 * with anything of the kind between its characters. A single character is
 * looked for wherever it stands, since a tree measures its text character by
 * character too.
 *
 * Two steps, since nearly every scope holds none of the names: its letters and
 * digits are searched for each name's, which is one native read of the scope;
 * only a scope that holds them has its text nodes read one by one, for an
 * occurrence that is whole. The expression that finds one is built for a name
 * some scope's letters hold, never for the rest: built for all 150 names of a
 * page's first targets, they held its first rows up by 30 ms (2026-12-26).
 */
export function nameTest(names: Iterable<string>): NameTest {
  const wanted = [...names].map((name) => {
    let whole: RegExp | undefined;
    return { letters: squeezed(name), whole: () => (whole ??= wholeOccurrence(name)) };
  });
  return (scope) => {
    if (wanted.length === 0) return false;
    const letters = squeezed(scope.whole());
    const held = wanted.filter((name) => letters.includes(name.letters));
    if (held.length === 0) return false;
    const text = scope.pieces().join("\n");
    return held.some((name) => name.whole().test(text));
  };
}
