/**
 * workspace-mentions — A WORKSPACE'S NAME IN A RESPONSE'S OR A PROMPT'S TEXT IS
 * A LINK that switches to that workspace (owner requests, 2026-11-01 and
 * 2026-11-19).
 *
 * THE DAEMON DECIDES WHICH NAMES ARE LINKS. The page subscribes to its
 * mention targets (`WatchWorkspaceMentions`, frontend.v1.WorkspaceMentionTargets),
 * the very set the daemon serves this workspace's composer as the names it
 * completes, so a name the composer completes is always a link here. It holds
 * the workspaces that are not finished and those finished within the daemon's
 * recent window. The page never decides on its own that a word names a
 * workspace; it only finds the served names in what it drew.
 *
 * A MENTION IS A WHOLE OCCURRENCE of a served name anywhere in a mention
 * scope's text (`MENTION_TEXT_CLASS`: a response's prose, a prompt's text
 * block, an agent prompt's peer name): a code span whose whole text is the
 * name (agents write a workspace's name as inline code, and the span's code
 * markers are stripped when it is linked), or the name in plain text with no
 * name character (`NAME_CHAR`) on either side, so `alpha` never links inside
 * `alpha-beta`. Text already inside a link, a code span that is more than the
 * name, a code block, and a tree's rails and labels are never searched.
 *
 * LINKED ON EVERY PAINT, AND ON A PUSH WHERE IT CHANGES A LINK. A scope is
 * linked on each paint (`linkWorkspaceMentionsInText`, a slot mark, so a
 * repaint keeps the links), and a push draws again the drawn scopes it can
 * change, so a workspace opened after a response was written gains its links
 * and a finished one loses them. Every creation, rename and finish of any
 * workspace pushes to every page, so what a push costs is kept to what it
 * changes (`applyMentionTargets`):
 *
 *   - a CHANGED NAME is one served now and not before, or before and not now,
 *     or for another workspace. A scope's links are decided by the names that
 *     wholly occur in it, so one no changed name occurs in draws exactly as it
 *     did, and is left alone. That covers a longer name taking a shorter one's
 *     link and giving it back, since the longer one occurs there itself;
 *   - a push that changes only standings changes no name, and touches nothing:
 *     the click reads the standing from the targets.
 *
 * THE FIRST ROWS ARE DRAWN WITH THEIR LINKS. The feed's first open carries the
 * targets as they stand (`OpenFeedSuccess.mentions`), and the page takes them
 * before it places a row (`takeOpeningMentionTargets`), so the stream's first
 * push, the same set, changes nothing. Drawn without them, a page drew most of
 * its first texts twice: 74 ms of a page's first minute (2026-12-26, 107
 * pages), and a line that reflowed as its links came.
 *
 * A PAGE THE HOST DOES NOT SHOW HOLDS THE NEWEST TARGETS (newest-while-unshown.ts)
 * and takes them when it is shown or a moment later. Until then every paint
 * links with the targets it has, so a drawn mention still names one of them.
 *
 * A SLOT IS DRAWN AGAIN BY ITS PAINTER, never re-linked in place. A mention
 * drawn in place of a code span draws wider than the code did, so a slot
 * measures its tree's pieces linked (bubble/body.ts `measureSlotPiecesMarked`)
 * and its lines are fitted again to the mentions a push gained or lost; and a
 * code span whose workspace is a target no more is drawn as code again.
 *
 * THE CLICK IS A WORKSPACE SWITCH, through the feed's one jump
 * (feed/merge/jump.ts), delegated from the feed's scroll zone so a mention
 * drawn after the install is handled too. The target's standing, as the
 * daemon served it, picks the jump: an open workspace is selected
 * (`SelectInEditor`), and a recently finished one is reopened (`OpenWorkspace`)
 * and then selected, as the sidebar's finished entries are. A mention looks the
 * same either way. A mention is an anchor
 * with NO href, so neither the prose link router nor the navigation guard
 * (link.ts) ever takes its click.
 */
import { create } from "@bufbuild/protobuf";
import {
  WatchWorkspaceMentionsResponseSchema,
  type WatchWorkspaceMentionsResponse,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_watch_workspace_mentions_pb";
import type { WorkspaceMentionTarget, WorkspaceMentionTargets } from "../../../../proto/gen/ts/frontend/v1/workspace_mention_pb";
import { WorkspaceRefSchema, type WorkspaceRef } from "../../../../proto/gen/ts/workspace/v1/workspace_pb";
import { childrenMatching } from "../dom.js";
import { errorCause } from "../error-cause.js";
import { frameUndrawable } from "../failure/sink.js";
import { createLogger } from "../log.js";
import { claimsClick } from "../link.js";
import { newestWhileUnshown } from "../newest-while-unshown.js";
import { pagePresence, type Presence } from "../presence.js";
import { pageTimers, type Timers } from "../timers.js";
import type { AppContext } from "../rpc/context.js";
import { guardMalformed } from "../rpc/guard.js";
import { MalformedView } from "../rpc/malformed.js";
import { requireCase, requireMessage, unreachableArm } from "../rpc/strict.js";
import { watchStream, type StreamHandle } from "../rpc/streams.js";
import { TREE_LABEL_CLASS, TREE_LABEL_PAD_CLASS, TREE_RAILS_CLASS } from "../metaprompt-tree.js";
import { isMarkdownSlot, isRevealingSlot, markdownSlot, measureSlotPiecesMarked, repaintSlot, type SlotMark } from "../bubble/body.js";
import { wholeTextOf } from "../bubble/text-reveal.js";
import type { ParsedProse } from "../../../../proto/gen/ts/frontend/v1/prose_pb";
import { nameScanner, nameTest, type NameScanner, type NameTest } from "./mention-names.js";
import { jumpForStanding, type JumpSite } from "./merge/jump.js";

const log = createLogger("webapp.feed.workspace-mentions");

/** The class every mention wears. */
export const WORKSPACE_MENTION_CLASS = "workspace-mention";

/**
 * The class of a MENTION SCOPE, a text slot searched whole: a response's
 * prose, a prompt bubble's text block, an agent prompt's peer name. A tree
 * drawn inside one keeps its rails and labels unsearched.
 */
export const MENTION_TEXT_CLASS = "mention-text";

/** The attribute naming the `WorkspaceRef.id` a mention switches to. */
export const WORKSPACE_MENTION_ATTRIBUTE = "data-workspace-mention";

/** Where a mention's jump is recorded and its refusal drawn. */
const MENTION_JUMP: JumpSite = {
  describe: "a workspace mention",
  operation: "feed.workspace-mention",
  refusalClass: "workspace-mention-refusal",
};

/** Whether a served target is open or recently finished, the arm the daemon set. */
type Standing = NonNullable<WorkspaceMentionTarget["standing"]["case"]>;

/** One served target: the workspace a click reaches and how. */
interface Target {
  readonly workspace: WorkspaceRef;
  readonly standing: Standing;
}

/** The served targets, by name and by workspace id. */
interface Targets {
  readonly byName: ReadonlyMap<string, WorkspaceRef>;
  readonly byId: ReadonlyMap<string, Target>;
  /** Finds every name in plain text, a longer name winning over a shorter. */
  readonly scan: NameScanner;
}

const NO_TARGETS: Targets = { byName: new Map(), byId: new Map(), scan: nameScanner([]) };

/** This page's targets: none until the feed's open or the stream brings some. */
let current: Targets = NO_TARGETS;

/**
 * The names whose change a scope may not draw yet, because drawing it threw:
 * the next targets change them again, whatever they serve, so a scope is never
 * left drawing a link its targets lost.
 */
let owed: readonly string[] = [];

/**
 * The served TARGETS, read to the page's lookup. A target with no name, no
 * workspace or no standing, or a name served twice, is malformed: the daemon
 * serves distinct names only, each with its standing.
 */
export function readMentionTargets(targets: WorkspaceMentionTargets): Targets {
  const byName = new Map<string, WorkspaceRef>();
  const byId = new Map<string, Target>();
  targets.targets.forEach((target, i) => {
    const path = `WorkspaceMentionTargets.targets[${i}]`;
    const name = requireMessage(target.name, `${path}.name`).text;
    const workspace = requireMessage(target.workspace, `${path}.workspace`);
    const standing = requireCase(target.standing, `${path}.standing`).case;
    if (name === "") throw new MalformedView(`${path}.name.text`, "a mention target names nothing");
    if (workspace.id === "") throw new MalformedView(`${path}.workspace.id`, "a mention target names no workspace");
    if (byName.has(name)) throw new MalformedView(`${path}.name.text`, `the name ${JSON.stringify(name)} is served twice`);
    byName.set(name, workspace);
    byId.set(workspace.id, { workspace, standing });
  });
  return { byName, byId, scan: nameScanner(byName.keys()) };
}

/** The names whose link differs between BEFORE and AFTER: served by one alone, or for another workspace. */
function changedNames(before: Targets, after: Targets): string[] {
  const names = new Set([...before.byName.keys(), ...after.byName.keys()]);
  return [...names].filter((name) => before.byName.get(name)?.id !== after.byName.get(name)?.id);
}

/** A mention of WORKSPACE holding NODES, as every mention is drawn. */
function mentionAnchor(doc: Document, workspace: WorkspaceRef, name: string, nodes: Node[]): HTMLAnchorElement {
  const anchor = doc.createElement("a");
  anchor.className = WORKSPACE_MENTION_CLASS;
  anchor.setAttribute(WORKSPACE_MENTION_ATTRIBUTE, workspace.id);
  anchor.title = `switch to ${name}`;
  anchor.append(...nodes);
  return anchor;
}

/** Whether NODE sits where a mention is never searched for, below SCOPE. */
function unsearched(node: Node, scope: Element): boolean {
  for (let at = node.parentElement; at !== null && at !== scope; at = at.parentElement) {
    if (at.tagName === "A" || at.tagName === "CODE" || at.tagName === "PRE") return true;
    if (drawsStructure(at)) return true;
  }
  return false;
}

/** Whether EL draws a tree's own structure, its rails or a label, rather than text. */
function drawsStructure(el: Element): boolean {
  return [TREE_RAILS_CLASS, TREE_LABEL_CLASS, TREE_LABEL_PAD_CLASS].some((name) => el.classList.contains(name));
}

/** Every mention drawn in SCOPE, in order. */
function mentionsIn(scope: Element): Element[] {
  return [...scope.getElementsByClassName(WORKSPACE_MENTION_CLASS)];
}

/** Take every mention in SCOPE back to the text it wrapped. */
function unlinkScope(scope: Element): void {
  const mentions = mentionsIn(scope);
  for (const mention of mentions) {
    for (const refusal of childrenMatching(mention, `.${MENTION_JUMP.refusalClass}`)) refusal.remove();
    mention.replaceWith(...mention.childNodes);
  }
  // The text a plain-text mention split is joined back into one node.
  if (mentions.length > 0) scope.normalize();
}

/** Every text node under ROOT, in document order. */
function textsIn(root: Element): Text[] {
  const texts: Text[] = [];
  const walker = root.ownerDocument.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) texts.push(node as Text);
  return texts;
}

/** The workspace NAME names among TARGETS, which their scanner found it in. */
function workspaceNamed(targets: Targets, name: string): WorkspaceRef {
  const workspace = targets.byName.get(name);
  if (workspace === undefined) throw new Error(`linkScope: the scanner found ${JSON.stringify(name)}, which is no target`);
  return workspace;
}

/** Link every mention of TARGETS in SCOPE; answers how many were linked. */
function linkScope(scope: Element, targets: Targets): number {
  if (targets.byName.size === 0) return 0;
  const doc = scope.ownerDocument;
  let linked = 0;
  for (const code of [...scope.getElementsByTagName("code")]) {
    const name = code.textContent ?? "";
    const workspace = targets.byName.get(name);
    if (workspace === undefined || unsearched(code, scope)) continue;
    // The code markers are stripped: the mention is plain purple text, as in a prompt.
    code.replaceWith(mentionAnchor(doc, workspace, name, [doc.createTextNode(name)]));
    linked++;
  }
  for (const text of textsIn(scope)) {
    const value = text.data;
    const matches = targets.scan(value);
    if (matches.length === 0 || unsearched(text, scope)) continue;
    const parts: Node[] = [];
    let from = 0;
    for (const { index, name } of matches) {
      if (index > from) parts.push(doc.createTextNode(value.slice(from, index)));
      parts.push(mentionAnchor(doc, workspaceNamed(targets, name), name, [doc.createTextNode(name)]));
      from = index + name.length;
    }
    linked += matches.length;
    if (from < value.length) parts.push(doc.createTextNode(value.slice(from)));
    text.replaceWith(...parts);
  }
  return linked;
}

/**
 * Link every mention in the whole of ROOT, a mention scope's rendered text:
 * the mark a response's prose and a prompt's text block run on every paint.
 * Mentions already drawn are re-linked from scratch.
 */
export function linkWorkspaceMentionsInText(root: Element): void {
  unlinkScope(root);
  linkScope(root, current);
}

/**
 * A MARKDOWN SLOT THAT IS A MENTION SCOPE, of CLASSNAME, painting PROSE: the
 * one way a kind draws prose whose workspace names link. Every paint runs the
 * kind's MARK, when it has one, then links the slot's mentions, and every tree
 * piece is measured linked (`measureSlotPiecesMarked`), so a tree's lines are
 * fitted to the mentions drawn in them.
 */
export function mentionSlot(className: string, prose: ParsedProse, mark?: SlotMark): HTMLElement {
  const slot = markdownSlot(`${className} ${MENTION_TEXT_CLASS}`, prose, (rendered) => {
    mark?.(rendered);
    linkWorkspaceMentionsInText(rendered);
  });
  measureSlotPiecesMarked(slot, linkWorkspaceMentionsInText, () => current);
  return slot;
}

/**
 * Every mention scope (`MENTION_TEXT_CLASS`) drawn under ROOT, in order. A push
 * asks this of the whole feed, so the engine answers it, not a walk of ours.
 */
export function mentionScopesIn(root: Element): Element[] {
  return [...root.getElementsByClassName(MENTION_TEXT_CLASS)];
}

/** What holds no mention of a scope's own: a code block, and a refusal a click drew in one. */
const NOT_SCOPE_TEXT = `pre, .${MENTION_JUMP.refusalClass}`;

/**
 * Whether HOLDS finds a name in SCOPE, whose text is read whole however little
 * of it a type-out has revealed. A code block is never searched for a mention,
 * neither are a tree's rails and labels, and a refusal drawn at a mention is
 * no text of the scope's. It reads no layout.
 */
function scopeHolds(scope: Element, holds: NameTest): boolean {
  const pieces = (): string[] =>
    textsIn(scope)
      .filter((text) => {
        const parent = text.parentElement;
        return parent === null || (parent.closest(NOT_SCOPE_TEXT) === null && !drawsStructure(parent));
      })
      .map(wholeTextOf);
  // The engine's own read of the text says the same wherever nothing is cut or added.
  const asDrawn = !isRevealingSlot(scope) && scope.getElementsByClassName(MENTION_JUMP.refusalClass).length === 0;
  return holds({ whole: () => (asDrawn ? (scope.textContent ?? "") : pieces().join("")), pieces });
}

/** Draw SCOPE's mentions again with TARGETS, the page's; answers how many it draws. */
function drawAgain(scope: Element, targets: Targets): number {
  if (scope instanceof HTMLElement && isMarkdownSlot(scope)) {
    repaintSlot(scope);
    return mentionsIn(scope).length;
  }
  unlinkScope(scope);
  return linkScope(scope, targets);
}

/**
 * Take a push's TARGETS as the page's, and draw again every scope of LIVE, the
 * mention scopes already drawn (`mentionScopesIn`), that a changed name may
 * occur in. What must be drawn is settled over the whole page before any of it
 * is, and by its text alone, so no scope's layout is thrown away to look at
 * the next.
 *
 * A SCOPE THAT CANNOT BE DRAWN keeps no other from being drawn. Its error is
 * thrown once the rest are, and the names stay `owed`, so the stream's next
 * targets, the very same ones after a reopen, draw it again.
 */
export function applyMentionTargets(targets: WorkspaceMentionTargets, live: () => Iterable<Element>): void {
  takeTargets(readMentionTargets(targets), live);
}

/**
 * Take the TARGETS a feed's open carried, unless the page holds a set already:
 * the stream's may be newer than the answer, and it is never sent again. LIVE is
 * what `applyMentionTargets` draws again, which on a first open is nothing.
 */
export function takeOpeningMentionTargets(targets: WorkspaceMentionTargets, live: () => Iterable<Element>): void {
  if (current !== NO_TARGETS) return;
  applyMentionTargets(targets, live);
}

/** `applyMentionTargets`, with the targets read. */
function takeTargets(next: Targets, live: () => Iterable<Element>): void {
  const changed = [...new Set([...changedNames(current, next), ...owed])];
  current = next;
  owed = changed;
  const scopes = changed.length === 0 ? [] : [...live()];
  const holds = nameTest(changed);
  const redrawn = scopes.filter((scope) => scopeHolds(scope, holds));
  let linked = 0;
  const failures: unknown[] = [];
  for (const scope of redrawn) {
    try {
      linked += drawAgain(scope, next);
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} mention scopes could not be drawn: ${failures.map(errorCause).join("; ")}`);
  }
  owed = [];
  log.debug("the page's workspace mention targets changed; the drawn mention scopes they change were drawn again", {
    operation: "feed.workspace-mentions.applied",
    context: { targets: next.byName.size, changed: changed.length, scopes: scopes.length, redrawn: redrawn.length, linked },
  });
}

/** Forget the page's targets (a test's teardown). */
export function resetMentionTargets(): void {
  current = NO_TARGETS;
  owed = [];
}

/**
 * Switch to the workspace a click on a mention names, reopening it first when
 * the daemon served it finished. Delegated from ROOT, in the capture phase so a
 * bubble's own click affordances never see it. A refused or failed open or
 * select is drawn at the mention and recorded once by the jump.
 */
export function installWorkspaceMentionClicks(ctx: AppContext, root: HTMLElement): () => void {
  const onClick = (event: MouseEvent): void => {
    if (!(event.target instanceof Element)) return;
    const mention = event.target.closest<HTMLElement>(`.${WORKSPACE_MENTION_CLASS}`);
    if (mention === null || !root.contains(mention)) return;
    if (!claimsClick(event)) return;
    event.preventDefault();
    event.stopPropagation();
    const id = mention.getAttribute(WORKSPACE_MENTION_ATTRIBUTE) ?? "";
    // A mention is only ever drawn from the current targets, and taking new
    // ones draws again every scope holding a name they change, so a drawn
    // mention always names one.
    const target = current.byId.get(id);
    if (target === undefined) {
      log.error("a drawn workspace mention names no current target", {
        operation: "feed.workspace-mention.stale",
        context: { workspace: id, targets: current.byId.size },
      });
      throw new Error(`a drawn workspace mention names ${JSON.stringify(id)}, which is no current target`);
    }
    const workspace = create(WorkspaceRefSchema, { id: target.workspace.id, dir: target.workspace.dir });
    void guardMalformed(ctx, MENTION_JUMP.operation, jumpForStanding(target.standing, "WorkspaceMentionTarget.standing")(mention, ctx, workspace, MENTION_JUMP));
  };
  root.addEventListener("click", onClick, true);
  return () => root.removeEventListener("click", onClick, true);
}

/**
 * How long a page the host does not show holds new targets before it takes
 * them, so the pushes of one burst (a workspace created, renamed, finished)
 * are taken once and none is left for the moment the page is shown.
 */
export const UNSHOWN_TARGETS_HOLD_MS = 1_000;

/** The stream's rpc, as its records and its cards name it. */
const STREAM_NAME = "WatchWorkspaceMentions";

/** What a page's mention targets wait on while the host does not show it. */
export interface MentionTargetsEnv {
  readonly presence: Pick<Presence, "shown" | "onChange">;
  readonly timers: Timers;
}

/**
 * Watch this page's mention targets, drawing again the scopes of LIVE a push
 * changes. The page's own workspace is the viewer the daemon leaves out.
 * Targets are read when they arrive, so a malformed push is refused at once.
 *
 * Held targets the page could not draw are filed as the stream files a push it
 * could not (rpc/streams.ts), and the stream is reopened, so its next push is
 * drawn inside the stream, whose backoff paces every try after.
 */
export function watchWorkspaceMentions(
  ctx: AppContext,
  live: () => Iterable<Element>,
  env: MentionTargetsEnv = { presence: pagePresence(), timers: pageTimers("mention-targets") },
): StreamHandle {
  const held = newestWhileUnshown<Targets>({
    ...env,
    holdMs: UNSHOWN_TARGETS_HOLD_MS,
    take: (targets) => takeTargets(targets, live),
    failed: (error) => {
      const cause = errorCause(error);
      log.error("the workspace mention targets this page held could not be drawn; drawing the stream afresh", {
        operation: "feed.workspace-mentions.held-undrawable",
        context: { rpc: STREAM_NAME, cause, stack: error instanceof Error ? (error.stack ?? "") : "" },
      });
      ctx.failures.report(frameUndrawable(STREAM_NAME, cause));
      stream.reopen();
    },
  });
  // A page gone quiet has no more targets to take, held ones included.
  const unfollowQuiesce = ctx.onQuiesced(() => held.dispose());
  const stream = watchStream<WatchWorkspaceMentionsResponse>(ctx, {
    name: STREAM_NAME,
    schema: WatchWorkspaceMentionsResponseSchema,
    open: (_client, signal) => ctx.streams.watch("workspaceMentions", { viewer: ctx.workspace }, signal),
    plannedEnding: (res) => res.push.case === "ending",
    onPush: (res) => {
      const push = requireCase(res.push, "WatchWorkspaceMentionsResponse.push");
      switch (push.case) {
        case "targets":
          held.offer(readMentionTargets(push.value));
          return;
        case "ending":
          return;
        default: {
          const other: { case: string } = push;
          return unreachableArm("WatchWorkspaceMentionsResponse.push", other.case);
        }
      }
    },
  });
  return {
    reopen: () => stream.reopen(),
    cancel: () => {
      stream.cancel();
      unfollowQuiesce();
      held.dispose();
    },
  };
}
