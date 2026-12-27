import { describe, expect, it } from "vitest";
import { paceColor, pressurePercentColor } from "../src/pressure-color.js";

describe("pressurePercentColor", () => {
  // The hue is the first field of the `hsl(H S% L%)` string.
  const hueOf = (color: string): number => Number(/^hsl\((\d+)\s/.exec(color)?.[1]);

  it.each([
    ["flat green well below 15", 5, 140],
    ["still green at 15", 15, 140],
    ["yellow at 30", 30, 60],
    ["halfway between yellow and orange at 40", 40, 45],
    ["orange at 50", 50, 30],
    ["halfway between orange and red at 75", 75, 15],
    ["not yet red at 90", 90, 6],
    ["red at 100", 100, 0],
  ])("is %s", (_name, percent, hue) => {
    expect(hueOf(pressurePercentColor(percent))).toBe(hue);
  });
});

describe("paceColor", () => {
  const hueOf = (color: string): number => Number(/^hsl\((\d+)\s/.exec(color)?.[1]);

  it.each([
    ["red well under 0.4x", 0.1, 0],
    ["red at 0.4x", 0.4, 0],
    ["blended between red and orange at 0.5x", 0.5, 15],
    ["orange at 0.6x", 0.6, 30],
    ["yellow at 0.8x", 0.8, 60],
    ["blended between yellow and green at 0.9x", 0.9, 100],
    ["green at 1x", 1, 140],
    ["blended between green and yellow at 1.125x", 1.125, 100],
    ["yellow at 1.25x", 1.25, 60],
    ["orange at 1.5x", 1.5, 30],
    ["blended between orange and red at 1.75x", 1.75, 15],
    ["red at 2x", 2, 0],
    ["red past 2x", 3.5, 0],
  ])("is %s", (_name, pace, hue) => {
    expect(hueOf(paceColor(pace))).toBe(hue);
  });
});
