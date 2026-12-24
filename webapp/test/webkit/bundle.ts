/**
 * Bundle a WebKit test's page module into ONE classic script, so it runs from
 * `setContent` with no server. Shared by every webkit suite that drives the
 * REAL modules rather than hand-written markup.
 */
import { fileURLToPath } from "node:url";
import { build, type Rollup } from "vite";
import { protobufRuntimeAliases } from "../../protobuf-runtime-aliases";

/**
 * ENTRY's bundle as an iife that assigns its exports to `window[NAME]`.
 *
 * A suite names its page as `new URL("./x-page.ts", import.meta.url)`, which is
 * how the test runner finds what the suite reads: it follows that URL as it
 * does an import, so the suite reruns when anything its page bundles changes.
 * A page named any other way is refused its files by the suite's sandbox.
 */
export async function bundlePage(entry: URL, name: string): Promise<string> {
  const out = await build({
    configFile: false,
    logLevel: "silent",
    resolve: { alias: protobufRuntimeAliases },
    build: {
      write: false,
      minify: false,
      lib: { entry: fileURLToPath(entry), formats: ["iife"], name },
    },
  });
  const outputs = (Array.isArray(out) ? out : [out]) as Rollup.RollupOutput[];
  const chunk = outputs.flatMap((o) => o.output).find((o) => o.type === "chunk");
  if (chunk === undefined || chunk.type !== "chunk") throw new Error("the page bundle has no script chunk");
  return chunk.code;
}
