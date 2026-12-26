// build-options.mjs — the one esbuild configuration every Node bundle of this
// package is built with: the shim itself (build.mjs) and the suite's fake
// store run as a process (test/fakes/build-store-server.mjs).
//
// WHY A BUNDLE: the committed protobuf TS stubs live OUTSIDE this package, at
// proto/gen/ts, and import "@bufbuild/protobuf", which Node's runtime resolver
// would look for beside the stub, where no node_modules exists. esbuild
// INLINES it, resolving bare imports from THIS package's node_modules
// (nodePaths), and emits one file. The full account is in build.mjs.
import { mkdir, writeFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import path from "node:path";
import { protobufRuntimeAliases } from "../../../proto/ts/protobuf-runtime-aliases.mjs";
import { esbuildRegistryGuard } from "../../../proto/ts/registry-guard.mjs";

const dir = path.dirname(fileURLToPath(import.meta.url));

/**
 * SOURCE spelled in ASCII alone: every other code unit as its \\u escape.
 *
 * V8 keeps a script's whole source in memory for the process's life, at ONE
 * byte a character while every character is Latin-1 and at TWO for all of them
 * as soon as one is not. The shim's 2.8MB bundle held a few dozen em dashes in
 * comments and one curly quote in a regular expression, and so 5.6MB of every
 * shim's heap (measured 2026-12-23).
 *
 * esbuild already escapes strings (its default charset). What it leaves are
 * comments, where an escape is only text, and regular expressions, where it
 * names the same character. A character there may already stand behind a
 * backslash of its own, which means the character alone: that backslash is
 * dropped, since it would otherwise escape the new escape's own. A TAGGED
 * TEMPLATE would be the one place an escape changes what the program reads
 * (`raw`), so bundleOptions has esbuild write templates as strings and the
 * output holds none.
 */
export function asciiSource(source) {
  return source.replace(/(\\*)([\u0080-\uffff])/g, (_, backslashes, unit) => {
    const own = backslashes.length % 2 === 1 ? backslashes.slice(1) : backslashes;
    return `${own}\\u${unit.charCodeAt(0).toString(16).padStart(4, "0")}`;
  });
}

/** {@link asciiSource} over the finished bundle, as an esbuild plugin. */
function esbuildAsciiOutput() {
  return {
    name: "ascii-output",
    setup(build) {
      build.initialOptions.write = false;
      build.onEnd(async (result) => {
        for (const file of result.outputFiles ?? []) {
          await mkdir(path.dirname(file.path), { recursive: true });
          await writeFile(file.path, file.path.endsWith(".map") ? file.contents : asciiSource(file.text));
        }
      });
    },
  };
}

/** The shared options for bundling `entry` into the single file `outfile`. */
export function bundleOptions(entry, outfile) {
  return {
    entryPoints: [entry],
    outfile,
    bundle: true,
    platform: "node",
    format: "esm",
    target: "node20",
    // No template literal in the output, so no `raw` an ASCII escape could
    // change (asciiSource).
    supported: { "template-literal": false },
    // Resolve the bare imports of the out-of-package proto stubs from THIS
    // package's node_modules.
    nodePaths: [path.join(dir, "node_modules")],
    // AND @bufbuild/protobuf FROM NOWHERE ELSE. nodePaths is asked last, so in
    // a checkout whose proto/node_modules is installed the stubs bundled that
    // second copy, of another version than the tests ran on (2.14.1 beside
    // 2.13.0, 2026-12-23).
    alias: Object.fromEntries(
      protobufRuntimeAliases(new URL(".", import.meta.url)).map(({ find, replacement }) => [find, replacement]),
    ),
    // protobuf-es re-walks every booted dependency's closure for each file it
    // boots; the guard cuts ~55ms from every start (proto/ts/registry-guard.mjs).
    plugins: [esbuildRegistryGuard(), esbuildAsciiOutput()],
  };
}
