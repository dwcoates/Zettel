/**
 * The ONE shape of a topbar chip that is a glyph on a disc: a wrap carrying the
 * state the stylesheet paints and the daemon's tooltip, holding one button with
 * the glyph in it.
 *
 * THE WRAP CARRIES THE STATE AND THE BUTTON IS THE CONTROL: a refusal is drawn
 * inside the wrap beside the button, never inside the button it answers. What a
 * click does is each chip's own, so the listener is added by the caller.
 */
import { createControl, type Control } from "../control.js";
import { drawDiscGlyph, type DiscGlyph } from "./disc-glyph.js";

/** What one disc chip is. */
export interface DiscChip {
  /** The wrap's class; the button's is this with `-button`. */
  readonly className: string;
  /** The state the stylesheet paints, each drawn as `data-<name>`. */
  readonly state: Readonly<Record<string, string>>;
  readonly tooltip: string;
  /** The button's accessible name: what a click does. */
  readonly label: string;
  readonly glyph: DiscGlyph;
}

/** The chip's wrap, and the button inside it. */
export function drawDiscChip(spec: DiscChip): { chip: HTMLSpanElement; button: Control } {
  const chip = document.createElement("span");
  chip.className = spec.className;
  for (const [name, value] of Object.entries(spec.state)) {
    chip.setAttribute(`data-${name}`, value);
  }
  chip.title = spec.tooltip;

  const button = createControl();
  button.className = `${spec.className}-button`;
  button.setAttribute("aria-label", spec.label);
  button.append(drawDiscGlyph(spec.glyph));
  chip.append(button);
  return { chip, button };
}
