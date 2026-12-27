/**
 * response-draws — the responses one page's placement drew, counted for the
 * page's one record.
 *
 * A page of history draws every response on it at once, and a record each was
 * 10,423 of the 14,021 `feed.draw-response` records and most of their 11 MB in
 * ten hours (2026-12-24). None of those draws is an event of its own: the page
 * being placed is. So while a page's rows are drawn, `RowContext.pageDraws` is
 * set, the response renderer (cards/response.ts) counts its draw here, and the
 * feed writes the count once (feed-view.ts). A row a live push draws has no
 * page and keeps its own record.
 */
import type { LogContext } from "../log.js";

/** Where a drawn response stands: its `FeedResponse.result` arm. */
export type ResponseState = "update" | "success" | "error";

/**
 * How many rows a page's record names by id. An id is about 90 characters, so
 * this many add under 2 KB; past it the record states the counts alone, and
 * the page's DEBUG records name every row.
 */
export const NAMED_RESPONSES = 20;

/** The responses drawn while one page was placed. */
export class ResponseDraws {
  private readonly rows: string[] = [];
  private characters = 0;
  private readonly states: Record<ResponseState, number> = { update: 0, success: 0, error: 0 };

  /** Count one response drawn: its row, where it stands, and its prose's length. */
  note(row: string, state: ResponseState, characters: number): void {
    this.rows.push(row);
    this.characters += characters;
    this.states[state] += 1;
  }

  /** How many responses were drawn. */
  get count(): number {
    return this.rows.length;
  }

  /** The record's evidence; the ids only while there are few (`NAMED_RESPONSES`). */
  context(): LogContext {
    return {
      responses: this.rows.length,
      response_characters: this.characters,
      responses_arriving: this.states.update,
      responses_cut_short: this.states.error,
      ...(this.rows.length > 0 && this.rows.length <= NAMED_RESPONSES ? { response_rows: [...this.rows] } : {}),
    };
  }
}
