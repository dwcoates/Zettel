/**
 * pressure-color — the colors a PERCENTAGE takes: an allowance's use or a
 * context window's fill, and the weekly pace. A TOKEN COUNT is colored by its
 * own rule (heat.ts), never by this one.
 */
import { HUE_GREEN, HUE_ORANGE, HUE_RED, HUE_YELLOW, percentGradientColor, type PercentStop } from "./percent-gradient.js";

/**
 * Where a pressure percentage's colors sit (owner, 2026-11-23, red moved
 * 2026-12-04): green below 15, yellow at 30, orange at 50, red at 100. Red is
 * reached only at a full window or a spent allowance, and between 15 and 100
 * the hue runs continuously, so 22.5 sits halfway between green and yellow and
 * 40 halfway between yellow and orange.
 */
const PRESSURE_PERCENT_STOPS: readonly PercentStop[] = [
  { at: 15, hue: HUE_GREEN },
  { at: 30, hue: HUE_YELLOW },
  { at: 50, hue: HUE_ORANGE },
  { at: 100, hue: HUE_RED },
];

/**
 * The colour a pressure percentage takes. PERCENT is the figure as drawn,
 * 0..100.
 */
export function pressurePercentColor(percent: number): string {
  return percentGradientColor(percent, PRESSURE_PERCENT_STOPS);
}

/**
 * Where the weekly pace's colors sit (owner, 2026-12-01): green at 1x, yellow
 * at 1.25x, orange at 1.5x and red from 2x up, and on the slow side yellow at
 * 0.8x, orange at 0.6x and red at 0.4x and under, blended between stops
 * exactly as the pressure gradient blends. Both a burn ahead of the week and
 * one well behind it are out of correspondence, so only 1x is green.
 */
const PACE_STOPS: readonly PercentStop[] = [
  { at: 0.4, hue: HUE_RED },
  { at: 0.6, hue: HUE_ORANGE },
  { at: 0.8, hue: HUE_YELLOW },
  { at: 1, hue: HUE_GREEN },
  { at: 1.25, hue: HUE_YELLOW },
  { at: 1.5, hue: HUE_ORANGE },
  { at: 2, hue: HUE_RED },
];

/** The colour a weekly pace ratio takes. PACE is the "<number>x" figure. */
export function paceColor(pace: number): string {
  return percentGradientColor(pace, PACE_STOPS);
}
