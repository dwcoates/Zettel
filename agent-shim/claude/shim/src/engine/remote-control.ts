/**
 * engine/remote-control.ts — the session's Remote Control bridge, held.
 *
 * THE BRIDGE IS THE VENDOR'S. `Query.enableRemoteControl` asks the CLI to
 * connect the session to claude.ai itself (the `remote_control` control
 * request, sdk/types.ts `RemoteControlOptionsLike`), so the session keeps
 * running here and claude.ai, or its mobile app, attaches to it. This module
 * holds what the daemon asked for (shim.v1.SetSessionRemoteControl) and puts
 * it in force.
 *
 * A STARTING SESSION IS TOLD ITS BRIDGE IN ITS START
 * (shim.v1.StartSessionRequest.remote_control): it is {@link RemoteControl.state
 * stated} before any vendor process exists and put up once the session is up,
 * so nothing is owed to the daemon that asked for the start, which may have
 * handed the workspace over by then.
 *
 * THE SETTING OUTLIVES THE VENDOR PROCESS, NOT THE SHIM. The held state is put
 * in force on the live query when it is asked for ({@link RemoteControl.set}),
 * and again on every vendor process the session opens afterwards
 * ({@link RemoteControl.reapply}: a keep-alive rewind, a rollback's restart, a
 * plain resume after a refused cut).
 *
 * THE SAME claude.ai SESSION ACROSS PROCESSES. Every bridge is asked for with
 * `keepSessionOnExit`, so the claude.ai session stays listed when its process
 * ends, and every later bridge re-binds the LATEST bridge session id the
 * vendor answered (`reattachSessionId`): the one the daemon handed in, until
 * the vendor names another.
 *
 * ONLY AN ACCEPTED REQUEST IS HELD. A request the vendor refused leaves the
 * state that was in force before it, so a refused ON is not retried on every
 * later process, and a refused OFF leaves the bridge the vendor still runs
 * stated as on. A stated bridge is owed until the vendor takes it or the
 * engine gives it up ({@link RemoteControl.abandonStated}), which it does for
 * every refusal but the network's.
 *
 * EVERY BRIDGE IN FORCE IS ANNOUNCED (`bridged`), and its end withdrawn: the
 * daemon keeps the claude.ai session it names.
 *
 * EVERY VENDOR CALL IS BOUNDED ({@link REMOTE_CONTROL_BOUND_MS}), so one the
 * vendor never answers cannot hold the calls behind it.
 *
 * ONE CALL AT A TIME. Every call to the vendor runs behind the one before it,
 * so an ON and an OFF sent close together reach the vendor in the order they
 * were made, and a reapply always reads the state the call ahead of it left.
 *
 * CONSTANT SIZE: one bridge in force and one owed.
 */
import { bindLog } from "../log.js";
import type { QueryLike, RemoteControlAnswerLike } from "../sdk/types.js";
import { withinBound } from "./bound.js";

const LOGGER = bindLog("shim.engine.remote-control", { component: "shim-engine-remote-control", operation: "shim.engine.remote-control" });

/**
 * The bound on one vendor call. It covers the vendor connecting its bridge to
 * claude.ai, for which no measurement of a healthy connect exists yet: every
 * answer records its took_ms, so the bound is re-sized from those records. The
 * daemon's own bound on the rpc is the same window (workspace.RemoteControlBound).
 */
export const REMOTE_CONTROL_BOUND_MS = 30_000;

/** What the daemon asked for (shim.v1.SetSessionRemoteControlRequest). */
export interface RemoteControlRequest {
  readonly enabled: boolean;
  /** The name claude.ai lists the session under; meaningful only when `enabled`. */
  readonly name: string;
  /** A previous shim's bridge session to re-bind; meaningful only when `enabled`. */
  readonly reattachBridgeSessionId?: string;
}

/** How one call to the vendor ended. */
export type RemoteControlOutcome =
  | { readonly kind: "on"; readonly bridgeSessionId: string }
  | { readonly kind: "off" }
  | { readonly kind: "refused"; readonly detail: string };

/**
 * The bridge session id a `remote_control` answer states, or absence when it
 * states none. The answer is undeclared (sdk/types.ts
 * `RemoteControlAnswerLike`), so the field is read as what it is: unknown.
 */
export function bridgeSessionIdOf(answer: RemoteControlAnswerLike | undefined): string | undefined {
  const id = answer?.bridge_session_id;
  return typeof id === "string" && id !== "" ? id : undefined;
}

/** The bridge state this session holds, and the one path to the vendor's bridge. */
export class RemoteControl {
  /** The bridge in force: its name and the latest bridge session id. Absent when off. */
  private held: { readonly name: string; readonly bridgeSessionId: string } | undefined;
  /** The bridge a start stated that the vendor has not taken yet. */
  private stated: { readonly name: string; readonly reattach?: string } | undefined;
  /** The last call to the vendor, which the next one runs behind. Never rejects. */
  private chain: Promise<unknown> = Promise.resolve();

  /**
   * `bridged` hears every bridge put in force, by its claude.ai session, and
   * its end as absence.
   */
  constructor(
    private readonly bridged: (bridgeSessionId: string | undefined) => void = () => undefined,
    private readonly nowMs: () => number = () => Date.now(),
  ) {}

  /** Whether a new vendor process is owed a bridge: one in force, or one stated. */
  get owed(): boolean {
    return this.held !== undefined || this.stated !== undefined;
  }

  /** Record the bridge a session not yet up is to have; the vendor is asked nothing. */
  state(request: RemoteControlRequest): void {
    this.held = undefined;
    this.stated = request.enabled
      ? {
          name: request.name,
          ...(request.reattachBridgeSessionId === undefined ? {} : { reattach: request.reattachBridgeSessionId }),
        }
      : undefined;
  }

  /** Give up a stated bridge the vendor refused, so no later process asks for it. */
  abandonStated(): void {
    this.stated = undefined;
  }

  /** Whether the bridge is on: a request to turn it on was the last the vendor accepted. */
  get enabled(): boolean {
    return this.held !== undefined;
  }

  /** The latest bridge session id the vendor answered, while the bridge is on. */
  get bridgeSessionId(): string | undefined {
    return this.held?.bridgeSessionId;
  }

  /**
   * Put the requested state in force on `query`, the live one, and hold it.
   *
   * An ON re-binds the request's reattach id, else the bridge session this
   * session already holds, else none (the vendor creates one).
   */
  set(query: QueryLike, request: RemoteControlRequest): Promise<RemoteControlOutcome> {
    return this.serially(async () => {
      if (!request.enabled) return this.turnOff(query);
      const reattach = request.reattachBridgeSessionId ?? this.held?.bridgeSessionId ?? this.stated?.reattach;
      return this.turnOn(query, request.name, reattach, "SetSessionRemoteControl");
    });
  }

  /**
   * A new vendor process came up: put the held bridge in force on it,
   * re-binding the latest bridge session, or the stated one the vendor has not
   * taken yet. Answers absence when the bridge is
   * off (nothing is asked of the vendor), and when `live()` says the query was
   * let go before its turn came.
   */
  reapply(query: QueryLike, why: string, live: () => boolean): Promise<RemoteControlOutcome | undefined> {
    return this.serially(async () => {
      const owed = this.held === undefined ? this.stated : { name: this.held.name, reattach: this.held.bridgeSessionId };
      if (owed === undefined) return undefined;
      if (!live()) {
        LOGGER.debug({ why }, "the query a bridge was owed to was let go first; the next query is owed it instead");
        return undefined;
      }
      return this.turnOn(query, owed.name, owed.reattach, why);
    });
  }

  private async turnOn(
    query: QueryLike,
    name: string,
    reattach: string | undefined,
    why: string,
  ): Promise<RemoteControlOutcome> {
    let answer: RemoteControlAnswerLike;
    const askedMs = this.nowMs();
    try {
      answer = await withinBound(
        query.enableRemoteControl(true, name, {
          keepSessionOnExit: true,
          ...(reattach === undefined ? {} : { reattachSessionId: reattach }),
        }),
        REMOTE_CONTROL_BOUND_MS,
        "enableRemoteControl",
      );
    } catch (err) {
      const detail = err instanceof Error ? err.message : String(err);
      LOGGER.info(
        { why, name, reattach_bridge_session_id: reattach ?? "", cause: detail, took_ms: this.nowMs() - askedMs },
        "the vendor refused to turn Remote Control on; the bridge state in force is unchanged",
      );
      return { kind: "refused", detail };
    }
    const bridgeSessionId = bridgeSessionIdOf(answer);
    if (bridgeSessionId === undefined) {
      // NOTHING TO HAND BACK, so nothing is held: the daemon keeps the id to
      // re-bind the same claude.ai session, and a bridge without one cannot be
      // found again.
      const detail = "the vendor turned Remote Control on but answered no bridge session id";
      LOGGER.error({ why, name, answer: JSON.stringify(answer), detail }, "the vendor's Remote Control answer named no bridge session");
      return { kind: "refused", detail };
    }
    this.held = { name, bridgeSessionId };
    this.stated = undefined;
    this.bridged(bridgeSessionId);
    LOGGER.info(
      {
        why,
        name,
        bridge_session_id: bridgeSessionId,
        reattached: reattach === bridgeSessionId,
        took_ms: this.nowMs() - askedMs,
        reattach_bridge_session_id: reattach ?? "",
        session_url: typeof answer.session_url === "string" ? answer.session_url : "",
        environment_id: typeof answer.environment_id === "string" ? answer.environment_id : "",
      },
      "Remote Control is on: claude.ai can reach this session",
    );
    return { kind: "on", bridgeSessionId };
  }

  private async turnOff(query: QueryLike): Promise<RemoteControlOutcome> {
    try {
      await withinBound(query.enableRemoteControl(false), REMOTE_CONTROL_BOUND_MS, "enableRemoteControl");
    } catch (err) {
      const detail = err instanceof Error ? err.message : String(err);
      LOGGER.info(
        { cause: detail, was_on: this.held !== undefined },
        "the vendor refused to turn Remote Control off; the bridge state in force is unchanged",
      );
      return { kind: "refused", detail };
    }
    const was = this.held;
    this.held = undefined;
    this.stated = undefined;
    this.bridged(undefined);
    LOGGER.info(
      { was_on: was !== undefined, bridge_session_id: was?.bridgeSessionId ?? "" },
      "Remote Control is off: claude.ai can no longer reach this session",
    );
    return { kind: "off" };
  }

  /** Run `call` behind every call made before it; a call's failure never blocks the next. */
  private serially<T>(call: () => Promise<T>): Promise<T> {
    const next = this.chain.then(call);
    this.chain = next.catch(() => undefined);
    return next;
  }

  /** The state a detaching shim hands over (engine/carry.ts). */
  carry() {
    return { held: this.held, stated: this.stated };
  }

  /** Take over the state {@link carry} answered in the shim before this one. */
  adopt(carried: ReturnType<RemoteControl["carry"]>): void {
    ({ held: this.held, stated: this.stated } = carried);
    // THIS SHIM ANNOUNCES IT TOO: its stream has stated nothing yet.
    if (this.held !== undefined) this.bridged(this.held.bridgeSessionId);
  }
}
