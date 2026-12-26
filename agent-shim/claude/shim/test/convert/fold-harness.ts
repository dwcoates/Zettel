/**
 * test/convert/fold-harness.ts — a context to fold against. The corpus the
 * goldens fold is corpus.ts's.
 */
import { create } from "@bufbuild/protobuf";
import { conversationv1 } from "../../src/proto.js";
import type { FoldContext, LastChange, LiveTask, PendingAsk } from "../../src/convert/fold-context.js";
import type { PersistEntry } from "../../src/store/persistence.js";

/** The main agent every golden folds against. */
export const MAIN_AGENT = create(conversationv1.AgentIdSchema, { value: "main-agent" });

/** What a test wants to vary about the engine's knowledge. */
export interface ContextOverrides {
  readonly keepalive?: boolean;
  /** Whether the daemon places fragments. Defaults to yes. */
  readonly placesFragments?: boolean;
  /** The open turn; `null` folds with no turn open. Defaults to `turn-1`. */
  readonly turnId?: string | null;
  readonly nowMs?: number;
  readonly pendingAsk?: (toolUseId: string) => PendingAsk | undefined;
  /** Calls the shim denied, so their tool_result settles nothing. */
  readonly deniedCall?: (toolUseId: string) => boolean;
  readonly liveTask?: (taskId: string) => LiveTask | undefined;
  readonly subagentFor?: (toolUseId: string) => conversationv1.AgentId | undefined;
  readonly mcpServerNames?: readonly string[];
  readonly lastChange?: LastChange;
  readonly reportFault?: (kind: "converter_defect", detail: string) => void;
  /** The account config-dir the diagnostic api-failure record names. */
  readonly claudeConfigDir?: string;
  /** The model the diagnostic api-failure record names. */
  readonly model?: string;
  /** HOW the held stop was commanded, as the engine hands it to the fold. */
  readonly stopCommand?: conversationv1.AgentInterruptedByUser;
  /** A compaction that failed during the turn the folded result ends. */
  readonly compactionFailure?: { readonly error: string; readonly stopped: boolean };
}

/** A fold context with the engine's knowledge stubbed to nothing by default. */
export function foldContext(overrides: ContextOverrides = {}): FoldContext {
  return {
    mainAgentId: MAIN_AGENT,
    ...(overrides.turnId === null
      ? {}
      : { turnId: create(conversationv1.TurnIdSchema, { value: overrides.turnId ?? "turn-1" }) }),
    keepalive: overrides.keepalive ?? false,
    placesFragments: overrides.placesFragments ?? true,
    nowMs: () => overrides.nowMs ?? 1_000,
    pendingAsk: overrides.pendingAsk ?? (() => undefined),
    deniedCall: overrides.deniedCall ?? (() => false),
    liveTask: overrides.liveTask ?? (() => undefined),
    subagentFor: overrides.subagentFor ?? (() => undefined),
    mcpServerNames: () => overrides.mcpServerNames ?? [],
    lastChange: overrides.lastChange,
    ...(overrides.reportFault === undefined ? {} : { reportFault: overrides.reportFault }),
    ...(overrides.claudeConfigDir === undefined ? {} : { claudeConfigDir: overrides.claudeConfigDir }),
    ...(overrides.model === undefined ? {} : { model: overrides.model }),
    ...(overrides.stopCommand === undefined ? {} : { stopCommand: overrides.stopCommand }),
    ...(overrides.compactionFailure === undefined ? {} : { compactionFailure: overrides.compactionFailure }),
  };
}

/** The activity a row carries, when it carries one. */
export function activityOf(entry: PersistEntry | undefined): conversationv1.AgentActivity | undefined {
  if (entry?.item.kind !== "frame") return undefined;
  const result = entry.item.frame.result;
  if (result.case !== "update") return undefined;
  const update = result.value.update;
  return update.case === "activity" ? update.value : undefined;
}

/** The unserved item a row carries, when it carries one. */
export function residueOf(entry: PersistEntry | undefined) {
  return entry?.item.kind === "residue" ? entry.item.residue : undefined;
}
