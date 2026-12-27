// test/integration-support/build-hosted-shim.mjs — the shim, built twice from
// the same sources: as dist/main.js, the program the daemon spawns (build.mjs,
// imported here), and as the pair hosted-shim.ts runs inside a test process.
//
// THE PAIR:
//   - dist/hosted/shared.cjs: the modules that hold no state of a shim's, once
//     per test process. They are the generated protobuf modules and the
//     packages under them, and evaluating them is nearly half of what starting
//     a shim costs.
//   - dist/hosted/shim.cjs: every module of the shim's own, and the Connect
//     node transport, whose connections are a shim's. It is evaluated afresh for
//     every hosted shim, so each has its own module-level state, exactly as
//     each process does.
import { build } from "esbuild";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { bundleOptions } from "../../build-options.mjs";
import { define } from "../../build.mjs";

const pkg = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..");
const generated = path.resolve(pkg, "..", "..", "..", "src", "proto", "gen", "ts") + path.sep;
const out = path.join(pkg, "dist", "hosted");

/** The packages whose modules hold no state of a shim's. */
const SHARED_PACKAGES = /^(@bufbuild\/protobuf|@connectrpc\/connect|zod)(\/|$)/;

/** The shared modules the shim's bundle asks for, by id, as what to import each from. */
const shared = new Map();

/** Leaves every shared module out of the shim's bundle, noting it in `shared`. */
const leaveOutShared = {
  name: "leave-out-shared",
  setup(builder) {
    builder.onResolve({ filter: SHARED_PACKAGES }, ({ path: id }) => {
      shared.set(id, id);
      return { path: id, external: true };
    });
    builder.onResolve({ filter: /\/proto\/gen\/ts\// }, ({ path: imported, resolveDir }) => {
      const file = path.resolve(resolveDir, imported);
      if (!file.startsWith(generated)) throw new Error(`hosted shim: ${imported} is no generated protobuf module`);
      const id = `src/proto/gen/ts/${file.slice(generated.length)}`;
      shared.set(id, file);
      return { path: id, external: true };
    });
  },
};

const options = { platform: "node", format: "cjs", logLevel: "warning" };
const shim = bundleOptions(path.join(pkg, "src/main.ts"), path.join(out, "shim.cjs"));
await build({
  ...shim,
  ...options,
  plugins: [leaveOutShared, ...shim.plugins],
  external: ["@anthropic-ai/claude-agent-sdk"],
  // hosted-shim.ts hands the bundle the url of dist/main.js, which it stands for.
  define: { ...define, "import.meta.url": "__shimModuleUrl" },
});

const modules = [...shared];
await build({
  ...bundleOptions("", path.join(out, "shared.cjs")),
  ...options,
  entryPoints: undefined,
  stdin: {
    resolveDir: pkg,
    contents: [
      ...modules.map(([, from], at) => `import * as m${at} from ${JSON.stringify(from)};`),
      `export const modules = { ${modules.map(([id], at) => `${JSON.stringify(id)}: m${at}`).join(", ")} };`,
    ].join("\n"),
  },
});
