// @vitest-environment jsdom
import { create, toJsonString } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { FeedRowSchema } from "../../../../proto/gen/ts/frontend/v1/feed_pb";
import { ClientLogRequestSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_client_log_pb";
import { readWebappBuild } from "../../src/webapp-build";
import {
  answerDelayMs,
  ARRIVING_PUSHES,
  arrivingPush,
  bundleBuildOf,
  bundleFileFor,
  contentTypeOf,
  pageRecordOf,
  parseRowKinds,
  problemLine,
  RETENTION_ROW_KINDS,
  retentionFeed,
  servedPage,
} from "./serve";

describe("parseRowKinds", () => {
  it("reads every kind named, in order, ignoring blanks", () => {
    // Act / Assert
    expect(parseRowKinds("code, image,,prompt")).toEqual(["code", "image", "prompt"]);
  });

  it("refuses an unknown kind by name", () => {
    // Act / Assert
    expect(() => parseRowKinds("code,canvas")).toThrow(/unknown row kind "canvas"/);
  });

  it("refuses a list naming no kind", () => {
    // Act / Assert
    expect(() => parseRowKinds(" , ")).toThrow(/no row kind named/);
  });
});

describe("retentionFeed", () => {
  it("cycles through the kinds for as many rows as asked", () => {
    // Act
    const rows = retentionFeed("rt1", ["prompt", "code"], 5);
    // Assert
    expect(rows.map((r) => (r.row.case === "activity" ? r.row.value.unit.case : r.row.case))).toEqual([
      "userPrompt",
      "simpleToolCall",
      "userPrompt",
      "simpleToolCall",
      "userPrompt",
    ]);
  });

  it("gives every row an id of its own, prefixed with the workspace", () => {
    // Act
    const ids = retentionFeed("rt1", [...RETENTION_ROW_KINDS], 26).map((r) => r.id?.value);
    // Assert
    expect(new Set(ids).size).toBe(26);
    expect(ids.every((id) => id?.startsWith("rt1-r"))).toBe(true);
  });

  it("keeps the rows in the order it built them", () => {
    // Act
    const keys = retentionFeed("rt2", ["response"], 4).map((r) => r.order?.key ?? "");
    // Assert
    expect(keys).toEqual([...keys].sort());
  });

  it("refuses a feed with no kinds", () => {
    // Act / Assert
    expect(() => retentionFeed("rt1", [], 3)).toThrow(/at least one row kind/);
  });
});

describe("arrivingPush", () => {
  /** The text of the response ROW carries. */
  const textOf = (push: number): string => toJsonString(FeedRowSchema, create(FeedRowSchema, { row: arrivingPush("rt1", push).row }));

  it("grows one response of the workspace push by push", () => {
    // Act
    const [first, later] = [arrivingPush("rt1", 0), arrivingPush("rt1", ARRIVING_PUSHES - 1)];
    // Assert
    expect([first.id?.value, later.id?.value]).toEqual(["rt1-live0", "rt1-live0"]);
    expect(textOf(ARRIVING_PUSHES - 1).length).toBeGreaterThan(textOf(0).length);
  });

  it("begins the next response once one is written", () => {
    // Act / Assert
    expect(arrivingPush("rt1", ARRIVING_PUSHES).id?.value).toBe("rt1-live1");
    expect(textOf(ARRIVING_PUSHES)).toBe(textOf(0));
  });
});

describe("servedPage", () => {
  it("reads the page a served response carries, passing over fields it does not know", () => {
    // Act
    const page = servedPage({ success: { success: { rows: [{ id: { value: "row-1" } }] } }, addedLater: true });

    // Assert
    expect(page.result).toMatchObject({ case: "success", value: { rows: [{ id: { value: "row-1" } }] } });
  });

  it("refuses a response that carries no page", () => {
    // Act / Assert
    expect(() => servedPage({})).toThrow(/the served feed page is a refusal/);
  });
});

describe("answerDelayMs", () => {
  it("holds an OpenFeed back for the delay asked", () => {
    // Act / Assert
    expect(answerDelayMs("/zettel.v1.Zettel/OpenFeed", 1500)).toBe(1500);
  });

  it("answers every other call at once", () => {
    // Act / Assert
    expect(answerDelayMs("/zettel.v1.Zettel/ClientLog", 1500)).toBe(0);
  });
});

describe("contentTypeOf", () => {
  it.each([
    ["/b/index.html", "text/html; charset=utf-8"],
    ["/b/assets/index-x.js", "text/javascript; charset=utf-8"],
    ["/b/assets/a.WOFF2", "font/woff2"],
    ["/b/assets/blob.bin", "application/octet-stream"],
  ])("serves %s as %s", (path, type) => {
    // Act / Assert
    expect(contentTypeOf(path)).toBe(type);
  });
});

describe("bundleFileFor", () => {
  it("serves index.html for the root, whatever the query", () => {
    // Act / Assert
    expect(bundleFileFor("/b", "/?workspace=rt1&dir=%2Ftmp")).toBe("/b/index.html");
  });

  it("serves a named asset from the bundle", () => {
    // Act / Assert
    expect(bundleFileFor("/b", "/assets/index-x.js")).toBe("/b/assets/index-x.js");
  });

  it("keeps a dot-segment path inside the bundle, as the URL parser collapses it", () => {
    // Act / Assert
    expect(bundleFileFor("/b", "/assets/%2e%2e/%2e%2e/etc/passwd")).toBe("/b/etc/passwd");
  });

  it("refuses a path whose encoded slashes leave the bundle", () => {
    // Act / Assert
    expect(bundleFileFor("/b", "/assets/..%2f..%2f..%2fetc/passwd")).toBeNull();
  });
});

describe("problemLine", () => {
  const request = (level: "info" | "warn" | "error", source: "webhost" | "workspace") =>
    create(ClientLogRequestSchema, {
      source:
        source === "webhost"
          ? { case: "webhost", value: {} }
          : { case: "workspace", value: { id: "rt3", dir: "/tmp/rt3" } },
      record: { level: { case: level, value: {} }, operation: "op.x", message: "it broke" },
    });

  it("states a page's error with its workspace", () => {
    // Act / Assert
    expect(problemLine(request("error", "workspace"))).toBe("error rt3 op.x: it broke");
  });

  it("states the webhost's warning as the webhost's", () => {
    // Act / Assert
    expect(problemLine(request("warn", "webhost"))).toBe("warn webhost op.x: it broke");
  });

  it("leaves an info record out", () => {
    // Act / Assert
    expect(problemLine(request("info", "workspace"))).toBeNull();
  });

  it("leaves a request with no record out", () => {
    // Act / Assert
    expect(problemLine(create(ClientLogRequestSchema, {}))).toBeNull();
  });
});

describe("pageRecordOf", () => {
  it("reads a page's record: its workspace, instant, level, operation and context", () => {
    // Arrange
    const request = create(ClientLogRequestSchema, {
      source: { case: "workspace", value: { id: "sb1", dir: "/tmp/sb1" } },
      record: {
        level: { case: "info", value: {} },
        operation: "main.boot",
        message: "booted",
        timestamp: "2026-12-23T20:00:00.250Z",
        context: { now_ms: 127 },
      },
    });

    // Act
    const record = pageRecordOf(request);

    // Assert
    expect(record).toEqual({
      ws: "sb1",
      at: Date.UTC(2026, 11, 23, 20, 0, 0, 250),
      level: "info",
      operation: "main.boot",
      ctx: { now_ms: 127 },
    });
  });

  it("names the webhost's own record and gives a bare one an empty context", () => {
    // Arrange
    const request = create(ClientLogRequestSchema, {
      source: { case: "webhost", value: {} },
      record: { level: { case: "warn", value: {} }, operation: "op.x", message: "", timestamp: "2026-12-23T20:00:00Z" },
    });

    // Act
    const record = pageRecordOf(request);

    // Assert
    expect(record).toMatchObject({ ws: "webhost", level: "warn", ctx: {} });
  });

  it("leaves a request with no record out", () => {
    // Act / Assert
    expect(pageRecordOf(create(ClientLogRequestSchema, {}))).toBeNull();
  });
});

describe("bundleBuildOf", () => {
  const html = `<!doctype html><html><head>
    <script type="module" crossorigin src="/assets/proto-1-Ab.js"></script>
    <script type="module" crossorigin src="/assets/index-C7oh5G3h.js"></script>
  </head><body></body></html>`;

  it("reads the entry script's hash, passing over the other scripts", () => {
    // Act / Assert
    expect(bundleBuildOf(html)).toBe("C7oh5G3h");
  });

  it("reads the same build the page reads off its own document", () => {
    // Arrange
    const doc = new DOMParser().parseFromString(html, "text/html");
    // Act / Assert
    expect(bundleBuildOf(html)).toBe(readWebappBuild(doc));
  });

  it("refuses an index.html naming no entry script", () => {
    // Act / Assert
    expect(() => bundleBuildOf('<script type="module" src="/assets/other.js"></script>')).toThrow(/no entry script/);
  });
});
