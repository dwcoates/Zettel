/**
 * heat — the ONE color a token count takes, wherever it is drawn: the topbar's
 * context chip, the footer's tokens cell, a hovered response's figure, a
 * sidebar row's duration and the cold gate's figure. The daemon classifies the
 * count into a band (frontend.v1.TokenHeat); the stylesheet owns the four
 * colors (`--token-heat-0` … `-3`), so this only maps a band onto one.
 */
import { TokenHeatBand, type TokenHeat } from "../../../proto/gen/ts/frontend/v1/token_heat_pb";
import { MalformedView } from "./rpc/malformed.js";

const BAND_COLORS: ReadonlyMap<TokenHeatBand, string> = new Map([
  [TokenHeatBand.GREEN, "var(--token-heat-0)"],
  [TokenHeatBand.YELLOW, "var(--token-heat-1)"],
  [TokenHeatBand.ORANGE, "var(--token-heat-2)"],
  [TokenHeatBand.RED, "var(--token-heat-3)"],
]);

/**
 * The color of HEAT's band. An unspecified or unknown band is a producer's
 * contract breach and is refused at PATH.
 */
export function heatColor(heat: TokenHeat, path: string): string {
  const color = BAND_COLORS.get(heat.band);
  if (color === undefined) {
    throw new MalformedView(`${path}.band`, `token heat band ${String(heat.band)} is not one of the four`);
  }
  return color;
}
