/**
 * commit-files — a rebased commit opened into the files it changed.
 *
 * READ WHEN IT IS OPENED (`ReadMergeCommitFiles`), once: a commit's files
 * never change. A commit the repository pruned says so where its files would
 * be, and a read that failed is asked for again by the next opening.
 */
import { create } from "@bufbuild/protobuf";
import {
  ReadMergeCommitFilesRequestSchema,
  ReadMergeCommitFilesResponseSchema,
} from "../../../../../proto/gen/ts/zettel/v1/endpoint_read_merge_commit_files_pb";
import { createControl, onOwnClick } from "../../control.js";
import { controlPlaneFailed } from "../../failure/sink.js";
import { createLogger } from "../../log.js";
import type { AppContext } from "../../rpc/context.js";
import { reportedUnary } from "../../rpc/control-call.js";
import { guardMalformed } from "../../rpc/guard.js";
import { refusalOf } from "../../rpc/refuse.js";
import { requireCase } from "../../rpc/strict.js";

const log = createLogger("webapp.feed.merge.commit-files");

/** The chip's `request` evidence for a commit whose files could not be read. */
export const READ_COMMIT_FILES_REQUEST = "show a commit's files";
/** What a pruned commit opens to. */
export const COMMIT_PRUNED = "The repository no longer holds this commit.";
/** What a commit that changed nothing opens to. */
export const COMMIT_EMPTY = "This commit changed no file.";

/**
 * A control reading LABEL for commit SHA and, once opened, the files under it.
 * With no LABEL the commit is open already: its files alone, read at once.
 */
export function commitFiles(ctx: AppContext, sha: string, label?: string): HTMLElement {
  const el = document.createElement("div");
  el.className = "merge-commit-files";
  const toggle = createControl();
  toggle.className = "merge-commit-files-toggle";
  toggle.textContent = label ?? "";
  const list = document.createElement("div");
  list.className = "merge-commit-files-list";
  list.hidden = true;
  if (label !== undefined) el.append(toggle);
  el.append(list);

  let read = false;
  const open = async (): Promise<void> => {
    list.hidden = !list.hidden;
    if (list.hidden || read) return;
    read = true;
    list.replaceChildren(line("Loading files…"));
    await guardMalformed(ctx, "feed.merge-commit-files", readInto());
  };
  onOwnClick(toggle, open);

  const readInto = async (): Promise<void> => {
    const response = await reportedUnary(
      ctx,
      READ_COMMIT_FILES_REQUEST,
      "ReadMergeCommitFiles",
      (client) => client.readMergeCommitFiles(create(ReadMergeCommitFilesRequestSchema, { workspace: ctx.workspace, sha })),
      ReadMergeCommitFilesResponseSchema,
    );
    if (response === undefined) return unread();
    const result = requireCase(response.result, "ReadMergeCommitFilesResponse.result");
    if (result.case === "success") {
      const paths = result.value.paths;
      list.replaceChildren(...(paths.length === 0 ? [line(COMMIT_EMPTY)] : paths.map(line)));
      return;
    }
    if (result.value.cause.case === "unknownCommit") {
      list.replaceChildren(line(COMMIT_PRUNED));
      return;
    }
    const said = refusalOf(result.value.cause, {}, "ReadMergeCommitFilesError.cause");
    log.error("the daemon refused to {what}: {text}", {
      operation: "feed.merge-commit-files-refused",
      context: { sha, arm: said.arm },
    }, { what: READ_COMMIT_FILES_REQUEST, text: said.text });
    ctx.failures.report(controlPlaneFailed(READ_COMMIT_FILES_REQUEST, said.text));
    unread();
  };

  /** Nothing was read: the next opening asks again. */
  const unread = (): void => {
    read = false;
    list.hidden = true;
    list.replaceChildren();
  };

  if (label === undefined) void open();
  return el;
}

function line(text: string): HTMLElement {
  const el = document.createElement("div");
  el.className = "merge-commit-file";
  el.textContent = text;
  return el;
}
