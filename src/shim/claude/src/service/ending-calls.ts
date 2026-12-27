/**
 * service/ending-calls.ts — which connections the exit still waits on.
 *
 * The process ends only after the daemon has hung up the connection the
 * session's last call came in on ({@link ShimServer.hungUp}). A CALL THE SHIM
 * REFUSED IS NOT THAT CALL: whoever made it goes on using the shim, or hands it
 * over and keeps the connection, and owes no hang-up. A shim that waited for
 * every connection that ever carried one was held by a daemon it had refused
 * hours earlier, until its next owner killed it after 30s (2026-12-24T00:53).
 *
 * So each call is tracked by itself, from its handler's start, and leaves the set the
 * moment it is answered without ending this shim.
 */
import { createContextKey } from "@connectrpc/connect";
import type { Socket } from "node:net";

/** The rpcs whose own answer the process may end after. */
const ENDING_RPCS = ["KillSession", "DetachSession", "StartSession"] as const;
export type EndingRpc = (typeof ENDING_RPCS)[number];

/** The rpc this request path names, when the process may end after answering it. */
export function endingRpc(url: string): EndingRpc | undefined {
  const name = url.split("/").pop() ?? "";
  return ENDING_RPCS.find((rpc) => rpc === name);
}

/** One call that may end this shim, as its handler sees it. */
export interface EndingCall {
  /** The call was answered and this shim serves on: its caller owes no hang-up. */
  servesOn(): void;
}

/**
 * How a handler starts tracking its own call. THE HANDLER STARTS IT, never the
 * request's arrival: a request that fails before its handler runs has nobody to
 * say the shim serves on. Unset for every other rpc, and under a transport with
 * no connection to hang up.
 */
export const TRACK_ENDING_CALL = createContextKey<(() => EndingCall) | undefined>(undefined, {
  description: "tracks the call that may end this shim",
});

/** One tracked call: the promise that it no longer holds the exit. */
interface TrackedCall {
  readonly settled: Promise<void>;
}

/** Every call that may end this shim and was not answered with the shim serving on. */
export class EndingCalls {
  private readonly calls = new Map<EndingRpc, Set<TrackedCall>>(ENDING_RPCS.map((rpc) => [rpc, new Set()]));

  /** Track one RPC that came in on SOCKET. */
  track(rpc: EndingRpc, socket: Socket): EndingCall {
    const calls = this.of(rpc);
    let settle = (): void => {};
    const call: TrackedCall = {
      settled: new Promise<void>((resolve) => {
        settle = resolve;
      }),
    };
    calls.add(call);
    if (socket.destroyed) settle();
    else socket.once("close", settle);
    return {
      servesOn: () => {
        socket.removeListener("close", settle);
        calls.delete(call);
        settle();
      },
    };
  }

  /** How many RPC calls the exit would wait on now. */
  count(rpc: EndingRpc): number {
    return this.of(rpc).size;
  }

  /** Resolve once every RPC tracked now has had its connection closed, or was answered with the shim serving on. */
  async settled(rpc: EndingRpc): Promise<void> {
    await Promise.all([...this.of(rpc)].map((call) => call.settled));
  }

  private of(rpc: EndingRpc): Set<TrackedCall> {
    const calls = this.calls.get(rpc);
    if (calls === undefined) throw new Error(`shim: ${rpc} is not an rpc the process ends after`);
    return calls;
  }
}
