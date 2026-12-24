/**
 * engine/skill-reload.ts — the vendor's skills, loaded again in place.
 *
 * THE VENDOR LOADS ITS SKILLS AT ITS START AND WHEN ASKED (`reload_skills`).
 * Measured 2026-12-24 with claude-agent-sdk 0.3.354 against a local server:
 * after a skill was added, one rewritten and one removed, the running process
 * answered the reload in 7 to 99ms, idle or midway through a turn. The catalog,
 * the descriptions and the bodies were then current, and a skill the session
 * switched off stayed off. The next request kept the tools, the system prompt
 * and every earlier message as they were, and named only the skills that are
 * new or changed at its end, so the prompt cache survives it.
 *
 * So a change on disk costs one control call. It used to cost a new shim and a
 * new vendor process: 123 of them in one day, 48 for one file (2026-12-24).
 *
 * A BURST IS ONE RELOAD. A merge or an install writes many files, and each
 * write is an event. The first change waits {@link SETTLE_MS} for the rest, and
 * a change seen after that starts another wait, so the last state on disk is
 * always the one loaded last. Reloads run one at a time.
 *
 * A CHANGE IS OWED UNTIL IT IS LOADED: one seen while no started query stands
 * waits for {@link SkillReload.opened}, and one a detaching shim had not loaded
 * goes to the next shim with the vendor process that still owes it.
 *
 * A RELOAD THAT FAILS IS RECORDED AT ERROR AND TOLD TO THE SESSION (`refused`):
 * the vendor runs on skills that are not the ones on disk, and only a new
 * process is sure to load them.
 */
import { bindLog } from "../log.js";
import { SerialProbe } from "./serial-probe.js";

const LOGGER = bindLog("shim.engine.skill-reload", { component: "shim-skill-reload", operation: "shim.engine.skill_reload" });

/** How long the first change of a burst waits for the rest of it. */
export const SETTLE_MS = 250;

/** What asking the vendor for its skills again came to. */
export type SkillReloadOutcome =
  /** The vendor loaded what is on disk, and lists this many skills. */
  | { readonly kind: "reloaded"; readonly skills: number }
  /** No started query stands to ask; the next one to open is asked. */
  | { readonly kind: "no_query" }
  /** The session closed the query it asked: whatever it opens next loads the skills itself. */
  | { readonly kind: "closed" }
  | { readonly kind: "refused"; readonly cause: string };

export interface SkillReloadDeps {
  /** Run FN once after MS; answers the cancel. */
  readonly after: (ms: number, fn: () => void) => () => void;
  /** Ask the running vendor to load its skills again. Never rejects. */
  readonly reload: () => Promise<SkillReloadOutcome>;
  /** The vendor could not load the skills whose change PATHS names. */
  readonly refused: (paths: readonly string[]) => void;
}

/** The reloads one session owes its vendor. */
export class SkillReload {
  /** Every path whose change the vendor has not been asked to load yet. */
  private readonly owed = new Set<string>();
  /** The paths the call in flight is to load, still owed until it answers. */
  private asked: readonly string[] = [];
  /** Cancels the wait for the rest of a burst; undefined while none runs. */
  private settling: (() => void) | undefined;
  private abandoned = false;
  private readonly reloads = new SerialProbe(() => this.reloadOwed());

  constructor(private readonly deps: SkillReloadDeps) {}

  /** A change on a skills directory the vendor loads from. */
  noteChange(changed: string): void {
    if (this.abandoned) return;
    LOGGER.debug({ changed, owed: this.owed.size }, "the vendor's skills changed on disk; it is owed a reload");
    this.owed.add(changed);
    this.settle();
  }

  /** A started query stands: load what changed while none did. */
  opened(): void {
    if (this.owed.size > 0) this.settle();
  }

  /** What the vendor still has to load, for the shim that takes it over. */
  carry(): readonly string[] {
    return [...new Set([...this.asked, ...this.owed])];
  }

  /** Take over what {@link carry} answered in the shim before this one. */
  adopt(carried: readonly string[]): void {
    for (const at of carried) this.owed.add(at);
  }

  /** Ask for nothing more, for the teardown. */
  abandon(): void {
    this.abandoned = true;
    this.settling?.();
    this.settling = undefined;
  }

  private settle(): void {
    if (this.abandoned || this.settling !== undefined) return;
    this.settling = this.deps.after(SETTLE_MS, () => {
      this.settling = undefined;
      void this.reloads.run();
    });
  }

  private async reloadOwed(): Promise<void> {
    if (this.abandoned || this.owed.size === 0) return;
    // A CHANGE SEEN DURING THE CALL is one the vendor may have read past, so it
    // is owed a call of its own.
    const asked = [...this.owed];
    this.asked = asked;
    this.owed.clear();
    const startedAt = performance.now();
    const outcome = await this.deps.reload();
    this.asked = [];
    const context = { changed: asked, reload_ms: Math.round(performance.now() - startedAt) };
    switch (outcome.kind) {
      case "reloaded":
        LOGGER.info({ ...context, skills: outcome.skills }, "the vendor loaded its skills again; the running session has the ones on disk");
        return;
      case "no_query":
        for (const at of asked) this.owed.add(at);
        LOGGER.debug(context, "no started query stands to load the changed skills; the next one to open is asked");
        return;
      case "closed":
        LOGGER.info(context, "the session closed the query it asked to load its skills again; the next one loads them at its start");
        return;
      case "refused":
        LOGGER.error({ ...context, cause: outcome.cause }, "the vendor could not load its skills again; it runs on skills that are not the ones on disk");
        this.deps.refused(asked);
        return;
    }
  }
}
