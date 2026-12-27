/**
 * REFUSALS — the `<Method>Error` arms, drawn AT THE CALL SITE.
 *
 * A refusal is the submitter's own: it belongs to the control that was
 * clicked, never to pushed state, and it never becomes a feed row. That is the
 * rule this file exists to hold, plus the three shapes a refusal can take:
 *
 *   - a TYPED arm (SubmitPrompt.merging, Interrupt.confirm_required,
 *     FinishWorkspace.blocked) drawn with its own words,
 *   - an error whose cause is UNSET, which no daemon of this build sends: a
 *     malformed view, reported as one, with no refusal drawn,
 *   - a TRANSPORT failure, which is not a refusal at all but lands in the same
 *     place because that is where the user clicked.
 *
 * And the one thing that is NOT a refusal: a response whose `result` oneof is
 * unset is a malformed view.
 */
import { afterEach, beforeAll, describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";

import { AdoptWebWorkspaceResponseSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_adopt_web_workspace_pb";
import { SubmitPromptResponseSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_submit_prompt_pb";
import { InterruptResponseSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_interrupt_pb";
import { SetModelResponseSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_set_model_pb";
import { AnswerPermissionResponseSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_answer_permission_pb";
import { UpdateHeldPromptResponseSchema } from "../../../../proto/gen/ts/zettel/v1/endpoint_update_held_prompt_pb";

import { actOnce, filedFailureArms, sharedMount, startHarness, type Harness } from "./harness";
import { resetPageState } from "../page-state";
import { DEFAULT_TICK_MS } from "../../src/clock";
import { INTERRUPT_OUTCOME_MS } from "../../src/feed/stop-control";
import { SELECT_WORKSPACE_EXPECTED_ARMS } from "../../src/rpc/refusal";
import { ROOT_FEED, REFUSAL_FACTS, refusalArmsOf, type RpcName } from "./fake-daemon";
import { userRefusalArms } from "../agent-only-arms.js";
import {
  ACCOUNT_CONFIG_DIR,
  REFUSED_COMMAND,
  WORKSPACE_ID,
  activityRow,
  artifactUnit,
  subagentUnit,
  coldGateStandingRow,
  commandRefusedRow,
  feedId,
  feedPageSuccess,
  footerView,
  mergeQueueOfferRow,
  heldPromptItem,
  heldSection,
  permissionRow,
  planUnit,
  QUESTION_ONE,
  questionRow,
  roster,
  rosterRow,
  topbarView,
} from "./fixtures";

let harness: Harness;

/**
 * THE FILE'S ONE MOUNTED APP, composer on. A case that provokes a refusal at
 * a control (`provoke`) takes its slice of it; a case that arranges the boot
 * itself mounts its own.
 */
const shared = sharedMount({ composer: true, endCase: undoSiteChrome });

/**
 * Undo what a provoked site leaves on the page's chrome, through the page's
 * own controls and pushes: a topbar menu a case opened is closed by its own
 * cell again, the roster is pushed empty, taking its rows, its popups and
 * every refusal drawn at them away (the feed's rows go with the case's slice),
 * the hold tray is pushed empty, the topbar is pushed at rest, and a refusal at
 * the composer goes with the next prompt it accepts. The footer's stop control
 * outlives every redraw with its answer on it (src/footer/stop.ts), so an
 * answered one is clicked again, accepted, and its note let lapse, before the
 * footer is pushed with no turn live.
 */
async function undoSiteChrome(app: Harness): Promise<void> {
  const menus: [string, string][] = [
    ["[data-model-option]", ".topbar-model"],
    ["[data-mode-option]", ".topbar-mode"],
    ["[data-account-option]", ".topbar-account"],
  ];
  for (const [option, cell] of menus) {
    if (app.$(option) !== null) await app.click(cell);
  }
  for (const popup of app.$$("[data-subsection-popup] input, [data-workspace-popup] input")) {
    popup.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  }
  app.fake.resetScripts();
  app.fake.setRoster(roster({ rows: [] }));
  app.fake.setHeld(WORKSPACE_ID, heldSection({ items: [] }));
  if (app.$(STOP_ANSWER) !== null) {
    await app.click(".footer-clock [data-interrupt]");
    // The note lapses on the page ticker's first beat past its deadline.
    await app.tick(INTERRUPT_OUTCOME_MS + DEFAULT_TICK_MS);
  }
  app.fake.setFooter(WORKSPACE_ID, footerView({ status: "idle", turnStartedAtMs: undefined }));
  app.fake.setTopbar(WORKSPACE_ID, topbarView());
  await app.settle();
  if (app.shell.composer.querySelector(".composer-refusal") !== null) {
    await submit(app, '[data-component="composer"]', "accepted");
  }
}

/** Type TEXT into the composer under SCOPE and send it. */
async function submit(app: Harness, scope: string, text: string): Promise<void> {
  const input = app.$(`${scope} textarea`) as HTMLTextAreaElement;
  input.value = text;
  input.dispatchEvent(new Event("input", { bubbles: true }));
  await app.settle();
  await app.click(`${scope} [data-composer-send]`);
}

/** Whatever the footer's stop control carries besides its button: its answer. */
const STOP_ANSWER = ".footer-stop-turn > :not(.footer-stop-button)";

/** The shared page with its footer working, so its interrupt control stands, unanswered. */
async function working(): Promise<Harness> {
  const h = await shared();
  h.fake.setFooter(WORKSPACE_ID, footerView({ status: "working" }));
  await h.settle();
  expect(h.$(STOP_ANSWER)).toBeNull();
  return h;
}

/** The shared page with the workspace's own row in the rail. */
async function withOwnRow(): Promise<Harness> {
  const h = await shared();
  h.fake.setRoster(roster({ rows: [rosterRow({ id: WORKSPACE_ID })] }));
  await h.settle();
  return h;
}

/** The shared page with a whole topbar. */
async function withTopbar(): Promise<Harness> {
  const h = await shared();
  h.fake.setTopbar(WORKSPACE_ID, topbarView());
  await h.settle();
  return h;
}

afterEach(async () => {
  if (harness !== undefined && !shared.owns(harness)) await harness.stop();
});

describe("SubmitPrompt refused while merging", () => {
  it("draws the refusal at the composer and nowhere in the feed, the text kept", async () => {
    // Arrange
    harness = await shared();
    harness.fake.answer(
      "submitPrompt",
      create(SubmitPromptResponseSchema, {
        result: { case: "error", value: { reason: { case: "merging", value: {} } } },
      }),
    );
    // Act
    await submit(harness, '[data-component="composer"]', "a prompt mid-merge");
    // Assert
    expect([
      harness.$(".composer-refusal[data-arm]")?.dataset.arm,
      harness.feedContainer()?.querySelector(".refusal"),
      (harness.$('[data-component="composer"] textarea') as HTMLTextAreaElement).value,
    ]).toEqual(["merging", null, "a prompt mid-merge"]);
  });
});

// ---------------------------------------------------------------------------
// A COLD-GATED SESSION REFUSES BY ITS OWN NAME (owner's report, 2026-09-14)
//
// A workspace parked at its cold gate HAS a session — that is why a gate could
// be raised — so `no_session` is the wrong arm and the wrong sentence. The gate
// is answered in the panel, and the refusal says so.
// ---------------------------------------------------------------------------

describe("SubmitPrompt refused by the cold gate", () => {
  it("says the session is parked at its gate rather than missing, the text kept", async () => {
    // Arrange
    harness = await shared();
    harness.fake.refuse("submitPrompt", "coldGate");
    // Act
    await submit(harness, '[data-component="composer"]', "a prompt at the gate");
    // Assert
    expect([
      harness.$(".composer-refusal[data-arm]")?.dataset.arm,
      harness.text(".composer-refusal"),
      (harness.$('[data-component="composer"] textarea') as HTMLTextAreaElement).value,
    ]).toEqual(["coldGate", expect.stringContaining("parked at its cold gate"), "a prompt at the gate"]);
  });
});

describe("Interrupt refused for confirmation", () => {
  it("draws the refusal at the clicked control, naming the live agents the daemon counted", async () => {
    // Arrange
    harness = await working();
    harness.fake.answer(
      "interrupt",
      create(InterruptResponseSchema, {
        result: {
          case: "error",
          value: { kind: { case: "confirmRequired", value: { liveAgentCount: 3n } } },
        },
      }),
    );
    // Act
    await harness.click("[data-interrupt]");
    // Assert
    const refusal = harness.$("[data-interrupt] ~ .refusal, .refusal");
    expect([refusal?.dataset.arm, refusal?.textContent]).toEqual(["confirmRequired", expect.stringContaining("3")]);
  });

  it("resends with confirm_agents set when the confirmation is taken", async () => {
    // Arrange
    harness = await working();
    harness.fake.answer(
      "interrupt",
      create(InterruptResponseSchema, {
        result: {
          case: "error",
          value: { kind: { case: "confirmRequired", value: { liveAgentCount: 3n } } },
        },
      }),
    );
    await harness.click("[data-interrupt]");
    // Act
    await harness.click("[data-interrupt-confirm]");
    // Assert
    const requests = harness.fake.calls<{ confirmAgents: boolean }>("interrupt");
    expect(requests.at(-1)?.confirmAgents).toBe(true);
  });

  it("sends the first interrupt without confirm_agents", async () => {
    // Arrange
    harness = await working();
    // Act
    await harness.click("[data-interrupt]");
    // Assert
    const [request] = harness.fake.calls<{ confirmAgents: boolean }>("interrupt");
    expect(request.confirmAgents).toBe(false);
  });
});

/**
 * An `<Method>Error` whose CAUSE IS UNSET.
 *
 * Landing 4 typed every error: each carries a `cause` oneof with the four
 * cross-cutting arms plus its own. So an error with no cause set is not "an
 * empty error the daemon had no words for" — it is a frame this build cannot
 * read, and the ruling on unset oneofs applies to it exactly as it applies to
 * an unset `result`: a MALFORMED VIEW, reported as `frameUndecodable`, with no
 * refusal invented at the control. (This table previously asserted the
 * pre-landing-4 behaviour, when these messages really were empty.)
 */
const UNSET_CAUSE_CASES = [
  {
    name: "SetModel",
    rpc: "setModel" as const,
    response: () =>
      create(SetModelResponseSchema, { result: { case: "error", value: {} } }),
    arrange: (h: Harness) => h.fake.setTopbar(WORKSPACE_ID, topbarView()),
    // The options live in the picker's reveal, so the picker is opened first —
    // the same step the REFUSAL_SITES table below takes for this control.
    before: async (h: Harness) => h.click(".topbar-model"),
    click: '[data-model-option="sonnet"]',
    site: ".topbar-model",
  },
  {
    name: "AnswerPermission",
    rpc: "answerPermission" as const,
    response: () =>
      create(AnswerPermissionResponseSchema, { result: { case: "error", value: {} } }),
    arrange: (h: Harness) =>
      h.fake.pushRow(WORKSPACE_ID, ROOT_FEED, permissionRow("open", undefined, { id: feedId("perm") })),
    before: undefined,
    click: '[data-permission="allowOnce"]',
    site: '[data-feed-row="perm"]',
  },
  {
    name: "UpdateHeldPrompt",
    rpc: "updateHeldPrompt" as const,
    response: () =>
      create(UpdateHeldPromptResponseSchema, { result: { case: "error", value: {} } }),
    arrange: (h: Harness) => h.fake.setHeld(WORKSPACE_ID, heldSection({ items: [heldPromptItem()] })),
    before: undefined,
    click: "[data-held-action='drop']",
    site: '[data-component="hold-tray"]',
  },
];

describe.each(UNSET_CAUSE_CASES)("$name's unset error cause", (testCase) => {
  it("reports a malformed view rather than drawing a refusal nobody made", async () => {
    // Arrange
    harness = await shared();
    harness.fake.answer(testCase.rpc, testCase.response());
    testCase.arrange(harness);
    await harness.settle();
    await testCase.before?.(harness);
    // Act
    await harness.click(testCase.click);
    // Assert
    expect([harness.failureArms().includes("frameUndecodable"), harness.$(`${testCase.site} .refusal`)]).toEqual([true, null]);
  });
});

describe("a response with no result arm", () => {
  it("is a malformed view rather than a refusal", async () => {
    // Arrange: `result` unset entirely — neither success nor error.
    harness = await withTopbar();
    harness.fake.answer("setModel", create(SetModelResponseSchema, {}));
    await harness.click(".topbar-model");
    // Act
    await harness.click('[data-model-option="sonnet"]');
    // Assert: a malformed frame is a machinery fault, not the daemon refusing.
    expect([harness.failureArms().includes("frameUndecodable"), harness.refusalArms()]).toEqual([true, []]);
  });
});

describe("a transport failure on a unary call", () => {
  it("draws a refusal at the call site", async () => {
    // Arrange
    harness = await withTopbar();
    harness.fake.failNext("setModel", "the daemon dropped the call");
    await harness.click(".topbar-model");
    // Act
    await harness.click('[data-model-option="sonnet"]');
    // Assert
    expect(harness.$(".topbar-model .refusal")).not.toBeNull();
  });

  it("recovers on the next click", async () => {
    // Arrange
    harness = await withTopbar();
    harness.fake.failNext("setModel", "the daemon dropped the call");
    await harness.click(".topbar-model");
    await harness.click('[data-model-option="sonnet"]');
    // Act
    await harness.click('[data-model-option="sonnet"]');
    // Assert
    expect(harness.$(".topbar-model .refusal")).toBeNull();
  });
});

describe("RequestCommandSupport", () => {
  it("echoes the refused card's own command text", async () => {
    // Arrange
    harness = await shared();
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, commandRefusedRow({ command: REFUSED_COMMAND }));
    await harness.settle();
    // Act
    await harness.click("[data-add-support]");
    // Assert
    const [request] = harness.fake.calls<{ command: string }>("requestCommandSupport");
    expect(request.command).toBe(REFUSED_COMMAND);
  });

  it("draws only a note on success, never a new surface", async () => {
    // Arrange
    harness = await shared();
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, commandRefusedRow());
    await harness.settle();
    // Act
    await harness.click("[data-add-support]");
    // Assert: the roster shows the new workspace; the card just acknowledges.
    expect(harness.row("row-1")?.querySelector("[data-support-note]")).not.toBeNull();
  });

  it("draws its refusal at the add-support button", async () => {
    // Arrange: a TYPED cause. Since landing 4 an error with no cause set is a
    // frame this build cannot read, not a refusal (see the unset-cause table).
    harness = await shared();
    harness.fake.refuse("requestCommandSupport", "unknownWorkspace");
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, commandRefusedRow());
    await harness.settle();
    // Act
    await harness.click("[data-add-support]");
    // Assert
    expect(harness.row("row-1")?.querySelector(".refusal")).not.toBeNull();
  });
});

describe("OpenInEditor", () => {
  it("draws its refusal at the link that was clicked", async () => {
    // Arrange
    harness = await shared();
    // A TYPED cause: an unset one is an unreadable frame, not a refusal.
    harness.fake.refuse("openInEditor", "unknownWorkspace");
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, activityRow(planUnit("planned")));
    await harness.settle();
    // Act
    await harness.click("[data-editor-link]");
    // Assert
    expect(harness.row("row-1")?.querySelector(".refusal")).not.toBeNull();
  });

  it("draws nothing at all on success", async () => {
    // Arrange
    harness = await shared();
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, activityRow(planUnit("planned")));
    await harness.settle();
    const before = harness.row("row-1")?.innerHTML;
    // Act
    await harness.click("[data-editor-link]");
    // Assert
    expect(harness.row("row-1")?.innerHTML).toBe(before);
  });
});

describe("a refusal is never pushed state", () => {
  it("clears when the row it belongs to is re-pushed", async () => {
    // Arrange
    harness = await shared();
    harness.fake.answer(
      "answerPermission",
      create(AnswerPermissionResponseSchema, { result: { case: "error", value: {} } }),
    );
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, permissionRow("open", undefined, { id: feedId("perm") }));
    await harness.settle();
    await harness.click('[data-permission="allowOnce"]');
    // Act: the daemon's own view of the card arrives.
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, permissionRow("allowedOnce", undefined, { id: feedId("perm") }));
    await harness.settle();
    // Assert
    expect(harness.row("perm")?.querySelector(".refusal")).toBeNull();
  });

  it("never survives into a paged history", async () => {
    // Arrange
    harness = await startHarness({
      arrange: (fake) => fake.setPage(WORKSPACE_ID, ROOT_FEED, feedPageSuccess([])),
    });
    // Assert: nothing in a cold page carries a refusal.
    expect(harness.refusalArms()).toEqual([]);
  });
});

// ---------------------------------------------------------------------------
// TYPED REFUSAL ARMS (landing 4)
//
// Every `<Rpc>Error` now carries a typed arm oneof: the four cross-cutting
// causes on every per-workspace rpc, plus per-rpc arms. An arm added to an rpc
// fails the unit table that words that rpc, which is checked against the
// schema; an rpc's FIRST own arm fails here too, until its site provokes it.
// ---------------------------------------------------------------------------

/** The four every per-workspace rpc declares. */
const CROSS_CUTTING_ARMS = [
  "unknownWorkspace",
  "workspaceRefMismatch",
  "transferringAway",
  "notYetAdopted",
] as const;

/**
 * How to provoke each rpc the app actually calls, and where its refusal must
 * land. `arrange` scripts the daemon and draws whatever the click needs.
 */
interface RefusalSite {
  name: string;
  rpc: RpcName;
  /** The selector clicked to make the call. */
  click: string;
  /** Where the refusal must be drawn. */
  site: string;
  /**
   * One of the rpc's OWN arms, which the shared hook cannot word: provoking it
   * proves the control clicked was handed a wording for it. That the wording is
   * its own rpc's, arm by arm, is the unit suites'. Absent only for an rpc that
   * declares none.
   */
  ownArm?: string;
  /**
   * The one site of its page surface where the arms that move the page are
   * provoked: each boots a page of its own, and what a move does to a refusal
   * already drawn is the surface's, not the control's.
   */
  movesPage?: true;
  /** Put the app in a state where `click` exists. */
  arrange?(h: Harness): void | Promise<void>;
  /** Extra steps between arrange and the click. */
  before?(h: Harness): Promise<void>;
}

const REFUSAL_SITES: RefusalSite[] = [
  {
    name: "SubmitPrompt",
    rpc: "submitPrompt",
    ownArm: "noSession",
    movesPage: true,
    click: "[data-composer-send]",
    site: '[data-component="composer"]',
    before: async (h) => {
      const input = h.$('[data-component="composer"] textarea') as HTMLTextAreaElement;
      input.value = "a prompt";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      await h.settle();
    },
  },
  {
    name: "Interrupt",
    rpc: "interrupt",
    ownArm: "noSession",
    movesPage: true,
    click: "[data-interrupt]",
    site: '[data-component="footer"]',
    arrange: (h) => h.fake.setFooter(WORKSPACE_ID, footerView({ status: "working" })),
  },
  {
    name: "AnswerPermission",
    rpc: "answerPermission",
    ownArm: "askNotStanding",
    movesPage: true,
    click: '[data-permission="allowOnce"]',
    site: '[data-feed-row="perm"]',
    arrange: (h) =>
      h.fake.pushRow(WORKSPACE_ID, ROOT_FEED, permissionRow("open", undefined, { id: feedId("perm") })),
  },
  {
    name: "UpdateQuestionDraft",
    rpc: "updateQuestionDraft",
    ownArm: "askNotStanding",
    click: `[data-question-option="${QUESTION_ONE.options[0]}"]`,
    site: '[data-feed-row="ask"]',
    arrange: (h) => h.fake.pushRow(WORKSPACE_ID, ROOT_FEED, questionRow("open", { id: feedId("ask") })),
  },
  {
    name: "AnswerColdGate",
    rpc: "answerColdGate",
    ownArm: "noColdGate",
    click: '[data-cold-gate="pay"]',
    site: '[data-feed-row="gate"]',
    arrange: (h) =>
      h.fake.pushRow(WORKSPACE_ID, ROOT_FEED, coldGateStandingRow(undefined, { id: feedId("gate") })),
  },
  {
    name: "UpdateHeldPrompt",
    rpc: "updateHeldPrompt",
    ownArm: "noSuchHold",
    movesPage: true,
    click: '[data-held-action="drop"]',
    site: '[data-component="hold-tray"]',
    arrange: (h) => h.fake.setHeld(WORKSPACE_ID, heldSection({ items: [heldPromptItem()] })),
  },
  {
    name: "AnswerMergeQueueOffer",
    rpc: "answerMergeQueueOffer",
    ownArm: "noOfferStanding",
    click: '[data-offer-decision="cancel"]',
    site: "[data-merge-queue-offer]",
    arrange: (h) => h.fake.pushRow(WORKSPACE_ID, ROOT_FEED, mergeQueueOfferRow()),
  },
  {
    name: "KillWorkspace",
    rpc: "killWorkspace",
    click: `[data-roster-row="${WORKSPACE_ID}"] [data-verb="kill"]`,
    site: `[data-roster-row="${WORKSPACE_ID}"]`,
    arrange: (h) => h.fake.setRoster(roster({ rows: [rosterRow({ id: WORKSPACE_ID })] })),
  },
  {
    name: "FinishWorkspace (land)",
    rpc: "finishWorkspace",
    ownArm: "alreadyQueued",
    movesPage: true,
    click: `[data-roster-row="${WORKSPACE_ID}"] [data-verb="land"]`,
    site: `[data-roster-row="${WORKSPACE_ID}"]`,
    arrange: (h) => h.fake.setRoster(roster({ rows: [rosterRow({ id: WORKSPACE_ID })] })),
  },
  {
    name: "FinishWorkspace (delivered)",
    rpc: "finishWorkspace",
    ownArm: "blocked",
    click: `[data-roster-row="${WORKSPACE_ID}"] [data-verb="finish"][data-outcome="delivered"]`,
    site: `[data-roster-row="${WORKSPACE_ID}"]`,
    arrange: (h) => h.fake.setRoster(roster({ rows: [rosterRow({ id: WORKSPACE_ID })] })),
  },
  {
    name: "RestartWorkspace",
    rpc: "restartWorkspace",
    ownArm: "relaunchFailed",
    click: `[data-roster-row="${WORKSPACE_ID}"] [data-verb="restart"]`,
    site: `[data-roster-row="${WORKSPACE_ID}"]`,
    arrange: (h) => h.fake.setRoster(roster({ rows: [rosterRow({ id: WORKSPACE_ID })] })),
  },
  {
    name: "OpenWorkspace",
    rpc: "openWorkspace",
    ownArm: "spawnFailed",
    click: `[data-roster-row="${WORKSPACE_ID}"] [data-verb="open"]`,
    site: `[data-roster-row="${WORKSPACE_ID}"]`,
    arrange: (h) => h.fake.setRoster(roster({ rows: [rosterRow({ id: WORKSPACE_ID })] })),
  },
  {
    name: "SetWorkspacePriority",
    rpc: "setWorkspacePriority",
    click: `[data-roster-row="${WORKSPACE_ID}"] [data-verb="priority"]`,
    site: `[data-roster-row="${WORKSPACE_ID}"]`,
    arrange: (h) => h.fake.setRoster(roster({ rows: [rosterRow({ id: WORKSPACE_ID })] })),
  },
  {
    name: "SelectInEditor",
    rpc: "selectInEditor",
    click: `[data-roster-row="${WORKSPACE_ID}"] [data-select]`,
    site: `[data-roster-row="${WORKSPACE_ID}"]`,
    arrange: (h) => h.fake.setRoster(roster({ rows: [rosterRow({ id: WORKSPACE_ID })] })),
  },
  {
    name: "SetModel",
    rpc: "setModel",
    ownArm: "notInCatalog",
    movesPage: true,
    click: '[data-model-option="sonnet"]',
    site: ".topbar-model",
    arrange: (h) => h.fake.setTopbar(WORKSPACE_ID, topbarView()),
    before: async (h) => h.click(".topbar-model"),
  },
  {
    name: "SetPermissionMode",
    rpc: "setPermissionMode",
    ownArm: "modeNotServed",
    click: '[data-mode-option="plan"]',
    site: ".topbar-mode",
    arrange: (h) => h.fake.setTopbar(WORKSPACE_ID, topbarView()),
    before: async (h) => h.click(".topbar-mode"),
  },
  {
    // THE PICK IS WHAT OPENS THE LOGIN, and the cell is where its refusal
    // lands. The account cell's own click opens the options dropdown (owner
    // ruling, 2026-09-13, `src/topbar/account.ts`); picking a root with no
    // login succeeds and the client opens OpenLogin behind it, with the CELL
    // as the control it passes — so the refusal draws on
    // `.topbar-account-cell`, the element the reveal hangs under.
    name: "OpenLogin",
    rpc: "openLogin",
    ownArm: "spawnFailed",
    click: `[data-account-option="${ACCOUNT_CONFIG_DIR}"]`,
    site: ".topbar-account-cell",
    arrange: (h) => h.fake.setTopbar(WORKSPACE_ID, topbarView({ account: "loggedOut" })),
    before: async (h) => {
      await h.click(".topbar-account");
    },
  },
  {
    // SelectAccount's own refusals draw at the same cell, for the same reason.
    name: "SelectAccount",
    rpc: "selectAccount",
    ownArm: "unknownAccount",
    click: `[data-account-option="${ACCOUNT_CONFIG_DIR}"]`,
    site: ".topbar-account-cell",
    arrange: (h) => h.fake.setTopbar(WORKSPACE_ID, topbarView({ account: "loggedOut" })),
    before: async (h) => {
      await h.click(".topbar-account");
    },
  },
  {
    name: "OpenExternal",
    rpc: "openExternal",
    ownArm: "noBrowserConfigured",
    click: "[data-external-link]",
    site: '[data-feed-row="row-1"]',
    arrange: (h) => h.fake.pushRow(WORKSPACE_ID, ROOT_FEED, activityRow(artifactUnit("published"))),
  },
  {
    name: "OpenInEditor",
    rpc: "openInEditor",
    ownArm: "pathEscapesWorkspace",
    click: "[data-editor-link]",
    site: '[data-feed-row="row-1"]',
    arrange: (h) => h.fake.pushRow(WORKSPACE_ID, ROOT_FEED, activityRow(planUnit("planned"))),
  },
  {
    name: "SelectInEditor",
    rpc: "selectInEditor",
    click: '[data-roster-row="ws-other"] [data-select]',
    site: '[data-roster-row="ws-other"]',
    arrange: (h) => h.fake.setRoster(roster({ rows: [rosterRow({ id: "ws-other" })] })),
  },
  {
    name: "RequestCommandSupport",
    rpc: "requestCommandSupport",
    ownArm: "blankCommand",
    click: "[data-add-support]",
    site: '[data-feed-row="row-1"]',
    arrange: (h) => h.fake.pushRow(WORKSPACE_ID, ROOT_FEED, commandRefusedRow()),
  },
];

/**
 * The arms that move the page itself: `transferring_away` hands it to the
 * successor daemon, and `not_yet_adopted` sends it back to adoption. A case
 * provoking one is about the page's own lifecycle, so it boots a FRESH app.
 */
const PAGE_LIFECYCLE_ARMS: ReadonlySet<string> = new Set(["transferringAway", "notYetAdopted"]);

/** Script the refusal, put the app in reach of the control, and click. */
async function provoke(testCase: RefusalSite, arm: string): Promise<Harness> {
  const h = PAGE_LIFECYCLE_ARMS.has(arm) ? await startHarness({ composer: true }) : await shared();
  if (!shared.owns(h)) await h.fake.awaitStream("watchFeed");
  // A `transferring_away` refusal starts the page's in-place adoption
  // (lifecycle.ts `adoptInPlace`). Adopted on another build, the page goes
  // quiet and nothing redraws over the refusal these cases read; the re-homed
  // page is lifecycle.integration.test.ts's.
  if (arm === "transferringAway") {
    h.fake.answer(
      "adoptWebWorkspace",
      create(AdoptWebWorkspaceResponseSchema, {
        result: { case: "success", value: { page: { kind: { case: "agent", value: {} } }, webappBuild: "another-build" } },
      }),
    );
  }
  h.fake.refuse(testCase.rpc, arm);
  await testCase.arrange?.(h);
  await h.settle();
  await testCase.before?.(h);
  await h.click(testCase.click);
  return h;
}

/**
 * The `movesPage` site whose verb the sidebar runs (`sidebar/verbs.ts` runVerb):
 * a `not_yet_adopted` there is a HANDOVER, routed to the daemon that serves the
 * workspace (or waited out), and never drawn as a refusal at the control.
 */
const SIDEBAR_VERB_RPC: RpcName = "finishWorkspace";

/** RPC's own arms a control of this page draws: every one but the cross-cutting four and the two below. */
function ownDrawnArms(rpc: RpcName): string[] {
  return userRefusalArms(rpc, refusalArmsOf(rpc))
    .filter((arm) => !(CROSS_CUTTING_ARMS as readonly string[]).includes(arm))
    // `link_unresolved` is drawn nowhere by this page: the daemon publishes
    // the footer line and asks the question in the conversation.
    .filter((arm) => arm !== "linkUnresolved")
    // SelectInEditor's expected answers are not refusals; pinned below.
    .filter((arm) => rpc !== "selectInEditor" || SELECT_WORKSPACE_EXPECTED_ARMS[arm] === undefined);
}

/*
 * EVERY ARM IS DRAWN BY THE UNIT SUITES, off the schema, at the module that
 * words it (test/sidebar/verbs, test/link, test/composer/composer, the
 * topbar's, the login's, the tray's and the ask cards' own). What only the
 * whole app proves is that each CONTROL is wired to its wording, so each is
 * clicked against one shared arm and one of its own.
 */
describe.each(REFUSAL_SITES)("$name's typed refusals", (testCase) => {
  it("declares the four cross-cutting arms on its error", () => {
    // Assert: read off the descriptor, so a dropped arm fails here.
    expect(refusalArmsOf(testCase.rpc)).toEqual(expect.arrayContaining([...CROSS_CUTTING_ARMS]));
  });

  it("names an own arm exactly when its error declares one", () => {
    // Assert: an rpc that gains its first own arm fails here until its site provokes one.
    const own = ownDrawnArms(testCase.rpc);
    expect(testCase.ownArm === undefined ? own : own.includes(testCase.ownArm)).toEqual(
      testCase.ownArm === undefined ? [] : true,
    );
  });

  it("draws a shared arm at its call site alone, with the fact the arm carries", async () => {
    // Arrange / Act
    harness = await provoke(testCase, "workspaceRefMismatch");
    // Assert: exactly one refusal stands, and it is the one at the call site.
    expect([
      harness.$(`${testCase.site} .refusal[data-arm="workspaceRefMismatch"]`)?.textContent,
      harness.refusalArms(),
    ]).toEqual([expect.stringContaining(REFUSAL_FACTS.registryDir), ["workspaceRefMismatch"]]);
  });

  it.runIf(testCase.ownArm !== undefined)("draws an arm of its own at its call site", async () => {
    // Arrange / Act
    harness = await provoke(testCase, testCase.ownArm!);
    // Assert
    expect(harness.$(`${testCase.site} .refusal[data-arm="${testCase.ownArm}"]`)).not.toBeNull();
  });
});

describe("SelectInEditor's standing_down arm", () => {
  it("draws nothing at the row, the next daemon taking the selection", async () => {
    // Arrange / Act
    const site = REFUSAL_SITES.find((s) => s.rpc === "selectInEditor")!;
    harness = await provoke(site, "standingDown");
    // Assert
    expect(harness.$(`${site.site} .refusal`)).toBeNull();
  });
});

describe("OpenInEditor's link_unresolved arm", () => {
  it("draws nothing at the link, the daemon speaking for it", async () => {
    // Arrange / Act
    harness = await provoke(REFUSAL_SITES.find((s) => s.rpc === "openInEditor")!, "linkUnresolved");
    // Assert
    expect(harness.$('[data-feed-row="row-1"] .refusal')).toBeNull();
  });
});

describe("AdoptWebWorkspace's refusals", () => {
  /**
   * ADOPTION HAPPENS ONCE, AT BOOT, on the daemon the page was addressed to
   * (project lead's CONFIRMED SEQUENCE in the lifecycle brief). This block used
   * to arrange a SECOND daemon and refuse the adoption there, which was the
   * retired redial path — the webapp never dials a successor.
   *
   * The refusal has no clicked control, so it is machinery failing rather than
   * a user's click: `controlPlaneFailed` is filed, and the boot throws so no
   * view is ever mounted over a workspace this page could not adopt. The
   * `notYetAdopted` arm is the RETRY arm and never reaches this path; its
   * backoff and its budget are covered under fake timers in
   * test/lifecycle/lifecycle.test.ts.
   */
  // `transferringAway` at boot is not terminal either: the call reached the
  // daemon its workspace left before that daemon forwards there, so the boot
  // retries it as it retries `notYetAdopted` (lifecycle.ts, `classifyAdoptionRefusal`;
  // covered under fake timers in test/lifecycle/lifecycle.test.ts).
  const TERMINAL_ARMS = CROSS_CUTTING_ARMS.filter(
    (arm) => arm !== "notYetAdopted" && arm !== "transferringAway",
  );

  describe.each(TERMINAL_ARMS)("the %s arm", (arm) => {
    let filed: string[] = [];
    let boot: Promise<Harness>;
    beforeAll(async () => {
      resetPageState();
      boot = startHarness({ arrange: (fake) => fake.refuse("adoptWebWorkspace", arm) });
      await boot.catch(() => undefined);
      filed = filedFailureArms();
    });

    it("throws out of the boot", async () => {
      // Assert
      await expect(boot).rejects.toThrow();
    });

    it("is reported as a client-local failure", () => {
      // Assert
      expect(filed).toContain("controlPlaneFailed");
    });

    it("fails the boot", () => {
      // Assert
      expect(filed).toContain("bootFailed");
    });
  });
});

// ---------------------------------------------------------------------------
// A BUBBLE COMPOSER'S REFUSAL IS THE BUBBLE'S (audit 1, item 8)
//
// "EVERY CLICK IS AN RPC, and its refusal renders AT the clicked control." A
// bubble composer is a control inside a row, so its refusal belongs inside that
// row — drawing it at the root composer would tell a reader their ROOT prompt
// was refused, which is a different fact about a different submission.
// ---------------------------------------------------------------------------

describe("a bubble composer's refusal", () => {
  it("draws the refusal inside the bubble alone, its text kept", async () => {
    // Arrange: expand a bubble and type into ITS box, against a refusing daemon.
    harness = await shared();
    harness.fake.setPage(WORKSPACE_ID, "bubble", feedPageSuccess([]));
    harness.fake.pushRow(WORKSPACE_ID, ROOT_FEED, activityRow(subagentUnit("live"), { id: feedId("bubble") }));
    await harness.settle();
    await harness.click('[data-feed-row="bubble"] [data-expand]');
    harness.fake.refuse("submitPrompt", "noSession");
    // Act
    await submit(harness, '[data-feed-row="bubble"]', "into the bubble");
    // Assert
    expect([
      harness.$('[data-feed-row="bubble"] .composer-refusal')?.dataset.arm,
      harness.shell.composer.querySelector(":scope > .composer-box .composer-refusal"),
      harness.refusalArms(),
      (harness.$('[data-feed-row="bubble"] textarea') as HTMLTextAreaElement).value,
    ]).toEqual(["noSession", null, ["noSession"], "into the bubble"]);
  });
});

// ---------------------------------------------------------------------------
// THE NEW-SUBSECTION POPUP (zettel.v1.ArrangeSidebar)
//
// The repository section's "+" names a new subsection, and a refusal is drawn
// at the popup that asked. Every arm's wording is test/sidebar/arrange's.
// ---------------------------------------------------------------------------

describe("the new-subsection popup", () => {
  /** Open the "+" popup in the repository section and type a name. */
  const openPopup = async (refusal?: string): Promise<void> => {
    harness = await withOwnRow();
    if (refusal !== undefined) harness.fake.refuse("arrangeSidebar", refusal);
    await harness.click(".repo-section .sb-add");
    const name = harness.$("[data-subsection-popup] [data-subsection-name]") as HTMLInputElement;
    name.value = "later";
  };

  it("creates a subsection in the section's own repository", async () => {
    // Arrange
    await openPopup();
    // Act
    await harness.click("[data-subsection-submit]");
    // Assert
    const [request] = harness.fake.calls<{ change: { case?: string; value?: { repository?: { id: string }; name?: string } } }>(
      "arrangeSidebar",
    );
    expect([request.change.case, request.change.value?.repository?.id, request.change.value?.name]).toEqual([
      "createSubsection",
      "repo-1",
      "later",
    ]);
  });

  it.each(["workspaceRefMismatch", "blankName"])("draws the %s arm at the popup, kept open", async (arm) => {
    // Arrange
    await openPopup(arm);
    // Act
    await harness.click("[data-subsection-submit]");
    // Assert
    expect(harness.$(`[data-subsection-popup] .refusal[data-arm="${arm}"]`)).not.toBeNull();
  });

  it("closes the popup on a success", async () => {
    // Arrange: the new subsection arrives on the roster push.
    await openPopup();
    // Act
    await harness.click("[data-subsection-submit]");
    // Assert
    expect(harness.$("[data-subsection-popup]")).toBeNull();
  });
});


// ---------------------------------------------------------------------------
// THE WORKSPACE RENAME POPUP (zettel.v1.SetWorkspaceName)
//
// A double-click on a row's name renames the workspace, and a refusal is drawn
// at the popup that asked. Every arm's wording is test/sidebar/rename's.
// ---------------------------------------------------------------------------

describe("the workspace rename popup", () => {
  /** Double-click the row's name and type a new one. */
  const openPopup = async (refusal?: string): Promise<void> => {
    harness = await withOwnRow();
    if (refusal !== undefined) harness.fake.refuse("setWorkspaceName", refusal);
    harness.$(`[data-roster-row="${WORKSPACE_ID}"] .name`)?.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    const name = harness.$("[data-workspace-popup] [data-workspace-name]") as HTMLInputElement;
    name.value = "better-name";
  };

  it("renames the row's workspace", async () => {
    // Arrange
    await openPopup();
    // Act
    await harness.click("[data-workspace-submit]");
    // Assert
    const [request] = harness.fake.calls<{ workspace?: { id: string }; name?: string }>("setWorkspaceName");
    expect([request.workspace?.id, request.name, harness.$("[data-workspace-popup]")]).toEqual([WORKSPACE_ID, "better-name", null]);
  });

  it.each(["workspaceRefMismatch", "branchExists"])("draws the %s arm at the popup", async (arm) => {
    // Arrange
    await openPopup(arm);
    // Act
    await harness.click("[data-workspace-submit]");
    // Assert
    expect(harness.$(`[data-workspace-popup] .refusal[data-arm="${arm}"]`)).not.toBeNull();
  });
});

// ---------------------------------------------------------------------------
// THE ARMS THAT MOVE THE PAGE, LAST. Each act boots its own page, which
// displaces the file's shared one, so they stand after every case that shares
// it: between them, the shared page would be mounted again for each site.
// One site of each surface provokes them (`RefusalSite.movesPage`).
// ---------------------------------------------------------------------------

describe.each(REFUSAL_SITES.filter((site) => site.movesPage))("$name's refusals that move the page", (testCase) => {
  describe("transferringAway", () => {
    const page = actOnce(() => provoke(testCase, "transferringAway"));

    it("draws the transferringAway arm at its call site", () => {
      // Assert
      expect(page().$(`${testCase.site} .refusal[data-arm="transferringAway"]`)).not.toBeNull();
    });

    it("draws the address the transferring-away arm carries", () => {
      // Assert
      expect(page().$(`${testCase.site} .refusal`)?.textContent).toContain(REFUSAL_FACTS.address);
    });
  });

  it.runIf(testCase.rpc !== SIDEBAR_VERB_RPC)("draws the notYetAdopted arm at its call site", async () => {
    // Arrange / Act
    harness = await provoke(testCase, "notYetAdopted");
    // Assert
    expect(harness.$(`${testCase.site} .refusal[data-arm="notYetAdopted"]`)).not.toBeNull();
  });

  it.runIf(testCase.rpc === SIDEBAR_VERB_RPC)("draws nothing at its call site for a handover", async () => {
    // Arrange / Act
    harness = await provoke(testCase, "notYetAdopted");
    // Assert
    expect(harness.refusalArms()).toEqual([]);
  });
});
