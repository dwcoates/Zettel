/**
 * THE PAGE-RETENTION SERVER: the real production webapp bundle and a scripted
 * daemon behind it, on one loopback port, for the standalone WKWebView program
 * (WebRetention.swift) that measures what an unloaded workspace page leaves in
 * the host's web content process.
 *
 * WHY IT EXISTS (2026-12-14). Emacs's host web content process stood above
 * WebKit's memory-pressure line with ONE page loaded (805 MB of WebKit malloc
 * and 615-762 MB of graphics after ~1400 page loads), so WebKit's 30-second
 * relief stalled every page (`daemon.webprocess.stall_beat`). What each
 * unloaded page leaves behind is measured here, in a process of the program's
 * own, never in the owner's Emacs.
 *
 * WHAT IT SERVES. Every GET is the built bundle (`/` and every query is its
 * index.html, the rest its assets), as the daemon serves it
 * (daemon/internal/server/assets.go). Every other request is the Connect wire,
 * proxied to the integration suite's fake daemon (test/integration/
 * fake-daemon.ts), which answers each rpc with its default healthy message and
 * each workspace's root feed with the rows `retentionFeed` builds. The host is
 * `http://host.localhost:<port>/?host=1`, each page
 * `http://ws-<id>.localhost:<port>/?workspace=<id>&dir=/tmp/<id>`, the origins
 * Emacs uses (src/emacs/lisp/webhost.el, src/emacs/lisp/frontend.el).
 */
import { createReadStream, existsSync, statSync } from "node:fs";
import { createServer, request as httpRequest, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import { extname, join, normalize } from "node:path";
import type { ClientLogRequest } from "../../../../proto/gen/ts/zettel/v1/endpoint_client_log_pb";
import { fromJson, type JsonValue } from "@bufbuild/protobuf";
import { GetFeedPageResponseSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_get_feed_page_pb";
import type { FeedPage, FeedRow } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import parsedProse from "../fixtures/parsed-prose.json";
import { ENTRY_SCRIPT_SRC_PATTERN } from "../../src/webapp-build";
import { mentionTargets, openTarget } from "../feed/mention-targets";
import { createFakeDaemon, ROOT_FEED, type FakeDaemon } from "../integration/fake-daemon";
import {
  activityRow,
  chessBoardUnit,
  feedId,
  feedPageSuccess,
  findingsUnit,
  responseUnit,
  skillUnit,
  subagentUnit,
  toolCallReturnedUnit,
  turnEndedConcludedRow,
  userPromptRow,
} from "../integration/fixtures";

/** Every kind of row a retention feed may hold; a bisection run names a subset. */
export const RETENTION_ROW_KINDS = [
  "prompt",
  "response",
  "text",
  "code",
  "diff",
  "lines",
  "links",
  "image",
  "chess",
  "subagent",
  "skill",
  "findings",
  "turn-end",
  "tree",
] as const;
export type RetentionRowKind = (typeof RETENTION_ROW_KINDS)[number];

/** A response's markdown: prose, a list, a table, a fenced block and TeX, as agents write. */
const RESPONSE_MARKDOWN = [
  "The page **retention** run measures what each unloaded page leaves behind, `per load`.",
  "",
  "- the host removes the frame",
  "- the page's document is unloaded",
  "",
  "| category | before | after |",
  "|---|---|---|",
  "| malloc | 250 MB | 805 MB |",
  "",
  "```go",
  "func measure(rounds int) error {",
  "\treturn nil",
  "}",
  "```",
  "",
  "The slope is $\\frac{\\Delta f}{\\Delta n}$ per load.",
].join("\n");

/** A response as most agents write them: the longest tree the daemon's own parse is recorded for. */
const AGENT_TREE = (parsedProse as { text: string; arriving?: boolean; prompt?: boolean }[])
  .filter((entry) => !entry.arriving && !entry.prompt)
  .reduce((longest, entry) => (entry.text.length > longest.length ? entry.text : longest), "");

/** Parse KINDS, a comma-separated list, refusing an unknown kind by name. */
export function parseRowKinds(kinds: string): RetentionRowKind[] {
  const out: RetentionRowKind[] = [];
  for (const raw of kinds.split(",")) {
    const kind = raw.trim();
    if (kind === "") continue;
    if (!(RETENTION_ROW_KINDS as readonly string[]).includes(kind)) {
      throw new Error(`retention: unknown row kind "${kind}"; the kinds are ${RETENTION_ROW_KINDS.join(", ")}`);
    }
    out.push(kind as RetentionRowKind);
  }
  if (out.length === 0) throw new Error("retention: no row kind named");
  return out;
}

/** One row of KIND for WORKSPACE, the INDEX-th of its feed. */
function rowOf(kind: RetentionRowKind, workspace: string, index: number): FeedRow {
  // feedRow keys each row's order off its id, so the rows keep this order.
  const overrides = { id: feedId(`${workspace}-r${index}`) };
  switch (kind) {
    case "prompt":
      return userPromptRow(`measure the page's retention, round ${index}`, overrides);
    case "response":
      return activityRow(responseUnit("success", RESPONSE_MARKDOWN), overrides);
    case "tree":
      return activityRow(responseUnit("success", AGENT_TREE), overrides);
    case "text":
    case "code":
    case "diff":
    case "lines":
    case "links":
    case "image":
      return activityRow(toolCallReturnedUnit(kind), overrides);
    case "chess":
      return activityRow(chessBoardUnit({ case: "preparing", step: "loading the game" }), overrides);
    case "subagent":
      return activityRow(subagentUnit("succeeded"), overrides);
    case "skill":
      return activityRow(skillUnit("loaded"), overrides);
    case "findings":
      return activityRow(findingsUnit(), overrides);
    case "turn-end":
      return turnEndedConcludedRow(feedId(`${workspace}-r${index - 1}`), overrides);
  }
}

/**
 * WORKSPACE's root feed: ROWS rows cycling through KINDS in order, so every
 * kind named is drawn ROWS / KINDS.length times.
 */
export function retentionFeed(workspace: string, kinds: readonly RetentionRowKind[], rows: number): FeedRow[] {
  if (kinds.length === 0) throw new Error("retention: a feed needs at least one row kind");
  const out: FeedRow[] = [];
  for (let i = 0; i < rows; i++) out.push(rowOf(kinds[i % kinds.length], workspace, i));
  return out;
}

/** How many characters of a response still being written each push adds, and how many pushes write one. */
const ARRIVING_CHARS = 40;
export const ARRIVING_PUSHES = 100;

/** The whole text of a response a stream writes: the agents' prose, over and over. */
const ARRIVING_TEXT = Array.from({ length: Math.ceil((ARRIVING_CHARS * ARRIVING_PUSHES) / RESPONSE_MARKDOWN.length) }, () => RESPONSE_MARKDOWN).join("\n\n");

/** WORKSPACE's PUSH-th push of a running turn: one response growing push by push, then the next. */
export function arrivingPush(workspace: string, push: number): FeedRow {
  const written = (push % ARRIVING_PUSHES) + 1;
  return activityRow(responseUnit("update", ARRIVING_TEXT.slice(0, written * ARRIVING_CHARS)), {
    id: feedId(`${workspace}-live${Math.floor(push / ARRIVING_PUSHES)}`),
  });
}

/** The feed page a GetFeedPageResponse in protojson carries; throws when it carries none. */
export function servedPage(response: JsonValue): FeedPage {
  const { result } = fromJson(GetFeedPageResponseSchema, response, { ignoreUnknownFields: true });
  if (result.case !== "success") throw new Error("retention: the served feed page is a refusal");
  return result.value;
}

/** How long a daemon call to URL waits before it is answered: OPENDELAYMS for an OpenFeed, nothing for any other. */
export function answerDelayMs(url: string, openDelayMs: number): number {
  return url.endsWith("/OpenFeed") ? openDelayMs : 0;
}

/** The content types the bundle's files are served under. */
const CONTENT_TYPES: Readonly<Record<string, string>> = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".woff2": "font/woff2",
  ".woff": "font/woff",
  ".ttf": "font/ttf",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".json": "application/json",
};

/** The content type of PATH, by its extension; octet-stream for one not listed. */
export function contentTypeOf(path: string): string {
  return CONTENT_TYPES[extname(path).toLowerCase()] ?? "application/octet-stream";
}

/**
 * The bundle file a GET of URL serves from BUNDLE: index.html for `/` (any
 * query), the named file otherwise, or null for a path that leaves BUNDLE.
 */
export function bundleFileFor(bundle: string, url: string): string | null {
  const path = new URL(url, "http://retention.invalid").pathname;
  if (path === "/") return join(bundle, "index.html");
  const resolved = normalize(join(bundle, decodeURIComponent(path)));
  if (!resolved.startsWith(normalize(bundle) + "/")) return null;
  return resolved;
}

/**
 * The build a built index.html's HTML names: the hash of its entry script,
 * read with the pattern the page reads its own build with (webapp-build.ts),
 * so the scripted daemon states the build every page reads. Throws when no
 * script source matches.
 */
export function bundleBuildOf(html: string): string {
  for (const [, src] of html.matchAll(/<script[^>]*\ssrc="([^"]+)"/g)) {
    const match = ENTRY_SCRIPT_SRC_PATTERN.exec(src);
    if (match !== null) return match[1];
  }
  throw new Error("retention: the built index.html names no entry script");
}

/** How a retention server is started. */
export interface RetentionServerOptions {
  /** The built bundle's directory (vite build's outDir). */
  bundle: string;
  /** The bundle's build, the hash its index.html's entry script names. */
  webappBuild: string;
  /** The workspace ids pages are served for. */
  workspaces: readonly string[];
  /** The row kinds each workspace's feed cycles through. */
  kinds: readonly RetentionRowKind[];
  /** How many rows each workspace's feed holds. */
  rows: number;
  /** How long an OpenFeed waits before it is answered, so a profiler attaches before the first draw. */
  openDelayMs?: number;
  /** A served feed page (`zettel.v1.GetFeedPageResponse`, protojson) per workspace, in place of the built rows. */
  servedPages?: Readonly<Record<string, JsonValue>>;
  /** Every workspace's turn runs on, a push of its response every this many ms; no turn runs when omitted. */
  arrivingEveryMs?: number;
  /** The workspaces every page links by name in its text; none when omitted. */
  mentions?: readonly MentionedWorkspace[];
}

/** A workspace a page's text may name: its name, and the id a link carries. */
export interface MentionedWorkspace {
  readonly name: string;
  readonly id: string;
}

/** A running retention server. */
export interface RetentionServer {
  port: number;
  hostUrl: string;
  pages: { id: string; url: string }[];
  /** Every warn and error the host and its pages logged, oldest first, as one line each. */
  problems(): string[];
  /** Every record the pages logged, oldest first, as the switch bench reads them. */
  records(): PageRecord[];
  stop(): Promise<void>;
}

/** One record a page logged: where, when (epoch ms, the page's own clock) and what. */
export interface PageRecord {
  ws: string;
  at: number;
  level: string;
  operation: string;
  ctx: Record<string, unknown>;
}

/** A ClientLog request as a {@link PageRecord}; null for one that carries no record. */
export function pageRecordOf(request: ClientLogRequest): PageRecord | null {
  const record = request.record;
  if (record === undefined) return null;
  return {
    ws: request.source.case === "workspace" ? request.source.value.id : "webhost",
    at: Date.parse(record.timestamp ?? ""),
    level: record.level.case ?? "unset",
    operation: record.operation,
    ctx: record.context ?? {},
  };
}

/** A ClientLog request as a line, when it is a warn or an error; null otherwise. */
export function problemLine(request: ClientLogRequest): string | null {
  const record = request.record;
  if (record === undefined) return null;
  const level = record.level.case;
  if (level !== "warn" && level !== "error") return null;
  const source = request.source.case === "workspace" ? request.source.value.id : "webhost";
  return `${level} ${source} ${record.operation}: ${record.message}`;
}

/** Serve a GET of REQ from BUNDLE. */
function serveBundle(bundle: string, req: IncomingMessage, res: ServerResponse): void {
  const file = bundleFileFor(bundle, req.url ?? "/");
  if (file === null || !existsSync(file) || !statSync(file).isFile()) {
    res.writeHead(404, { "content-type": "text/plain" });
    res.end(`retention: no bundle file for ${req.url ?? ""}`);
    return;
  }
  // index.html is no-store as the daemon serves it; the assets are hashed.
  const cache = file.endsWith("index.html") ? "no-store" : "max-age=31536000, immutable";
  res.writeHead(200, { "content-type": contentTypeOf(file), "cache-control": cache });
  createReadStream(file).pipe(res);
}

/** Proxy REQ to FAKE's unix socket, streaming the answer back as it comes. */
function proxyToDaemon(fake: FakeDaemon, req: IncomingMessage, res: ServerResponse): void {
  const upstream = httpRequest(
    { socketPath: fake.socketPath, path: req.url, method: req.method, headers: req.headers },
    (answer) => {
      res.writeHead(answer.statusCode ?? 502, answer.headers);
      answer.pipe(res);
    },
  );
  upstream.on("error", (err) => {
    if (!res.headersSent) res.writeHead(502, { "content-type": "text/plain" });
    res.end(`retention: the fake daemon did not answer: ${err.message}`);
  });
  res.on("close", () => upstream.destroy());
  req.pipe(upstream);
}

/**
 * Start the server OPTIONS describes on a free loopback port.
 *
 * @public run.mjs loads this module through vite's ssrLoadModule, which knip
 * cannot follow, so the export's one caller is invisible to it.
 */
export async function startRetentionServer(options: RetentionServerOptions): Promise<RetentionServer> {
  const fake = createFakeDaemon({ webappBuild: options.webappBuild });
  fake.setMentions(mentionTargets(...(options.mentions ?? []).map(({ name, id }) => openTarget(name, id))));
  await fake.start();
  for (const id of options.workspaces) {
    const served = options.servedPages?.[id];
    fake.setPage(id, ROOT_FEED, served === undefined ? feedPageSuccess(retentionFeed(id, options.kinds, options.rows)) : servedPage(served));
  }
  let pushes = 0;
  const arriving =
    options.arrivingEveryMs === undefined
      ? undefined
      : setInterval(() => {
          for (const id of options.workspaces) fake.pushRow(id, ROOT_FEED, arrivingPush(id, pushes));
          pushes += 1;
        }, options.arrivingEveryMs);
  const server: Server = createServer((req, res) => {
    if (req.method === "GET" || req.method === "HEAD") serveBundle(options.bundle, req, res);
    else setTimeout(() => proxyToDaemon(fake, req, res), answerDelayMs(req.url ?? "/", options.openDelayMs ?? 0));
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  if (address === null || typeof address === "string") throw new Error("retention: the server has no port");
  const port = address.port;
  return {
    port,
    hostUrl: `http://host.localhost:${port}/?host=1&reload=0`,
    pages: options.workspaces.map((id) => ({
      id,
      url: `http://ws-${id}.localhost:${port}/?workspace=${encodeURIComponent(id)}&dir=${encodeURIComponent(`/tmp/${id}`)}`,
    })),
    problems() {
      return fake
        .calls<ClientLogRequest>("clientLog")
        .map(problemLine)
        .filter((line): line is string => line !== null);
    },
    records() {
      return fake
        .calls<ClientLogRequest>("clientLog")
        .map(pageRecordOf)
        .filter((record): record is PageRecord => record !== null)
        .sort((a, b) => a.at - b.at);
    },
    async stop() {
      clearInterval(arriving);
      server.closeAllConnections();
      await new Promise<void>((resolve) => server.close(() => resolve()));
      await fake.stop();
    },
  };
}
