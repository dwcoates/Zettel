// Whether a hidden page keeps its drawn layers, which Emacs tells. See
// src/host/kept-layers.ts.
import { describe, expect, it } from "vitest";

import { createKeptLayers } from "../../src/host/kept-layers.js";

describe("createKeptLayers", () => {
  it("keeps none until Emacs says so", () => {
    expect(createKeptLayers().kept()).toBe(false);
  });

  it("answers what Emacs last told", () => {
    // Arrange
    const layers = createKeptLayers();

    // Act
    layers.set(true);

    // Assert
    expect(layers.kept()).toBe(true);
  });

  it("tells a listener each change, and nothing told again", () => {
    // Arrange
    const layers = createKeptLayers();
    const told: boolean[] = [];
    layers.onChange((kept) => told.push(kept));

    // Act
    layers.set(true);
    layers.set(true);
    layers.set(false);

    // Assert
    expect(told).toEqual([true, false]);
  });

  it("tells a listener nothing once it has unsubscribed", () => {
    // Arrange
    const layers = createKeptLayers();
    const told: boolean[] = [];
    const stop = layers.onChange((kept) => told.push(kept));
    stop();

    // Act
    layers.set(true);

    // Assert
    expect(told).toEqual([]);
  });
});
