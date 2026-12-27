/**
 * Bundle a WebKit test's page module into ONE classic script, so it runs from
 * `setContent` with no server. Shared by every webkit suite that drives the
 * REAL modules rather than hand-written markup.
 *
 * ESBUILD, NOT VITE. How production is bundled is not what a layout test asks,
 * and the suite builds some twenty pages a run. What vite adds to an import
 * that the pages' modules use is spelled here: `?raw` is the file's text, and
 * `?inline` a picture's data URL. An import with any other query fails the
 * bundle, naming the file: esbuild alone would drop the query and bundle the
 * file as something vite never makes of it.
 */
import { access, readFile, stat } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { build, type Metafile, type Plugin } from "esbuild";
import { protobufRuntimeAliases } from "../../protobuf-runtime-aliases";

/** Each vite import query a page may use: the files it is for, and the loader it stands for. */
const QUERIES = {
  raw: { files: /./, loader: "text" },
  inline: { files: /\.png$/, loader: "dataurl" },
} as const;

/** Vite's `?raw` and `?inline` imports, as esbuild loads them, and no other query. */
const viteQueries: Plugin = {
  name: "vite-queries",
  setup(b) {
    b.onResolve({ filter: /\?/ }, ({ path: spec, resolveDir }) => {
      const [file, query] = spec.split("?");
      const known = Object.entries(QUERIES).some(([name, { files }]) => name === query && files.test(file));
      if (!known) return { errors: [{ text: `no page bundle reads ${spec}: spell its query in test/webkit/bundle.ts` }] };
      return { path: path.resolve(resolveDir, file), namespace: query };
    });
    for (const [query, { loader }] of Object.entries(QUERIES)) {
      b.onLoad({ filter: /.*/, namespace: query }, async ({ path: file }) => ({ contents: await readFile(file), loader }));
    }
  },
};

/**
 * The page itself and each relative import, found by asking for the files it may
 * name, where esbuild would list their directory. The runner keys a test on the
 * files its page draws and refuses it the listings: keyed on one, the test would
 * rerun for any file added beside them.
 *
 * It refuses a look at a path where nothing is too, in the words it has for a
 * file no key holds. So every answer but a file is passed over here, and told in
 * full when no path held one.
 */
const askedFor: Plugin = {
  name: "asked-for",
  setup(b) {
    b.onResolve({ filter: /^(?:\.\.?)?\// }, async ({ path: spec, resolveDir }) => {
      if (resolveDir.split(path.sep).includes("node_modules")) return undefined;
      const file = path.resolve(resolveDir, spec);
      const stem = file.replace(/\.js$/, "");
      const missed: string[] = [];
      for (const asked of [file, `${stem}.ts`, `${stem}.tsx`]) {
        try {
          if ((await stat(asked)).isFile()) return { path: asked };
          missed.push(`${asked} is no file`);
        } catch (error) {
          missed.push(String(error));
        }
      }
      return { errors: [{ text: `no file answers ${spec}: ${missed.join("; ")}` }] };
    });
  },
};

/** A page's script, and every file of ours it was made from, by absolute path. */
interface Bundle {
  code: string;
  inputs: readonly string[];
}

/** Every bundle this process has built, by entry and global name. */
const built = new Map<string, Promise<Bundle>>();

/**
 * ENTRY's bundle as one classic script, built once per process. ENTRY is
 * `new URL("./x-page.ts", import.meta.url)`, spelled in the test: that is how
 * the runner finds the page among what the test reads, so an edit to a module
 * the page draws reruns the test.
 *
 * EVERY CALL LOOKS UP EVERY FILE OF THE BUNDLE, a cached one's too. The runner
 * holds a test file to the reads it sees that file make through `node:fs`
 * (tools/test/runner/vitest/file-reads.mjs), and it sees neither esbuild's process nor a
 * bundle an earlier file built. The lookup is what makes a page module the
 * runner's import graph missed fail the run, instead of leaving a stale pass.
 *
 * With EXPORTS_NAME, the bundle publishes ENTRY's exports on
 * `window[EXPORTS_NAME]`, for a page that is only modules handed to the test. A
 * page that sets its own `window` property is bundled with no name: the
 * bundler's assignment runs last, so under the same name it would replace the
 * page's own. A name for a page that exports nothing throws as the page boots.
 */
export async function bundlePage(entry: URL, exportsName?: string): Promise<string> {
  const key = `${exportsName ?? ""} ${entry.href}`;
  let bundle = built.get(key);
  if (bundle === undefined) {
    bundle = buildPage(fileURLToPath(entry), exportsName);
    built.set(key, bundle);
  }
  const { code, inputs } = await bundle;
  await Promise.all(inputs.map((file) => access(file)));
  return code;
}

/**
 * The files a bundle was made from, by absolute path, but for installed
 * packages, which git ignores and no reuse key holds. esbuild names one
 * relative to where it ran, after its namespace when a plugin loaded it, and
 * names too what a package turns off in a browser, which it never read.
 */
function ownInputs({ inputs }: Metafile): string[] {
  const queried = new RegExp(`^(?:${Object.keys(QUERIES).join("|")}):`);
  const read = Object.keys(inputs).filter((name) => !name.startsWith("(disabled):"));
  return [...new Set(read.map((name) => path.resolve(name.replace(queried, ""))))]
    .filter((file) => !file.split(path.sep).includes("node_modules"));
}

/** What a named bundle runs last: a page with no exports leaves its name undefined or an empty object. */
function refuseNoExports(entry: string, exportsName: string): string {
  const refusal = `${path.basename(entry)} exports nothing to publish as window.${exportsName}: bundle it with no name`;
  return `if (Object.keys(${exportsName} ?? {}).length === 0) throw new Error(${JSON.stringify(refusal)});`;
}

async function buildPage(entry: string, exportsName: string | undefined): Promise<Bundle> {
  const { outputFiles, metafile, warnings } = await build({
    entryPoints: [entry],
    bundle: true,
    write: false,
    metafile: true,
    format: "iife",
    ...(exportsName === undefined
      ? {}
      : { globalName: exportsName, footer: { js: refuseNoExports(entry, exportsName) } }),
    target: "es2022",
    alias: Object.fromEntries(protobufRuntimeAliases.map(({ find, replacement }) => [find, replacement])),
    plugins: [viteQueries, askedFor],
    // What of the package's tsconfig changes the emitted code. A page runs in
    // strict mode, as the modules production ships do.
    tsconfigRaw: { compilerOptions: { alwaysStrict: true, useDefineForClassFields: true, jsx: "react-jsx" } },
    logLevel: "silent",
  });
  if (warnings.length > 0) throw new Error(`${path.basename(entry)} bundles with warnings: ${warnings.map(({ text }) => text).join("; ")}`);
  return { code: outputFiles[0].text, inputs: ownInputs(metafile) };
}
