// The vite plugin that serves a package's modules with their faults laid out.
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { parseAst, transformWithEsbuild } from "vite";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { faultPlugin } from "../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/plugin.mjs";

const strip = { name: "vite:esbuild", transform: (text, file) => transformWithEsbuild(text, file, { target: "esnext", sourcemap: true }) };

let root;
beforeEach(() => {
  root = mkdtempSync(path.join(tmpdir(), "plugin-"));
});
afterEach(() => rmSync(root, { recursive: true }));

/** The plugin over SOURCES, each a name and its text, with its layout. */
async function over(sources, plugins = [strip]) {
  let layout;
  for (const [name, text] of Object.entries(sources)) writeFileSync(path.join(root, name), text);
  const files = Object.keys(sources).map((name) => path.join(root, name));
  const plugin = faultPlugin({ files, parse: parseAst, laid: (it) => (layout = it) });
  await plugin.configResolved({ root, plugins });
  return { plugin, layout, files };
}

describe("the layout", () => {
  it("numbers the faults on from file to file, each where its source has it", async () => {
    const { layout } = await over({ "a.ts": "export const a = (n: number): number => n;\n", "b.ts": "\nexport const b = true;\n" });

    expect(layout.faults.map((one) => one.id)).toEqual(layout.faults.map((_, i) => i + 1));
    expect(layout.faults.find((one) => one.op === "flip constant")).toMatchObject({ file: "b.ts", line: 2, col: 18 });
    expect(layout.faults[0]).toMatchObject({ file: "a.ts", line: 1 });
  });

  it("goes by a hash of its sources alone", async () => {
    const one = await over({ "a.ts": "export const a = 1;" });
    const same = await over({ "a.ts": "export const a = 1;" });
    const other = await over({ "a.ts": "export const a = 2;" });

    expect(same.layout.hash).toBe(one.layout.hash);
    expect(other.layout.hash).not.toBe(one.layout.hash);
  });

  it("is refused where vite strips no TypeScript", async () => {
    await expect(over({ "a.ts": "export const a = 1;" }, [])).rejects.toThrow("vite's esbuild plugin is not there");
  });
});

describe("a module served", () => {
  it("is the rewritten one, and any other is left as it is", async () => {
    const { plugin, files } = await over({ "a.ts": "export const a = true;" });
    const { code: text } = await strip.transform("export const a = true;", files[0]);

    expect(plugin.transform(text, files[0]).code).not.toBe(text);
    expect(plugin.transform("x", `${files[0]}?raw`)).toBeUndefined();
    expect(plugin.transform("x", path.join(root, "b.ts"))).toBeUndefined();
  });

  it("is refused as other text than its faults were laid out in", async () => {
    const { plugin, files } = await over({ "a.ts": "export const a = true;" });

    expect(() => plugin.transform("export const a = false;", files[0])).toThrow("is served as other code");
  });
});
