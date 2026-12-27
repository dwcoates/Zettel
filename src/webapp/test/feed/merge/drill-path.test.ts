// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { drillPath, openedIn } from "../../../src/feed/merge/drill-path.js";
import { harness } from "../harness.js";

/** A path of PARTS and what each click opened. */
function path(...parts: string[]) {
  const opened: string[] = [];
  const el = drillPath(parts.map((label) => ({ label, open: () => opened.push(label) })));
  const click = (i: number) => el.querySelectorAll<HTMLElement>(".merge-path-back, .merge-path-part")[i]?.click();
  return { el, opened, click };
}

describe("drillPath", () => {
  it("reads back, then every level", () => {
    expect(path("running", "webapp", "test").el.textContent).toBe("< backrunning / webapp / test");
  });

  it("opens the level above from back, and any level from its part", () => {
    const p = path("running", "webapp", "test");
    p.click(0);
    p.click(1);
    expect(p.opened).toEqual(["webapp", "running"]);
  });

  it("has no back at the outermost level", () => {
    expect(path("running").el.querySelector(".merge-path-back")).toBeNull();
  });
});

describe("openedIn", () => {
  it("keeps one page's opened levels, apart from another's", () => {
    const a = harness().ctx;
    const b = harness().ctx;
    openedIn(a).set("step", "row");
    expect([openedIn(a).get("step"), openedIn(b).get("step")]).toEqual(["row", undefined]);
  });
});
