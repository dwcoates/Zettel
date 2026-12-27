/** A page module esbuild bundles with a warning: a direct `eval` keeps every name of the bundle alive. */
export const answer: unknown = eval("42");
