// @vitest-environment node
import { describe, expect, it } from "vitest";
import { orderKeyOf, resetOrderKeys } from "./order-keys.js";

describe("orderKeyOf", () => {
  it("sorts rows in the order their ids were first seen", () => {
    // Act
    const keys = ["b", "a", "c"].map(orderKeyOf);

    // Assert
    expect([...keys].sort()).toEqual(keys);
    expect(new Set(keys).size).toBe(3);
  });

  it("keeps a row's key", () => {
    // Arrange
    const first = orderKeyOf("a");
    orderKeyOf("b");

    // Act / Assert
    expect(orderKeyOf("a")).toBe(first);
  });

  it("starts over once reset", () => {
    // Arrange
    const first = orderKeyOf("a");
    resetOrderKeys();

    // Act / Assert
    expect(orderKeyOf("b")).toBe(first);
  });
});
