/** Where a row sits in its feed. See src/feed/order-key.ts. */
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { FeedRowSchema } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { orderKeyOf } from "../../src/feed/order-key.js";
import { MalformedView } from "../../src/rpc/malformed.js";

describe("orderKeyOf", () => {
  it("answers the daemon's key verbatim", () => {
    expect(orderKeyOf(create(FeedRowSchema, { order: { key: "k1" } }))).toBe("k1");
  });

  it.each([
    ["no place", {}],
    ["an empty key", { order: { key: "" } }],
  ])("refuses a row with %s", (_what, init) => {
    expect(() => orderKeyOf(create(FeedRowSchema, init))).toThrow(MalformedView);
  });
});
