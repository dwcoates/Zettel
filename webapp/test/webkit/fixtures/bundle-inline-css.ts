// A page module inlining a stylesheet, which vite makes text and not a data URL: refused.
import css from "../../../src/styles.css?inline";

export const sheet = css;
