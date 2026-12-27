// The environment a fault worker runs its tests in, which it leaves and enters
// anew between two visits.
import { afterEach, expect, it, vi } from "vitest";
import { PAGE } from "../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/names.mjs";

afterEach(() => vi.unstubAllEnvs());

it("is one of vitest's own, left and entered at will", async () => {
  vi.stubEnv("ZETTEL_FAULTS", JSON.stringify({ environment: "node" }));
  const { default: environment } = await import("../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/environment.mjs?node");
  const page = { console: {} };

  const { teardown } = await environment.setup(page, {});
  const entered = ["Console" in page.console];
  for (const act of ["leave", "enter"]) {
    await page[PAGE][act]();
    entered.push("Console" in page.console);
  }
  await teardown(page);
  entered.push("Console" in page.console);

  expect(environment.name).toBe("node");
  expect(entered).toEqual([true, false, true, false]);
});

it("is refused where it is none of vitest's", async () => {
  vi.stubEnv("ZETTEL_FAULTS", JSON.stringify({ environment: "nowhere" }));

  await expect(import("../../../../../tools/test/runner/internal/redundancy/vitestmeasure/js/environment.mjs?nowhere")).rejects.toThrow(/nowhere is none of vitest's own \(.*jsdom/);
});
