/**
 * THE REAL STYLESHEET, INSTALLED INTO A TEST'S DOCUMENT.
 *
 * WHY A TEST WOULD WANT IT. Almost every drawing test here asserts CLASSES,
 * which is the right unit: the class is what the drawing code decides. But a
 * class only means something if the stylesheet lets it win, and the cascade is
 * decided by the WHOLE file rather than by the rule an author was looking at.
 * A screenshot of the real topbar caught exactly that gap — the context figure
 * carried `.tone-yellow` and was painted grey, because a later single-class
 * rule set `color` on the same element and the earlier tone rule lost. The
 * class assertion passed the whole time.
 *
 * WHAT IT CAN AND CANNOT SAY. jsdom resolves the cascade — selector matching,
 * specificity and source order — so "which declaration wins" is answerable
 * here. It does NOT resolve custom properties, so the winning value comes back
 * as the literal `var(--async)` rather than a color. That is enough, and it is
 * also the honest assertion: the token is the vocabulary the app is written in,
 * and pinning the resolved hex would pin the theme instead of the register.
 *
 * Reading the stylesheet's TEXT (its rules, a keyframes or media block) is a
 * rule over the source, not a drawing test: those readers are
 * `rules/stylesheet-text.ts`.
 */
import stylesheet from "../src/styles.css?raw";

/** The parsed sheet's key on the WINDOW, which outlives every file of an un-isolated run. */
const PARSED = Symbol.for("zettel.test.parsed-stylesheet");

/** What jsdom holds behind a document, as far as an install reaches into it. */
interface JsdomDocument {
  readonly styleSheets: { _add(sheet: object): void; _remove(sheet: object): void };
  _clearStyleCache(): void;
}

/** The parsed sheet, and how many installs of it stand. */
interface ParsedStylesheet {
  readonly sheet: object;
  installs: number;
}

/** What jsdom holds behind WRAPPER, the object a page is handed. */
function behind(wrapper: object): object {
  const symbol = Object.getOwnPropertySymbols(wrapper).find((own) => own.description === "impl");
  const impl: unknown = symbol === undefined ? undefined : Reflect.get(wrapper, symbol);
  if (typeof impl !== "object" || impl === null) throw new Error("jsdom: an object of the page has nothing behind it");
  return impl;
}

/**
 * `src/styles.css` as jsdom parses it, parsed ONCE per process and kept.
 *
 * jsdom parses a `<style>` again at every attach, ~23ms of this file's 500KB
 * each time, and ignores a sheet's `disabled`, so an element cannot carry one
 * parse across cases. The parsed sheet itself can: it is put on the document's
 * list and taken off it (`installStylesheet`), as jsdom's own attach and
 * detach do.
 */
function parsedStylesheet(): ParsedStylesheet {
  const kept = Reflect.get(window, PARSED) as ParsedStylesheet | undefined;
  if (kept !== undefined) return kept;
  const style = document.createElement("style");
  style.textContent = stylesheet;
  document.head.append(style);
  const { sheet } = style;
  style.remove();
  if (sheet === null) throw new Error("jsdom: the stylesheet parsed to no sheet");
  const parsed: ParsedStylesheet = { sheet: behind(sheet), installs: 0 };
  Reflect.set(window, PARSED, parsed);
  return parsed;
}

/**
 * Install `src/styles.css` into the current document, and answer a teardown
 * that removes it. Call it inside the test that needs it, never globally: a
 * suite that does not ask about paint should not pay to match against it. The
 * sheet is shared, so a case reads its rules and never edits them.
 */
export function installStylesheet(): () => void {
  const parsed = parsedStylesheet();
  const page = behind(document) as JsdomDocument;
  page.styleSheets._add(parsed.sheet);
  page._clearStyleCache();
  parsed.installs += 1;
  let standing = true;
  return () => {
    if (!standing) return;
    standing = false;
    parsed.installs -= 1;
    if (parsed.installs > 0) return;
    page.styleSheets._remove(parsed.sheet);
    page._clearStyleCache();
  };
}

/**
 * The declaration the cascade actually hands `property` on `el`, with the real
 * stylesheet installed. Custom properties are returned unresolved, by design.
 */
export function cascadedValue(el: Element, property: string): string {
  return window.getComputedStyle(el).getPropertyValue(property).trim();
}

/**
 * The declaration the cascade hands `property` on an element of CHILD-CLASS
 * placed inside an element of PARENT-CLASS, mounted through `inDocument` so
 * both the pair and the stylesheet come down afterwards.
 */
export function cascadedValueIn(parentClass: string, childClass: string, property: string): string {
  const parent = document.createElement("div");
  parent.className = parentClass;
  const child = document.createElement("span");
  child.className = childClass;
  parent.append(child);
  return inDocument(parent, () => cascadedValue(child, property));
}

/**
 * Run CHECK against DRAWN mounted in the sidebar rail (`#ws-sidebar`) with the
 * real stylesheet installed, and take both down afterwards, even when CHECK
 * throws. Every sidebar paint assertion goes through this, so a test cannot
 * leave a rail or a stylesheet behind for the next one.
 */
export function inRail<T>(drawn: HTMLElement, check: (rail: HTMLElement) => T): T {
  const rail = document.createElement("div");
  rail.id = "ws-sidebar";
  rail.appendChild(drawn);
  return inDocument(rail, check);
}

/**
 * Run CHECK against DRAWN mounted in the document with the real stylesheet
 * installed, and take both down afterwards, even when CHECK throws. Every paint
 * assertion that mounts an element goes through this (the rail's through
 * `inRail`), so none can leave an element or a stylesheet behind for the next.
 */
export function inDocument<T>(drawn: HTMLElement, check: (drawn: HTMLElement) => T): T {
  const teardown = installStylesheet();
  document.body.appendChild(drawn);
  try {
    return check(drawn);
  } finally {
    drawn.remove();
    teardown();
  }
}

/**
 * Install the stylesheet, run the cascade over it once, and take it straight
 * down, answering how many rules the parse produced.
 */
function parseOnce(): number {
  return inDocument(document.createElement("span"), (probe) => {
    cascadedValue(probe, "color");
    const sheets = document.styleSheets;
    return sheets[sheets.length - 1].cssRules.length;
  });
}

/**
 * THE PARSE IS PAID HERE, ON IMPORT, NEVER INSIDE A CASE: once a process, by
 * the first file that imports this one. The first install took 168ms and the
 * first `getComputedStyle` 35ms on a quiet host (2026-12-07, jsdom 29.1.1),
 * and under a loaded one the first case that paid them took 1628ms, past the
 * unit suite's 850ms bound. A module's top level runs while vitest collects
 * the file, outside every test's and hook's bound. The value is the rule count
 * of that parse.
 */
export const coldParseRules = parseOnce();
