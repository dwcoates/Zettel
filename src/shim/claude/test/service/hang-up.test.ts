/** service/hang-up.ts: a write after the client hung up answers, and one before it is untouched. */
import { createServer, request as httpRequest, type RequestListener } from "node:http";
import path from "node:path";
import { describe, expect, it, onTestFinished } from "vitest";
import { failWritesAfterHangUp } from "../../src/service/hang-up.js";
import { testTempDir } from "../temp-dir.js";

/** Serve LISTENER on a socket of the test's own. */
async function listening(listener: RequestListener): Promise<string> {
  const socketPath = path.join(testTempDir("hang-up-"), "s.sock");
  const server = createServer(listener);
  onTestFinished(() => {
    server.close();
    server.closeAllConnections();
  });
  await new Promise<void>((resolve) => server.listen(socketPath, resolve));
  return socketPath;
}

/** Serve LISTENER to one GET, whose own failure is not the subject, and answer the body it read. */
async function get(listener: RequestListener): Promise<{ body: Promise<string> }> {
  const socketPath = await listening(listener);
  const body = new Promise<string>((resolve) => {
    let read = "";
    const request = httpRequest({ socketPath }, (response) => {
      response.on("data", (chunk: Buffer) => (read += chunk.toString("utf8")));
      response.on("error", () => resolve(read));
      response.on("end", () => resolve(read));
    });
    request.on("error", () => resolve(read));
    request.end();
  });
  return { body };
}

describe("failWritesAfterHangUp", () => {
  it("answers a write between the socket's destroy and its close with an ECONNRESET", async () => {
    // Arrange, Act: the write comes in the same breath as the destroy, before any close event.
    const written = new Promise<{ flushed: boolean; err: unknown }>((resolve) => {
      void get(
        failWritesAfterHangUp((request, response) => {
          response.write("first");
          request.socket.destroy();
          const flushed: boolean = response.write("second", "binary", (err) => {
            resolve({ flushed, err });
          });
        }),
      );
    });

    // Assert.
    expect(await written).toEqual({ flushed: false, err: expect.objectContaining({ code: "ECONNRESET" }) as unknown });
  });

  it("answers a write between the client's hang-up and the socket's destroy, however large", async () => {
    // Arrange, Act: the server has seen the client's end, and node has ended its
    // own side. A write past the socket's buffer is one node would never answer.
    let answer: (written: unknown) => void = () => undefined;
    const written = new Promise<unknown>((resolve) => {
      answer = resolve;
    });
    const socketPath = await listening(
      failWritesAfterHangUp((request, response) => {
        request.socket.once("end", () => {
          const { destroyed } = request.socket;
          const flushed: boolean = response.write("x".repeat(200_000), "binary", (err) => {
            answer({ destroyed, flushed, err });
          });
        });
        response.write("first");
      }),
    );
    const request = httpRequest({ socketPath }, (response) => {
      response.once("data", () => request.destroy());
      response.on("error", () => undefined);
    });
    request.on("error", () => undefined);
    request.end();

    // Assert.
    expect(await written).toEqual({
      destroyed: false,
      flushed: false,
      err: expect.objectContaining({ code: "ECONNRESET" }) as unknown,
    });
  });

  it("drops a write that asks for no answer", async () => {
    // Arrange, Act.
    const flushed = new Promise<boolean>((resolve) => {
      void get(
        failWritesAfterHangUp((request, response) => {
          request.socket.destroy();
          resolve(response.write("dropped"));
        }),
      );
    });

    // Assert.
    expect(await flushed).toBe(false);
  });

  it("leaves a write to a client still there alone", async () => {
    // Arrange, Act.
    let failed: unknown = "never answered";
    const { body } = await get(
      failWritesAfterHangUp((_request, response) => {
        response.write("one ", "binary", (err) => {
          failed = err ?? null;
          response.end("two");
        });
      }),
    );

    // Assert.
    expect(await body).toBe("one two");
    expect(failed).toBeNull();
  });
});
