import { afterEach, describe, expect, it } from "vitest";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { LAYOUT_FILE, findRoot, layoutPath, type LayoutGroup } from "../src/layout.js";

/** src/proto/vocab/layout.json, the contract every runtime's resolver is held to. */
const contract = JSON.parse(
  fs.readFileSync(fileURLToPath(new URL("../../../proto/vocab/layout.json", import.meta.url)), "utf8"),
) as {
  file: string;
  entries: Record<LayoutGroup, string[]>;
  cases: { name: string; layout: string; group: LayoutGroup; entry: string; path?: string; refused?: boolean }[];
};

const roots: string[] = [];
afterEach(() => {
  roots.splice(0).forEach((r) => fs.rmSync(r, { recursive: true, force: true }));
});

/** A throwaway directory, holding BODY as its layout file when given. */
function makeRoot(body?: string): string {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "shim-layout-"));
  roots.push(root);
  if (body !== undefined) {
    fs.mkdirSync(path.dirname(path.join(root, LAYOUT_FILE)), { recursive: true });
    fs.writeFileSync(path.join(root, LAYOUT_FILE), body, "utf8");
  }
  return root;
}

describe("layoutPath", () => {
  it("reads the file the contract names", () => {
    expect(LAYOUT_FILE).toBe(contract.file);
  });

  it.each(contract.cases.filter((c) => c.refused !== true))("resolves: $name", ({ layout, group, entry, path: want }) => {
    // Arrange
    const root = makeRoot(layout);
    // Act
    const got = layoutPath(root, group, entry);
    // Assert
    expect(got).toBe(path.join(root, want ?? ""));
  });

  it.each(contract.cases.filter((c) => c.refused === true))("refuses, naming the file: $name", ({ layout, group, entry }) => {
    // Arrange
    const root = makeRoot(layout);
    // Act + Assert
    expect(() => layoutPath(root, group, entry)).toThrow(`shim: the layout file ${path.join(root, LAYOUT_FILE)}: `);
  });

  it("refuses a checkout with no layout file, naming it", () => {
    // Arrange
    const root = makeRoot();
    // Act + Assert
    expect(() => layoutPath(root, "sources", "vocab")).toThrow(`shim: the layout file ${path.join(root, LAYOUT_FILE)}: cannot be read: ENOENT`);
  });

  it("resolves every entry of the contract from this checkout's own file", () => {
    // Arrange
    const root = findRoot(path.dirname(fileURLToPath(import.meta.url)));
    // Act
    const resolved = (["sources", "artifacts"] as const).flatMap((group) =>
      contract.entries[group].map((entry) => layoutPath(root, group, entry)),
    );
    // Assert
    expect(resolved).toHaveLength(contract.entries.sources.length + contract.entries.artifacts.length);
  });
});

describe("findRoot", () => {
  it.each(["", "a", "a/b/c"])("finds the checkout from %j beneath it", (below) => {
    // Arrange
    const root = makeRoot("{}");
    // Act + Assert
    expect(findRoot(path.join(root, below))).toBe(root);
  });

  it("refuses a directory that stands in no checkout, naming it", () => {
    // Arrange
    const dir = makeRoot();
    // Act + Assert
    expect(() => findRoot(dir)).toThrow(`shim: no directory at or above ${dir} holds ${LAYOUT_FILE}`);
  });
});
