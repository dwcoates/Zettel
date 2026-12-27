import { describe, expect, it } from "vitest";
import { zettelViteServer } from "../../../../tools/build/vite-server.mjs";
import unitConfig from "../vitest.config.js";
import integrationConfig from "../vitest.integration.config.js";

// Every config serves the Zettel module through the one shared definition,
// so the generated stubs and images load wherever vitest runs.
describe.each([
  { name: "vitest.config.ts", config: unitConfig },
  { name: "vitest.integration.config.ts", config: integrationConfig },
])("$name", ({ config }) => {
  it("serves the Zettel module through tools/build/vite-server.mjs", () => {
    expect(config.server).toBe(zettelViteServer);
  });
});
