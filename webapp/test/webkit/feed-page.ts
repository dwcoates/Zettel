/**
 * A headless WebKit page holding an empty feed over the real stylesheet: the
 * shell every webkit suite that draws feed items into `#feed` and measures
 * them opens. The shell is the app's own nesting (`#main-col` >
 * `#feed-scroll.scroll-zone` > `main#feed`), so a feed rule keyed on any of
 * them matches here as it does in the app.
 */
import type { Browser, Page } from "playwright-core";
import { openBrowser } from "./browser";
import { pageStylesheet } from "./stylesheets";

/** The page's markup: the feed column, with nothing in the feed. */
export const FEED_SHELL = `<!doctype html><html><head></head><body>
  <div id="main-col">
    <div id="feed-scroll" class="scroll-zone">
      <main id="feed" data-feed="root"></main>
    </div>
  </div></body></html>`;

/** How the page is opened. */
export interface FeedPageOptions {
  width: number;
  height: number;
  /** Device pixels per CSS pixel; WebKit's own default when omitted. */
  deviceScaleFactor?: number;
  /** Sheets added after the real stylesheet, in order, so each may override it. */
  styles?: readonly string[];
}

/** A browser of the file's own (`openBrowser`) and its one feed page; the caller closes the browser. */
export interface FeedPage {
  browser: Browser;
  page: Page;
}

/** Open the feed shell in WebKit over the real stylesheet, then OPTS.styles. */
export async function openFeedPage(opts: FeedPageOptions): Promise<FeedPage> {
  const css = await pageStylesheet();
  const browser = await openBrowser();
  const page = await browser.newPage({
    viewport: { width: opts.width, height: opts.height },
    ...(opts.deviceScaleFactor === undefined ? {} : { deviceScaleFactor: opts.deviceScaleFactor }),
  });
  await page.setContent(FEED_SHELL);
  await page.addStyleTag({ content: css });
  for (const style of opts.styles ?? []) await page.addStyleTag({ content: style });
  return { browser, page };
}
