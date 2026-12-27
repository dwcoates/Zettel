/** A prompt echo timing that times nothing but what a test overrides. */
import type { PromptEcho } from "../src/prompt-echo.js";

/** Every half of the timing inert, but for OVERRIDES. */
export function promptEchoStub(overrides: Partial<PromptEcho>): PromptEcho {
  const ignore = (): void => undefined;
  return { echoed: ignore, drawn: ignore, heldEchoed: ignore, heldDrawn: ignore, ...overrides };
}
