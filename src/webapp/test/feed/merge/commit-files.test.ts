// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { create } from "@bufbuild/protobuf";
import {
  ReadMergeCommitFilesResponseSchema,
  type ReadMergeCommitFilesResponse,
} from "../../../../../proto/gen/ts/zettel/v1/endpoint_read_merge_commit_files_pb";
import { commitFiles, COMMIT_EMPTY, COMMIT_PRUNED } from "../../../src/feed/merge/commit-files.js";
import { harness } from "../harness.js";
import { settle } from "../../settled.js";

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
  document.body.innerHTML = "";
});

const paths = (...found: string[]): ReadMergeCommitFilesResponse =>
  create(ReadMergeCommitFilesResponseSchema, { result: { case: "success", value: { paths: found } } });
const refused = (kase: "unknownCommit" | "notYetAdopted"): ReadMergeCommitFilesResponse =>
  create(ReadMergeCommitFilesResponseSchema, { result: { case: "error", value: { cause: { case: kase, value: {} } } } } as never);

/** A commit's files control over SCRIPT, and a press of its toggle. */
function drawn(script: () => ReadMergeCommitFilesResponse) {
  const h = harness({ readMergeCommitFiles: script });
  const el = commitFiles(h.ctx, "abcdef0", "files");
  document.body.append(el);
  const press = async () => {
    el.querySelector<HTMLElement>(".merge-commit-files-toggle")?.click();
    await settle();
  };
  const files = () => [...el.querySelectorAll(".merge-commit-file")].map((e) => e.textContent);
  const hidden = () => el.querySelector<HTMLElement>(".merge-commit-files-list")?.hidden;
  return { h, press, files, hidden };
}

describe("a commit's files", () => {
  it("are read only once it is opened, naming the commit", async () => {
    const d = drawn(() => paths("a.go"));
    const before = d.h.calls.readMergeCommitFiles.length;
    await d.press();
    expect([before, d.h.calls.readMergeCommitFiles.map((r) => r.sha)]).toEqual([0, ["abcdef0"]]);
  });

  it.each([
    ["the paths it changed", () => paths("a.go", "b.go"), ["a.go", "b.go"]],
    ["that it changed nothing", () => paths(), [COMMIT_EMPTY]],
    ["that the repository pruned it", () => refused("unknownCommit"), [COMMIT_PRUNED]],
  ])("open into %s", async (_name, script, want) => {
    const d = drawn(script);
    await d.press();
    expect(d.files()).toEqual(want);
  });

  it("close and open again without reading them again", async () => {
    const d = drawn(() => paths("a.go"));
    await d.press();
    await d.press();
    const closed = d.hidden();
    await d.press();
    expect([closed, d.hidden(), d.h.calls.readMergeCommitFiles.length]).toEqual([true, false, 1]);
  });

  it("file any other refusal on the chip and ask again on the next opening", async () => {
    const d = drawn(() => refused("notYetAdopted"));
    await d.press();
    await d.press();
    expect([d.h.sink.reported.length > 0, d.h.calls.readMergeCommitFiles.length]).toEqual([true, 2]);
  });

  it("are read at once, with no control, for a commit already open", async () => {
    const h = harness({ readMergeCommitFiles: () => paths("a.go") });
    const el = commitFiles(h.ctx, "abcdef0");
    await settle();
    expect([el.querySelector(".merge-commit-files-toggle"), el.querySelector(".merge-commit-file")?.textContent]).toEqual([null, "a.go"]);
  });
});
