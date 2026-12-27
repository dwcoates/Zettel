// @vitest-environment jsdom
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { FeedWorkspaceDisabledSchema } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import type { RowContext } from "../../src/feed/cards/context.js";
import { drawFeedWorkspaceDisabled } from "../../src/panels/workspace-disabled.js";
import { MalformedView } from "../../src/rpc/malformed.js";

const RC = {} as RowContext;

describe("drawFeedWorkspaceDisabled", () => {
  it("draws the daemon's sentence verbatim", () => {
    // Arrange
    const unit = create(FeedWorkspaceDisabledSchema, { notice: { text: "This workspace is disabled." } });

    // Act
    const card = drawFeedWorkspaceDisabled(unit, RC);

    // Assert
    expect(card.className).toBe("workspace-disabled");
    expect(card.textContent).toBe("This workspace is disabled.");
  });

  it("refuses a card with no notice", () => {
    // Arrange
    const unit = create(FeedWorkspaceDisabledSchema, {});

    // Act / Assert
    expect(() => drawFeedWorkspaceDisabled(unit, RC)).toThrow(MalformedView);
  });
});
