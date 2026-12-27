// plugin.mjs -- the vite plugin that hands vitest the rewritten modules
// (schema.mjs) of a package under measurement.
//
// NO SOURCE IS EVER WRITTEN. The rewrite happens as vite serves a module, so
// nothing is left behind when a measurement is cut short, and two of one
// checkout do not meet.
//
// A FAULT HAS ONE NUMBER IN EVERY PROCESS OF A MEASUREMENT, or a trace of one
// would name another's faults. So the whole layout is made before any module is
// served, from the transform vite itself uses, and every module served must be
// the text its layout was made of.
import { createHash } from "node:crypto";
import { readFileSync, readdirSync } from "node:fs";
import { SourceMap } from "node:module";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { layOut } from "./schema.mjs";

/**
 * The plugin for the sources FILES (absolute paths), whose faults are numbered
 * from 1 on in that order. PARSE is vite's `parseAst`. LAID is called with the
 * whole layout: `{hash, faults: [{id, file, line, col, start, end, fn, op,
 * kind}]}`, each FILE relative to vite's root. The hash is of all a verdict
 * depends on here: the rewritten code, the faults, and the files beside this one.
 */
export function faultPlugin({ files, parse, laid }) {
  const modules = new Map(); // path -> {text, code}
  return {
    name: "zettel:faults",
    // After TypeScript is gone, and before vite rewrites the imports.
    enforce: "post",
    async configResolved(config) {
      const strip = config.plugins.find((one) => one.name === "vite:esbuild")?.transform;
      if (strip === undefined) throw new Error("plugin: vite's esbuild plugin is not there to strip TypeScript");
      const faults = [];
      const hash = createHash("sha256");
      const here = path.dirname(fileURLToPath(import.meta.url));
      for (const name of readdirSync(here).filter((one) => one.endsWith(".mjs")).sort()) hash.update(`${name}\n${readFileSync(path.join(here, name), "utf8")}`);
      for (const file of files) {
        const { code: text, map } = await (strip.handler ?? strip).call({ warn: refuse }, readFileSync(file, "utf8"), file);
        const { code, faults: found } = layOut(text, parse(text), faults.length + 1);
        modules.set(file, { text, code });
        const at = positions(text, map);
        const name = path.relative(config.root, file);
        hash.update(`${name}\n${text}\n${code}\n${JSON.stringify(found)}`);
        for (const { op, kind, start, end, fn } of found) faults.push({ id: faults.length + 1, file: name, ...at(start), start, end, fn, op, kind });
      }
      laid({ hash: hash.digest("hex"), faults });
    },
    transform(text, id) {
      const [file, query] = id.split("?");
      const module = modules.get(file);
      // `?raw` and its like are a file's text, not a module of it.
      if (module === undefined || /(^|&)(raw|url|inline)\b/.test(query ?? "")) return undefined;
      if (text !== module.text) throw new Error(`plugin: ${file} is served as other code than its faults were laid out in`);
      return { code: module.code, map: null };
    },
  };
}

function refuse(message) {
  throw new Error(`plugin: ${message.message ?? message}`);
}

/** Where an offset of TEXT stands in the source MAP leads back to, from 1. */
function positions(text, map) {
  const source = new SourceMap(typeof map === "string" ? JSON.parse(map) : map);
  const starts = [0];
  for (let i = text.indexOf("\n"); i >= 0; i = text.indexOf("\n", i + 1)) starts.push(i + 1);
  return (offset) => {
    let low = 0;
    let high = starts.length - 1;
    while (low < high) {
      const middle = (low + high + 1) >> 1;
      if (starts[middle] <= offset) low = middle;
      else high = middle - 1;
    }
    const { originalLine, originalColumn } = source.findEntry(low, offset - starts[low]);
    if (originalLine === undefined) throw new Error(`plugin: offset ${offset} leads back to no source`);
    return { line: originalLine + 1, col: originalColumn + 1 };
  };
}
