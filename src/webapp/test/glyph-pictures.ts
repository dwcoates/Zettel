/**
 * The shared glyph pictures, read off disk for the tests that check what the
 * rail draws against them: assets/glyphs/<name>.svg at the module root, the
 * files the Emacs tab bar draws too (AGENTS.md, "Status glyphs are one set of
 * pictures, drawn as tall as a text row").
 */
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

/**
 * The module's assets/glyphs/ directory, in the one spelling the test runner
 * follows (rules/webkit/named-files.rules.test.ts), so an edited picture
 * reruns every test that reads one.
 *
 * The `.toString()` keeps Vite from rewriting that spelling into a served
 * asset's URL, which it does to a jsdom test and which names no file.
 */
export const GLYPH_PICTURE_DIR = fileURLToPath(new URL("../../../assets/glyphs/", import.meta.url.toString()));

/** The SVG markup of glyph NAME's picture, exactly as the file holds it. */
export function readGlyphPicture(name: string): string {
  return readFileSync(path.join(GLYPH_PICTURE_DIR, `${name}.svg`), "utf8");
}
