// packages.mjs -- has the packages under node_modules evaluated anew for each
// visit, as the runner has the sources.
//
// VITEST EVALUATES A PACKAGE ONCE A PROCESS: it imports one as node does, which
// keeps it for good. What a source registers with a package as it loads would so
// be there in every later visit. A fault that drops the registering would fail
// no test, and one that registers something else would fail tests of others.
//
// Node keeps a module by its URL, so each visit asks for another. A module that
// was required instead is kept by its file name, and is taken out of the cache.
// Node also remembers which file each `require` led to. Importing a package puts
// the files it passes on in the cache before they ran, and a remembered `require`
// takes such a one for its own caller, and answers it empty: react, whose entry
// is `module.exports = require("./cjs/react.development.js")`. So what was
// remembered is forgotten too.
//
// An ES module that was required can be neither, so the worker refuses it. One
// that exports the name "module.exports" is not told from any other module here,
// and stays as it was: no package of the webapp or the shim has one.
//
// Loaded by node itself before vitest is (worker.mjs, `execArgv`), so that it
// knows which packages vitest and the page are made of: those stay, since a
// second copy of one would be another vitest. What a source leaves in one of
// them stays too.
import { createRequire, registerHooks } from "node:module";
import { pathToFileURL } from "node:url";
import { isModuleNamespaceObject } from "node:util/types";
import { PACKAGES } from "./names.mjs";

const { cache } = createRequire(import.meta.url);
const kept = new Set();
let visit = 0;

/** What was required since the last visit: each caller, with what it asked for. */
let required = new Map();
let forgetting = false;

/** Have node forget where each `require` led: it does before it asks where to look. */
function forget() {
  forgetting = true;
  for (const { from, specifier } of required.values()) {
    try {
      createRequire(from)(specifier);
    } catch (error) {
      if (error !== FORGOTTEN) throw error;
    }
  }
  forgetting = false;
  required = new Map();
}
const FORGOTTEN = new Error("packages: forgotten");

/** The directory of the package a module is in, undefined for none. */
const packageOf = (url) => /^file:.*\/node_modules\/(?:@[^/]+\/)?[^/?]+/.exec(url)?.[0];

registerHooks({
  resolve(specifier, context, next) {
    if (forgetting) throw FORGOTTEN;
    const found = next(specifier, context);
    const home = packageOf(found.url);
    if (home === undefined) return found;
    if (visit === 0) kept.add(home);
    if (kept.has(home)) return found;
    if (![...context.conditions].includes("import")) {
      // An imported entry is loaded by its path, for no caller, and node remembers only a caller's.
      const from = context.parentURL;
      if (from !== undefined) required.set(`${from} ${specifier}`, { from, specifier });
      return found;
    }
    return { ...found, url: `${found.url}${found.url.includes("?") ? "&" : "?"}visit=${visit}` };
  },
});

/** Have every package loaded from now on evaluated, but those loaded before the first call. */
globalThis[PACKAGES] = () => {
  visit += 1;
  for (const file of Object.keys(cache)) {
    const home = packageOf(pathToFileURL(file).href);
    if (home === undefined || kept.has(home)) continue;
    if (isModuleNamespaceObject(cache[file].exports)) throw new Error(`packages: ${file} is an ES module that was required, which no visit can have evaluated anew`);
    delete cache[file];
  }
  forget();
};
