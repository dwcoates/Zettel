/**
 * The shared page bundler (bundle.ts): one classic script, publishing either
 * what the page sets on `window` itself or the entry's exports under a name,
 * which is what every webkit suite driving the real modules relies on.
 */
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { runInNewContext } from "node:vm";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { bundlePage } from "./bundle";
import { rejectionOf } from "./rejection";

/** A page of its own in a directory of its own, importing SPEC, which it writes as FILE. */
async function pageImporting(scratch: string, spec: string, file: string): Promise<{ page: URL; imported: string }> {
  const dir = await mkdtemp(path.join(scratch, "page-"));
  const imported = path.join(dir, file);
  await mkdir(path.join(imported, ".."), { recursive: true });
  await writeFile(imported, "export default 1;");
  const page = path.join(dir, "page.ts");
  await writeFile(page, `import part from ${JSON.stringify(spec)};\nexport const value = part;\n`);
  return { page: pathToFileURL(page), imported };
}

describe("bundlePage", () => {
  // Each bundle is a real build, paid in the hook: a test body only reads
  // what the hook produced (vitest.webkit.config.ts).
  let code: string;
  let refusal: unknown;
  let queries: { text: string; picture: string };
  let unknownForm: unknown;
  let inlinedSheet: unknown;
  let warned: unknown;
  let strict: string;
  let svg: string;
  let png: Buffer;
  let selfPublished: string;
  let named: string;

  beforeAll(async () => {
    code = await bundlePage(new URL("./fixtures/bundle-entry.ts", import.meta.url), "bundleEntry");
    refusal = await rejectionOf(bundlePage(new URL("./fixtures/no-such-entry.ts", import.meta.url), "missing"));
    const sandbox: Record<string, unknown> = {};
    runInNewContext(await bundlePage(new URL("./fixtures/bundle-queries.ts", import.meta.url), "queries"), sandbox);
    queries = sandbox.queries as typeof queries;
    unknownForm = await rejectionOf(bundlePage(new URL("./fixtures/bundle-unknown.ts", import.meta.url), "unknown"));
    inlinedSheet = await rejectionOf(bundlePage(new URL("./fixtures/bundle-inline-css.ts", import.meta.url), "inlineCss"));
    warned = await rejectionOf(bundlePage(new URL("./fixtures/bundle-warning.ts", import.meta.url), "warning"));
    strict = await bundlePage(new URL("./fixtures/bundle-strict.ts", import.meta.url), "strict");
    const selfPublishing = new URL("./fixtures/bundle-self-published.ts", import.meta.url);
    selfPublished = await bundlePage(selfPublishing);
    named = await bundlePage(selfPublishing, "selfPublished");
    svg = await readFile(new URL("../../../../assets/glyphs/merge.svg", import.meta.url), "utf8");
    png = await readFile(new URL("../../../../assets/p1.png", import.meta.url));
  });

  it("assigns the entry's exports to the named global", () => {
    // Arrange
    const sandbox: Record<string, unknown> = {};

    // Act
    runInNewContext(code, sandbox);

    // Assert
    expect((sandbox.bundleEntry as { answer: number }).answer).toBe(42);
  });

  it("leaves a page bundled with no name the property it set itself", () => {
    // Arrange
    const sandbox: Record<string, unknown> = {};
    sandbox.window = sandbox;

    // Act
    runInNewContext(selfPublished, sandbox);

    // Assert
    expect((sandbox.selfPublished as { answer: number }).answer).toBe(42);
  });

  it("refuses to publish the exports of a page that has none", () => {
    // Arrange
    const sandbox: Record<string, unknown> = {};
    sandbox.window = sandbox;

    // Act + Assert
    expect(() => {
      runInNewContext(named, sandbox);
    }).toThrow(/bundle-self-published\.ts exports nothing/);
  });

  it("refuses an entry that does not exist", () => {
    // Arrange + Act: the hook's bundle of a missing entry. Assert
    expect(refusal).toBeInstanceOf(Error);
  });

  it("reads a ?raw import as the file's text", () => {
    // Arrange + Act: the hook's bundle. Assert
    expect(queries.text).toBe(svg);
  });

  it("reads an ?inline import as the file's data URL", () => {
    // Arrange + Act: the hook's bundle. Assert
    expect(queries.picture).toBe(`data:image/png;base64,${png.toString("base64")}`);
  });

  it("refuses an import query it does not spell, naming the file", () => {
    // Arrange + Act: the hook's bundle of a ?url import. Assert
    expect(String(unknownForm)).toMatch(/no page bundle reads \.\/bundle-entry\.ts\?url/);
  });

  it("refuses to inline a file that is no picture", () => {
    // Arrange + Act: the hook's bundle of a stylesheet's ?inline import. Assert
    expect(String(inlinedSheet)).toMatch(/no page bundle reads \S+styles\.css\?inline/);
  });

  it("refuses a page that bundles with a warning, naming the page", () => {
    // Arrange + Act: the hook's bundle of a page with a direct eval. Assert
    expect(String(warned)).toMatch(/bundle-warning\.ts bundles with warnings/);
  });

  it("runs a page in strict mode, as production's modules run", () => {
    // Arrange + Act + Assert: a write to a frozen object throws in strict mode alone.
    expect(() => {
      runInNewContext(strict, {});
    }).toThrow(/read.?only|assign/i);
  });

});

/**
 * What a second file that drives the same page gets. The runner sees only what
 * a test file reads through node:fs, so a cached bundle looks its files up
 * again, which shows here as a failure once one of them is gone.
 */
describe("a page bundled again", () => {
  const imports = [
    { kind: "a module", spec: "./part", file: "part.ts" },
    { kind: "a file's text", spec: "./part.svg?raw", file: "part.svg" },
    { kind: "a picture", spec: "./part.png?inline", file: "part.png" },
  ];
  const refusals = new Map<string, { imported: string; refusal: unknown }>();
  let scratch: string;
  let first: string;
  let afterAnEdit: string;
  let withoutItsPackage: string;
  let withItsPackage: string;
  let withAModuleTurnedOff: unknown;

  beforeAll(async () => {
    scratch = await mkdtemp(path.join(tmpdir(), "zettel-bundle-"));
    const edited = await pageImporting(scratch, "./part", "part.ts");
    first = await bundlePage(edited.page, "edited");
    await writeFile(edited.imported, "export default 2;");
    afterAnEdit = await bundlePage(edited.page, "edited");
    for (const { kind, spec, file } of imports) {
      const { page, imported } = await pageImporting(scratch, spec, file);
      await bundlePage(page, "removed");
      await rm(imported);
      refusals.set(kind, { imported, refusal: await rejectionOf(bundlePage(page, "removed")) });
    }
    const installed = await pageImporting(scratch, "part", "node_modules/part/index.js");
    withItsPackage = await bundlePage(installed.page, "installed");
    await rm(installed.imported);
    withoutItsPackage = await bundlePage(installed.page, "installed");
    const turnedOff = await pageImporting(scratch, "./part", "part.ts");
    const beside = path.join(turnedOff.imported, "..");
    await writeFile(path.join(beside, "package.json"), JSON.stringify({ browser: { "./server.js": false } }));
    await writeFile(path.join(beside, "server.js"), "throw new Error();");
    await writeFile(turnedOff.imported, 'import "./server.js";\nexport default 1;');
    withAModuleTurnedOff = await rejectionOf(bundlePage(turnedOff.page, "turnedOff"));
  });

  afterAll(async () => {
    await rm(scratch, { recursive: true });
  });

  it("is built once, however many suites drive it", () => {
    // Arrange + Act: the hook's second bundle, of a page edited in between. Assert
    expect(afterAnEdit).toBe(first);
  });

  it.each(imports)("looks up $kind it was made from", ({ kind }) => {
    // Arrange + Act: the hook's second bundle, of a page whose import is gone. Assert
    const { imported, refusal } = refusals.get(kind)!;
    expect(refusal).toMatchObject({ code: "ENOENT" });
    expect(String(refusal)).toContain(imported);
  });

  it("does not look up an installed package's files, which no reuse key holds", () => {
    // Arrange + Act: the hook's second bundle, of a page whose package is gone. Assert
    expect(withoutItsPackage).toBe(withItsPackage);
  });

  it("does not look up a module turned off for a browser, which esbuild never read", () => {
    // Arrange + Act: the hook's bundle of a page whose package.json turns one off. Assert
    expect(withAModuleTurnedOff).toBeNull();
  });
});
