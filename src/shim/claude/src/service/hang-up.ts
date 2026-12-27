/**
 * service/hang-up.ts — a write to an HTTP/1.1 client that has hung up fails
 * instead of never answering.
 *
 * When a client hangs up, node ends the server's side of the socket, then
 * destroys it, then emits `close`. A `res.write` anywhere in between never has
 * its callback called: before the destroy node keeps the chunk, and after it
 * node drops the chunk (`_writeRaw`, node:_http_outgoing). connect-node waits on
 * that callback or a drain, and neither comes, so a stream the client left in that window stays
 * suspended at its yield: its `finally` never runs, and whatever it holds, such
 * as a tail of the store, is never let go.
 *
 * An HTTP/2 stream has no such window: its write calls back with the error.
 */
import type { IncomingMessage, RequestListener, ServerResponse } from "node:http";

/** LISTENER, with a write on a socket that takes no more answered with an ECONNRESET. */
export function failWritesAfterHangUp(listener: RequestListener): RequestListener {
  return (request: IncomingMessage, response: ServerResponse) => {
    const write = response.write.bind(response) as (...args: unknown[]) => boolean;
    response.write = ((...args: unknown[]): boolean => {
      if (request.socket.writable) return write(...args);
      const written = args.at(-1);
      if (typeof written === "function") {
        // The code connect-node reads as a client gone, not as a failed handler.
        process.nextTick(
          written,
          Object.assign(new Error("the client hung up before this write"), { code: "ECONNRESET" }),
        );
      }
      return false;
    }) as ServerResponse["write"];
    listener(request, response);
  };
}
