/** The resolve aliases that pin every package to one protobuf runtime (src/proto/ts/protobuf-runtime-aliases.mjs). */
import { existsSync } from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { describe, expect, it } from "vitest";
import { protobufRuntimeAliases } from "../../../proto/ts/protobuf-runtime-aliases.mjs";
import { protobufRuntimeAliases as shimAliases } from "../protobuf-runtime-aliases.js";

const shimRoot = path.resolve(import.meta.dirname, "..");

describe("protobufRuntimeAliases", () => {
  it("resolves into the node_modules beside the calling module, the library itself last", () => {
    // Act.
    const aliases = protobufRuntimeAliases("file:///pkg/with%20space/aliases.ts");

    // Assert.
    const library = "/pkg/with space/node_modules/@bufbuild/protobuf/dist/esm";
    expect(aliases).toEqual([
      { find: "@bufbuild/protobuf/codegenv2", replacement: `${library}/codegenv2/index.js` },
      { find: "@bufbuild/protobuf/reflect", replacement: `${library}/reflect/index.js` },
      { find: "@bufbuild/protobuf/wkt", replacement: `${library}/wkt/index.js` },
      { find: "@bufbuild/protobuf/wire", replacement: `${library}/wire/index.js` },
      { find: "@bufbuild/protobuf", replacement: `${library}/index.js` },
    ]);
  });

  it.each([
    ["a directory's URL", "file:///pkg/"],
    ["a path", "/pkg/aliases.ts"],
    ["another scheme", "https://host/pkg/aliases.ts"],
    ["nothing", undefined],
  ])("refuses %s", (_, given) => {
    // Act / Assert.
    expect(() => protobufRuntimeAliases(given as string)).toThrow(
      `protobuf-runtime-aliases: ${String(given)} is no module's own URL: pass import.meta.url`,
    );
  });
});

describe("the shim's aliases", () => {
  it("name files of its own installed copy", () => {
    // Assert.
    expect(shimAliases).toEqual(protobufRuntimeAliases(pathToFileURL(path.join(shimRoot, "any-module.ts")).href));
    expect(shimAliases.filter(({ replacement }) => !existsSync(replacement))).toEqual([]);
  });
});
