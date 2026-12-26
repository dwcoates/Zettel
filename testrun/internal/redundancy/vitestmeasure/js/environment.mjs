// environment.mjs -- the environment a worker's tests run in: one of vitest's
// own, which the runner can leave and enter anew between two visits (room.mjs).
//
// vitest makes a worker's environment once, for every file it runs. A page kept
// from visit to visit would hand a test what a faulted one before it left there.
import { builtinEnvironments } from "vitest/runtime";
import { PAGE } from "./names.mjs";

const { environment: name } = JSON.parse(process.env.ZETTEL_FAULTS);
const own = builtinEnvironments[name];
if (own === undefined) throw new Error(`environment: ${name} is none of vitest's own (${Object.keys(builtinEnvironments).join(", ")})`);

export default {
  name: own.name,
  viteEnvironment: own.viteEnvironment,
  async setup(global, options) {
    let page = await own.setup(global, options);
    global[PAGE] = {
      leave: () => page.teardown(global),
      async enter() {
        page = await own.setup(global, options);
      },
    };
    return { teardown: (all) => page.teardown(all) };
  },
};
