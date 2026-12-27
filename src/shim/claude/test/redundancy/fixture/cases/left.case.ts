// What a visit leaves outside its modules, and tests the worker says something
// more of than how they ended.
import { spawnSync } from "node:child_process";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import path from "node:path";
import nodeProcess from "node:process";
import { ScalarType } from "@bufbuild/protobuf";
import { describe, expect, it, vi } from "vitest";
import { countedOr } from "../src/rate.js";

const left = (): object => ({
  global: "zettelLeft" in globalThis,
  stubbed: "zettelStubbed" in globalThis,
  env: process.env.ZETTEL_LEFT,
  home: process.env.HOME !== undefined,
  listeners: process.listenerCount("SIGUSR2"),
  directory: path.basename(process.cwd()),
  mocked: vi.isMockFunction(console.debug),
  inherited: "zettelLeft" in [],
  inPackage: "zettelLeft" in ScalarType,
  exits: process.exitCode,
  replaced: globalThis.process !== nodeProcess,
});

describe("left", () => {
  it("leaves a mess", () => {
    Object.assign(globalThis, { zettelLeft: 1 });
    vi.stubGlobal("zettelStubbed", 1);
    process.env.ZETTEL_LEFT = "1";
    delete process.env.HOME;
    process.on("SIGUSR2", () => undefined);
    process.chdir(tmpdir());
    vi.spyOn(console, "debug");
    Object.assign(Array.prototype, { zettelLeft: 1 });
    Object.assign(ScalarType, { zettelLeft: 1 });
    process.exitCode = 3;
    setInterval(() => undefined, 1_000);
    // By node's own setter, which leaves the property looking as it was.
    Object.assign(globalThis, { process: Object.create(process) as object });
  });

  it("finds none", () => {
    expect(left()).toEqual({ global: false, stubbed: false, env: undefined, home: true, listeners: 0, directory: "fixture", mocked: false, inherited: false, inPackage: false, exits: undefined, replaced: false });
  });

  it("listens until somebody calls", async () => {
    const server = createServer((caller) => {
      caller.end();
      server.close();
    });
    await new Promise<void>((resolve) => server.listen(path.join(tmpdir(), "left.sock"), resolve));
  });

  it("starts a node", () => {
    expect(spawnSync(process.execPath, ["-e", ""]).status).toBe(0);
  });

  it("is refused", () => {
    throw new Error("could not write", { cause: Object.assign(new Error("open"), { code: "EPERM" }) });
  });

  it("hides that its loop never ended", () => {
    expect(countedOr(3, 3)).toBe(3);
  });
});
