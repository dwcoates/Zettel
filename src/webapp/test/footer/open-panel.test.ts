// @vitest-environment jsdom
// Which panel of the footer the reader left open, and who keeps it. See
// src/footer/open-panel.ts.
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { WebWorkspacePageFooterPanelSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_adopt_web_workspace_pb";
import {
  SetFooterPanelResponseSchema,
  type SetFooterPanelRequest,
  type SetFooterPanelResponse,
} from "../../../../proto/gen/ts/zettel/v1/endpoint_set_footer_panel_pb";
import {
  createOpenPanel,
  keptPanel,
  panelStorageKey,
  readSelection,
  writeSelection,
  type KeptPanel,
} from "../../src/footer/open-panel.js";
import { MalformedView } from "../../src/rpc/malformed.js";
import { captureLogRecords, forwardedRecord } from "../log-capture.js";
import { scriptedAppContext } from "../rpc/app-context.js";
import { settle } from "../settled.js";
import { harness, RecordingSink, WORKSPACE } from "./harness.js";

beforeEach(() => {
  window.localStorage.clear();
});
afterEach(() => {
  vi.restoreAllMocks();
});

const STORED = panelStorageKey("ws-1");
const success = (): SetFooterPanelResponse => create(SetFooterPanelResponseSchema, { result: { case: "success", value: {} } });

/** A keeper over a daemon that kept KEPT and answers each call as ANSWER does; what it was told, as panel names. */
function keeper(kept: KeptPanel | undefined, answer: (told: number) => SetFooterPanelResponse | Promise<SetFooterPanelResponse> = success) {
  const told: (string | undefined)[] = [];
  const sink = new RecordingSink();
  const nameOf = ({ choice }: SetFooterPanelRequest): string | undefined => (choice.case === "open" ? choice.value.panel.case : choice.case);
  const ctx = scriptedAppContext(
    {
      setFooterPanel: (request) => {
        told.push(nameOf(request));
        return answer(told.length);
      },
    },
    { workspace: WORKSPACE, failures: sink },
  );
  return { panel: createOpenPanel(ctx, kept), told, sink };
}

describe("keptPanel", () => {
  it.each<[string, MessageInitShape<typeof WebWorkspacePageFooterPanelSchema>, KeptPanel]>([
    ["never told", { standing: { case: "neverTold", value: {} } }, "never-told"],
    ["closed", { standing: { case: "closed", value: {} } }, { panel: null }],
    ["an open panel", { standing: { case: "open", value: { panel: { case: "crons", value: {} } } } }, { panel: "crons" }],
    ["a panel only a newer build draws", { standing: { case: "open", value: {} } }, { panel: null }],
  ])("reads %s", (_name, standing, want) => {
    expect(keptPanel(create(WebWorkspacePageFooterPanelSchema, standing))).toEqual(want);
  });

  it("refuses a standing with no arm", () => {
    expect(() => keptPanel(create(WebWorkspacePageFooterPanelSchema, {}))).toThrow(MalformedView);
  });
});

describe("createOpenPanel on a daemon that keeps the choice", () => {
  it("opens on what the daemon keeps and tells it nothing", async () => {
    // Arrange: what this page's own storage holds is older than the daemon's.
    window.localStorage.setItem(STORED, "crons");

    // Act
    const { panel, told } = keeper({ panel: "shells" });
    await settle();

    // Assert
    expect(panel.initial).toBe("shells");
    expect(told).toEqual([]);
  });

  it("tells each choice, a closed section included, and stores none", async () => {
    // Arrange
    const { panel, told } = keeper({ panel: null });

    // Act
    panel.choose("agents");
    await settle();
    panel.choose(null);
    await settle();

    // Assert
    expect(told).toEqual(["agents", "closed"]);
    expect(window.localStorage.getItem(STORED)).toBeNull();
  });

  it("tells nothing for a choice that already stands", async () => {
    // Arrange
    const { panel, told } = keeper({ panel: "agents" });

    // Act
    panel.choose("agents");
    await settle();

    // Assert
    expect(told).toEqual([]);
  });

  it("keeps one call in flight and tells the latest choice next", async () => {
    // Arrange
    let release: () => void = () => undefined;
    const first = new Promise<void>((resolve) => (release = resolve));
    const { panel, told } = keeper({ panel: null }, async (nth) => {
      if (nth === 1) await first;
      return success();
    });
    panel.choose("agents");
    await settle();

    // Act
    panel.choose("tasks");
    panel.choose("shells");
    await settle();
    const whileInFlight = [...told];
    release();
    await settle();

    // Assert
    expect(whileInFlight).toEqual(["agents"]);
    expect(told).toEqual(["agents", "shells"]);
  });
});

describe("createOpenPanel for a workspace whose choice was never told", () => {
  it("opens on what the page's storage holds, tells it once and forgets the stored copy", async () => {
    // Arrange
    window.localStorage.setItem(STORED, "crons");

    // Act
    const { panel, told } = keeper("never-told");
    await settle();

    // Assert
    expect(panel.initial).toBe("crons");
    expect(told).toEqual(["crons"]);
    expect(window.localStorage.getItem(STORED)).toBeNull();
  });

  it("tells a closed section too, so the daemon knows it for a choice", async () => {
    // Act
    const { told } = keeper("never-told");
    await settle();

    // Assert
    expect(told).toEqual(["closed"]);
  });

  it("keeps the stored copy while the daemon could not be told", async () => {
    // Arrange
    window.localStorage.setItem(STORED, "crons");

    // Act
    keeper("never-told", () => {
      throw new ConnectError("the daemon exited", Code.Unavailable);
    });
    await settle();

    // Assert
    expect(window.localStorage.getItem(STORED)).toBe("crons");
  });
});

describe("createOpenPanel when the daemon cannot be told", () => {
  it("files the failed call and asks again with the next choice", async () => {
    // Arrange
    const { panel, told, sink } = keeper({ panel: null }, (nth) => {
      if (nth === 1) throw new ConnectError("the daemon exited", Code.Unavailable);
      return success();
    });

    // Act
    panel.choose("agents");
    await settle();
    const reported = [...sink.reported];
    panel.choose("tasks");
    await settle();

    // Assert
    expect(reported).toEqual(["controlPlaneFailed"]);
    expect(told).toEqual(["agents", "tasks"]);
  });

  it("tells a choice made while the call that failed was in flight", async () => {
    // Arrange
    let fail: () => void = () => undefined;
    const first = new Promise<void>((resolve) => (fail = resolve));
    const { panel, told } = keeper({ panel: null }, async (nth) => {
      if (nth > 1) return success();
      await first;
      throw new ConnectError("the daemon exited", Code.Unavailable);
    });
    panel.choose("agents");
    await settle();

    // Act
    panel.choose("tasks");
    fail();
    await settle();

    // Assert
    expect(told).toEqual(["agents", "tasks"]);
  });

  it("records a refusal with its arm and files it", async () => {
    // Arrange
    const capture = captureLogRecords();
    const { panel, sink } = keeper({ panel: null }, () =>
      create(SetFooterPanelResponseSchema, { result: { case: "error", value: { cause: { case: "unknownWorkspace", value: {} } } } }),
    );

    // Act
    panel.choose("agents");
    await settle();

    // Assert
    const record = await forwardedRecord(capture, "footer.set-panel-refused");
    expect(record.level.case).toBe("error");
    expect(record.context).toMatchObject({ arm: "unknownWorkspace", panel: "agents" });
    expect(sink.reported).toEqual(["controlPlaneFailed"]);
  });
});

describe("createOpenPanel on a daemon that keeps none", () => {
  it("opens on the page's storage and stores each choice there", async () => {
    // Arrange
    window.localStorage.setItem(STORED, "crons");
    const { panel, told } = keeper(undefined);

    // Act
    panel.choose("tasks");
    await settle();

    // Assert
    expect(panel.initial).toBe("crons");
    expect(told).toEqual([]);
    expect(window.localStorage.getItem(STORED)).toBe("tasks");
  });
});

describe("OpenPanel.settle", () => {
  it.each<[string, KeptPanel, string[]]>([
    ["nothing to a daemon that keeps the same", { panel: "agents" }, []],
    ["its choice to a daemon that keeps another", { panel: null }, ["agents"]],
    ["its choice to a daemon that was never told", "never-told", ["agents"]],
  ])("tells %s", async (_name, kept, want) => {
    // Arrange
    const { panel, told } = keeper({ panel: "agents" });

    // Act
    panel.settle(kept);
    await settle();

    // Assert
    expect(told).toEqual(want);
  });

  it("stores the choice on the page when it moves to a daemon that keeps none", async () => {
    // Arrange
    const { panel, told } = keeper({ panel: "agents" });

    // Act
    panel.settle(undefined);
    panel.choose("tasks");
    await settle();

    // Assert
    expect(told).toEqual([]);
    expect(window.localStorage.getItem(STORED)).toBe("tasks");
  });
});

describe("the persisted selection, read and written behind try/catch", () => {
  it("answers null when nothing was stored", () => {
    expect(readSelection(harness().ctx)).toBeNull();
  });

  it("round-trips a stored panel", () => {
    const { ctx } = harness();
    writeSelection(ctx, "tasks");
    expect(readSelection(ctx)).toBe("tasks");
  });

  it("forgets the retired merge tests panel", () => {
    // Arrange
    const { ctx } = harness();
    window.localStorage.setItem(panelStorageKey("ws-1"), "mergeTests");

    // Act
    const read = readSelection(ctx);

    // Assert
    expect(read).toBeNull();
    expect(window.localStorage.getItem(panelStorageKey("ws-1"))).toBeNull();
  });

  it("discards a stored value that is not a panel name", () => {
    const { ctx } = harness();
    window.localStorage.setItem(panelStorageKey("ws-1"), "workflow");
    expect(readSelection(ctx)).toBeNull();
  });

  it("survives a browser that throws on the storage accessor", () => {
    const { ctx } = harness();
    const getItem = vi
      .spyOn(Storage.prototype, "getItem")
      .mockImplementation(() => {
        throw new Error("site data is blocked");
      });
    expect(readSelection(ctx)).toBeNull();
    getItem.mockRestore();
  });

  it("survives a storage that throws on write", () => {
    const { ctx } = harness();
    const setItem = vi
      .spyOn(Storage.prototype, "setItem")
      .mockImplementation(() => {
        throw new Error("quota exceeded");
      });
    expect(() => writeSelection(ctx, "tokens")).not.toThrow();
    setItem.mockRestore();
  });
});
