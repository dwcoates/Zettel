# Webapp

The webview zettel serves: a TypeScript SPA that speaks generated Connect
clients to the daemon and renders server-resolved views. It derives nothing.
Where the daemon composed a sentence, the webapp draws the sentence.

## Layout

```
index.html                the SHELL: mount points by id, nothing else
src/main.ts               THE BOOT: builds the context, then mounts everything
src/shell.ts              resolves the shell's ids once, fails loudly by name
src/rpc/                  the contract layer, imported by every component
  transport | client        Connect over binary protobuf
  streams | unary           watchStream (standing streams) and callUnary
  strict | malformed        assertNoUnknownFields, requireCase, MalformedView
  context                   AppContext: client, workspace, ticker, failures
  refusal | refuse          the ONE refusal hook (see "Standing rules")
  guard                     guardMalformed: the ONE fire-and-forget click guard
  moved                     the page-wide "workspace moved" signal registry
  page-address | workspace-ref   ?workspace=<id>&dir=<dir>&log_level=<level>[&composer=1]
src/format.ts             the ONE client-side token formatter
src/clock.ts src/duration.ts   the shared ticker and its formatters
src/work-ledger.ts        what the main thread ran, by cause (see "The seams")
src/frame.ts src/timers.ts src/every.ts   the named frame and timer seams
src/vocab.ts              typed accessors over src/proto/vocab/*.json
src/log.ts                the canonical logging API
src/uncaught-errors.ts    the record of an error or rejection nothing caught
src/link.ts               renderExternalLink / renderEditorLink / renderMergeTestLogLink
src/bubble/               THE ONE BUBBLE: draw (drawBubble, the spec) and body (the pipeline)
src/feed/                 the feed mechanism (feed, feed-view, bubble, rows)
  renderers.ts              THE SEAM
  row-renderers.ts          createRowRenderers: the registry
  cards/ asks/ merge/       the fifteen row renderers
src/footer/ src/topbar/ src/sidebar/ src/held/ src/composer/ src/panels/
src/login/ src/lifecycle/ src/failure/      the remaining components
src/news-digest/          the daily Claude news digest overlay over the feed
test/                     one test file per source module, mirroring src/
test/integration/         the whole app under jsdom against a fake daemon
rules/                    the rule tests (the webapp-rules suite), mirroring test/
```

## Mount order (src/main.ts, mirrored by test/integration/harness.ts)

1. `shellElements(document)` — a broken shell fails here, by id.
2. the page address, then the transport, the client, the client-local
   failures (`createLocalFailures`) and the topbar's MOUNT, before any stream
   exists, so a boot failure has a failure sink to be filed in.
3. the logger, bound to this page's identity and configured from the page's
   `log_level` boot parameter.
4. `adoptAtBoot(ctx)` — BEFORE any view stream. A joining daemon refuses every
   per-workspace rpc with `not_yet_adopted` until its rendezvous finishes, so
   adopting first turns a race into a wait. A terminal refusal throws
   `AdoptionFailed`, which the boot mints as `boot_failed`. A page moving in
   place (`adoptInPlace`) runs the same loop, and also asks again after a call
   that failed at the transport, which a boot fails on.
5. the mounts, in index.html's own top-to-bottom order, with two forced
   exceptions: the login overlay precedes the topbar's `watch` (whose account
   control opens it), and the feed precedes the footer (whose jump rows reveal
   rows). sidebar, topbar `watch`, feed (with its held section), footer, composer (dev mode
   only), login overlay, lifecycle. The news digest overlay is mounted with the
   lifecycle (just before it), because the lifecycle's `WatchDaemon` stream is
   what carries its `news_digest` standing.

   A page IN THE WEBHOST mounts no sidebar: the sidebar is a web view of its
   own (src/host/sidebar-page.ts), the page's sidebar column stays hidden and
   takes no width, and the feed returns to its tail when the webhost shows the
   page (src/host/shown-edge.ts). A page on its own (dev mode, the suites)
   still mounts its own sidebar.

## Emacs's two web views: the webhost and the sidebar

Emacs shows two web views (owner request, 2026-10-31): the sidebar in a
full-height window at the frame's left edge, and beside it the webhost over the
composer. On the NS port one web view shows in one window only, so the two are
separate documents of the same bundle, each started through
`startWebhostDocument` (src/host/document.ts): its own daemon connection on the
host origin, its own page stream (`WatchPage`, no workspace, stating its
build and the host's reload generation, read off its URL's `reload`
parameter by `readReloadGeneration`), and records logged as `ClientLogRequest.source.webhost` (filed in the
daemon's central log) that name the document (`webhost_document`: `host` or
`sidebar`).

- The webhost (src/host/, `?host=1`) holds every workspace page as an iframe
  and draws, from its own services (src/host/services.ts), the shown
  workspace's cold gate and a held-back page's load button. It watches the
  roster for the gates; its own failures are filed in its own failure sink.
- The sidebar page (src/host/sidebar-page.ts, `?sidebar=1`) draws the sidebar
  ONCE, filling its window. Emacs reaches it through `window.zettelSidebar`
  (`markShown`, `setDaemon`, `setLogLevel`, `focusMoved`), as it reaches the
  webhost. Its own warnings and errors are listed behind the rail's version,
  which is tinted by them (src/sidebar/notices.ts).

A page that moves to another daemon moves both with it (src/emacs/lisp/webhost.el
`zettel-workspace-webhost-reload-page`, src/emacs/lisp/sidebar-view.el). Why one sidebar: one
copy cannot be stale on a switch, and it was 91% of every page's elements and
drawn in every page (docs/investigations/2026-10-13-page-cost-by-component.md).

## A hidden page takes a page-wide change late

Every open page hears a change all of them take (the feed text zoom, the
workspace mention targets), and nearly none of them is on screen. The page the
host shows takes it at once. A page the host does not show keeps only the
newest value and takes it when it is shown, in the same task, so its first
frame already draws it. The text scales (src/text-scale.ts) wait for the show
alone; a value that costs the show anything also lands a moment after it
arrives, through `newestWhileUnshown` (src/newest-while-unshown.ts), whose first
user is the mention targets (src/feed/workspace-mentions.ts).

## The seams

- **`RowRenderers` (src/feed/renderers.ts).** The feed mechanism and the cards
  meet here and nowhere else. `createRowRenderers(ctx)`
  (src/feed/row-renderers.ts) is the ONE place the fifteen keys are filled in;
  `main.ts` and the integration harness both call exactly it. A key added to
  the interface and not to the assembler does not compile. The assembler is
  its own module because it alone imports the cards: every card imports the
  seam, so a seam that imported the cards would be an import cycle.
- **The composer gate.** `footer.onStatus` drives `ComposerGate`: closed on
  `merging`, `closing` and `disconnected` (R7), and the reason shown is the
  FOOTER's own status word, never a second vocabulary for the same three states.
- **`workspaceMoved` (src/rpc/moved.ts).** `startLifecycle` registers the page's
  move handler; the refusal hook raises the signal by name. The registry lives
  in the rpc layer so a refusal can reach the mounted banner without the rpc
  layer importing a component.
- **The failure sink.** `createLocalFailures` IS the `FailureSink` every layer
  reports through. It records each failure at ERROR with its arm's evidence,
  and relays the ones about the page's link to the footer as cards; no surface
  lists them (the topbar draws no warnings).
- **The work ledger (src/work-ledger.ts).** Every piece of main-thread work the
  page starts is noted with its cause, so a stall says what held the page. The
  seams note it, and take the NAME the stall's record shows:
  - an animation frame through `pageFrame(name)` or `viewFrame(view, name)`;
  - a timer through `pageTimers(name)`, `pageInterval(name)` or `pageAfter(name)`;
  - an observer's callback wrapped in `asWork("observer", name, fn)`;
  - a stream's frames, a unary answer and the editor's calls by their own
    layers (`rpc/streams.ts`, `rpc/unary.ts`, `host/answers.ts`), and the page's
    boot by its phases (`page-start.ts`).

  A raw `requestAnimationFrame`, `setTimeout`, `setInterval` or observer callback
  fails `rules/frame.rules.test.ts` or `rules/work-ledger.rules.test.ts`.
  `render-probe.ts` adds the engine's own rendering after work that may have
  drawn, once the work's own microtasks are over.
  The readers are `page.stall` (page-stall-probe.ts), `webhost.stall`
  (host/load-census.ts) and the `page_stall` metric's culprit
  (page-stall-culprit.ts).
- **The ticker.** One `Ticker` on the context; every clock subscribes to it.

## DOM hooks

The stable attributes the integration suite targets are specified in
`docs/archive/overhaul/reports/webapp-briefs/WEBAPP-AGENT-PREAMBLE.md`, sections 5 and
5b. That list is the contract: use exactly those names, add nothing, rename
nothing. Values are generated oneof CASE names (lowerCamel) unless stated.

Attributes added by a LANDING after that list was written are recorded here,
and are contract on the same terms:

| attribute | on | values | landing |
|---|---|---|---|
| `data-delivery` | RETIRED (owner ruling, 2026-10-14): the agent-prompt row's header strip is the address alone, and no `FeedAgentPrompt.delivery` arm is drawn | — | 10, `refused` 14, retired 2026-10-14 |
| `.refused` class + `.prompt-refusal-reason` | RETIRED with `data-delivery` (owner ruling, 2026-10-14) | — | 14, retired 2026-10-14 |
| `data-question-tabs` / `data-question-tab` / `data-question-panel` / `data-answered` / `data-question-confirm` / `data-question-typed` | the STANDING question card (src/feed/asks/question.ts), a `.tool-card` since 2026-10-11: its tab strip (a `.feed-tab-strip`, drawn for a batch of two or more), each tab (the shared `.feed-group-tab`, src/feed/tabs.ts), each question's panel, the daemon's answered flag on a tab and a panel, a multi-select's confirm control, and the line drawing what was typed in the editor | tab and panel: the question's 0-based index; `data-answered`: `true` \| `false` (`FeedQuestionDraft.answered`); every click is an `UpdateQuestionDraft` and the shown panel is the daemon's `FeedQuestionOpen.active`. `[data-question-option]` is now a `.q-opt` control, `.selected` and `aria-pressed` when the draft holds it. `[data-question-other]` and `[data-question-submit]` are RETIRED: a typed answer is an Emacs send (`SubmitPromptAskAnswered`) and the daemon delivers the batch once every question is answered | question/permission input in Emacs, 2026-10-11 |
| `data-ask-hint` | the `.ask-hint` line under a STANDING permission or question card's controls | — (says a deny's reason, or a question's own answer, is typed in Emacs and sent). `[data-permission-reason]` is RETIRED with the card's text field; the permission card is a `.tool-card` whose `.tool-name` is the `.perm-headline` and whose `.tool-head` holds the `.perm-waiting` clock | question/permission input in Emacs, 2026-10-11 |
| `data-permission-number` | the `.perm-number` numeral inside each STANDING permission card's `.perm-button`, before its `.perm-label` | the button's 1-based number in drawn order (`zettel.v1.HostAskPermission`): `allowOnce` 1, `allowStanding` 2 when offered, `deny` last | numbered answers from the Emacs composer, 2026-10-16 |
| `data-permission-verdict` | the answered permission card's `.perm-verdict` | the `FeedPermissionAnswered.answer` case, `deniedUndecidable` included | 10 |
| `data-query-cause` | RETIRED with the ended-turn bubble (owner ruling, 2026-10-06): a query death's cause is the outcome marker's expansion line `data-line="what-died"`, and what it threw `data-line="thrown"` | — | 10, retired 2026-10-06 |
| `.outcome-marker` + `data-outcome-marker` / `data-family` / `data-expanded` | THE OUTCOME MARKER (src/feed/marker.ts): a turn ending's (inside `.turn-ended`), a user denial's (inside `.perm-verdict`), a broken plan's (inside `.plan-failed`) and a failed compaction's (inside `.sep-compaction-failed`, with no divider) | the `FeedOutcomeMarker.family` case: `neutral` \| `vendorFault` \| `zettelFault`; the root also wears that family's `.tone-<color>` (render-colors.json#feed_outcome_marker); `data-expanded` while a fault's expansion is open. Inside: `.outcome-marker-pill` (a control with `aria-expanded` on a fault, a plain span on a neutral marker), `.outcome-marker-glyph[data-glyph]` (`stop` \| `diamond` \| `cross`), `.outcome-marker-label`, `.outcome-marker-detail`, `.outcome-marker-chevron` (faults only), and `.outcome-marker-expansion` holding `.outcome-marker-line[data-line]` (`time` \| `error-type` \| `message` \| `retries` \| `retry` \| `model` \| `account` \| `what-died` \| `thrown` \| `restarted`) and `.outcome-marker-action[data-action]` (`sign-in` \| `resend`; a resend's refusal is a `.refusal[data-arm]` beside it, an accepted one wears `data-resent`) | owner ruling, 2026-10-06 |
| `data-wave` | RETIRED (owner ruling, 2026-10-26): the prompt bubble runs no animation, in flight or not, so its thinking wave, the marker it keyed on, and the hidden-page driver that hand-painted it are gone | — | int-fix-bubble-wave, retired 2026-10-26 |
| `data-attention` | the cold gate row the model picker routed to | `coldGate` | 10 |
| `data-footer-notice` | the footer notice drawn when no cold gate row is on the page | `coldGate` | 10 |
| `.held-right` class | every held-prompt card in the feed's held section | — (the rail: a held prompt hangs where the `.bubble.user` it will become hangs) | owner ruling 1, 2026-09-13 |
| `.ws.open` class | a sidebar row whose detail panel is showing | — (there is NO chevron: the row opens its own panel on hover after `HOVER_OPEN_DELAY_MS` and closes it `HOVER_CLOSE_GRACE_MS` after the pointer leaves BOTH the row and the panel; keyboard focus opens it at once) | owner ruling, 2026-09-14 |
| `data-client-verdict` | the `.pfooter` dock, while a client link verdict stands | the verdict's kind (`unary_transport`, `stream_ended`, `subscription_source_ended`, `unsubscribe_failed`, `client_log_failed`, `daemon_unreachable_card`, `frame_undecodable_card`, `feed_not_tailing`) — absent whenever the daemon's pushed view is the one drawn | webapp/footer-client-states |
| `data-cold-gate-progress` | the cold-gate card's progress slot, inside `.hibernation-actions` | — (empty and `hidden` unless an answer is in flight AND the footer view carries a `compaction` activity; its text is the daemon's own line, verbatim) | cold-gate feedback, 2026-09-14 |
| `data-status-wave` | the `.footer-status` cell whose arm means PROGRESS | `progress` (absent on every other status, and on the client's own composed disconnected strip); the word is then per-letter `.pfooter-wave-letter` spans inside one `.pfooter-status-word` | webapp/footer-status-wave |
| `.topbar-account-cell` class | the strip's first cell, wrapping the connectivity glyph and the account chip in that order | — (the pair is one element, and it is the session-line reveal's anchor) | owner ruling 3, 2026-09-13 |
| `data-reveal="zettel-workspace-session"` + `data-began` / `.topbar-session-duration` | the connectivity glyph's dropdown (src/topbar/session.ts), anchored on the `.topbar-connectivity` glyph itself (`data-reveal-anchor="zettel-workspace-session"`), whose click stops at the glyph so the account cell's options do not also open; its rows are `.topbar-session-row`s (`.topbar-session-label`, `.topbar-session-value`) sharing the token breakdown's row rules | `data-began`: `login` \| `editorStart`; the duration row's value is `formatTickedAge` of the reader's now against `started_at_ms`, ticked by the shared ticker; it is the dropdown's only row (the vendor traffic row was removed, owner ruling 2026-10-06). A connectivity indicator carrying NO session binds nothing: the glyph is unmarked and its click opens the account options, as before | session-traffic, owner ruling 2026-10-06 |
| `data-reviving` + `.reviving` class | the sidebar `.ws` row (`data-reviving`) and its `.name` (`.reviving`), while the row carries `RosterRowReviving` | `true` — absent once the daemon drops the marker (the revival ended, success or failure). The name wears the subtle `ws-revive-shimmer` ripple, phase-continued across redraws and workspace switches by the rail's wall-clock seek (src/sidebar/wall-phase.ts), and stopped under reduced motion | owner ruling, 2026-09-19 |
| `data-role` / `data-variant` / `data-cap-lines` | every blue and purple `.bubble` (src/bubble/draw.ts) | role `prompt` \| `response`; variant `response` \| `thinking` \| `agentic` \| `compaction` \| `user` \| `agent` \| `peer` \| `held` (`turn-ended` retired 2026-10-06: a turn's ending is its outcome marker); cap `feed` \| `1` \| `0` \| `none` (`none` is `BUBBLE_UNCAPPED`: the turn's answer and a cut-short `response`, at full height, whose box wears `.bubble-box` alone; `3` with `data-more="ellipsis"` is a thinking bubble, `1` a held prompt and an interim response; `2` retired 2026-09-27) | one-bubble, 2026-09-23; `none` 2026-09-27 |
| `data-more` | every CAPPED `.bubble` (src/bubble/draw.ts; absent on an uncapped one) | `fade` (the shared has-more bottom fade) \| `ellipsis` (a one-line cap only: the collapsed body is clamped to its line, which the engine ends in `…` exactly when anything follows it, and the fade is hidden) | held-prompt-quiet-one-line, 2026-09-27 |
| `.bubble-strip` class | every header-strip element of a bubble (a click on it toggles the bubble's scroll box) | — | one-bubble, 2026-09-23 |
| `.async-work-id` class + `data-work-id` | the last element of a detached subagent head (`.subagent-head`) and of every shell head (`.shell-head`), drawn by `src/feed/work-id.ts` | the daemon's detached-work id, verbatim (absent on a synchronous spawn) | footer-rows-and-work-ids, 2026-09-23 |
| `data-work-id` / `data-jump` / `data-jump-unresolved` | every footer detached-work row (`.footer-row-jump`: agents, shells, monitors) | `data-work-id` is `FooterWorkId.value`; exactly one of `data-jump` (the entry's FeedId: a subagent's bubble, a shell's head, a monitor's Monitor tool-call card) and `data-jump-unresolved` (`notDrawn`; `noFeedEntry` is retired, owner ruling 2026-09-23) | footer-rows-and-work-ids, 2026-09-23 |
| `.bubble-expand-only` class | every element of a bubble's expand-only region (`expandOnly` in src/bubble/draw.ts), after the scroll box | — (hidden while the sibling `.bubble-scroll` is not `.expanded`; a held prompt's one `.queued-details` element — queued age, rationale or failure detail, actions — wears it) | held-prompt-compact-badges, 2026-09-23 |
| `.bubble-quote` class | a reply's quote in a prompt bubble's body: a held prompt's `.queued-quote` (`conversation.v1.UserQuoteBlock`), drawn by `quoteSlot` (src/bubble/quote.ts), and every part of a feed prompt's `.prompt-block-quote.bubble-quote-parts` (`frontend.v1.FeedQuoteBlock`) but its heading's words: the heading's colon, the quoted code block and the closing marker (heading shown folded, owner request 2026-10-19) | — (hidden while the bubble's `.bubble-scroll` is not `.expanded`, so a collapsed prompt shows only the person's words; the has-more fade measures the person's words alone, never the hidden quote, owner ruling 2026-10-14) | reply-quote rendering, 2026-10-08 |
| `data-held-status` + `.held-badge` class | every status badge in a held prompt's header strip (a `.badge`) | the status: a `classification` arm, a `hold` arm, or `accepted`; its tone class comes from `HELD_STATUS_BADGES` (src/held/held-prompt.ts), the one table | held-prompt-compact-badges, 2026-09-23 |
| `data-held-action="release"` | the held card's release control | `release` — the wire verb and the hook; the control is LABELLED "Send now" (`SEND_NOW_LABEL`, src/held/held-prompt.ts), which is also its accessible name, and its forbidding-arm tooltips (`NO_RELEASE_TITLES`) say "send", never "release" | send-now-label, 2026-09-23 |
| `data-held-action="edit"` / `data-editing` / `data-held-status="editing"` | the held card's Edit control (between Send now and Cancel), the card while its entry carries `HeldPrompt.editing`, and that entry's `editing` status badge in the header strip | `edit`; `true` — absent when the daemon states no edit; the badge's tone is `HELD_STATUS_BADGES.editing` | edit-held-prompt, 2026-09-23 |
| `data-held-action="fold"` + `.queued-action-fold` class | the held card's "fold above" control (`FOLD_ABOVE_LABEL`), last in the actions row; drawn only while the entry carries `HeldPrompt.fold_above` | `fold` — the hook; the click sends `FoldHeldPrompt` with the entry's own turn and the served `fold_above.above`, and a refusal is the row's `.queued-refusal[data-arm]`, as Send now's is | held-fold-above, 2026-09-30 |
| `.entry-selected` class (with `data-revealed` / `data-selected-row` (valued `response`, `prompt` or `bubble`) on the row) | the CARD of the selected feed entry — the row's first element child (a bubble, a tool card, a detached bubble's fold), never the full-width `.feed-item` | — (the row states WHICH act selected it: `data-revealed` while a footer detached-work jump's landing stands, `data-selected-row` while the reply-to-a-past-response selection names it; `syncSelectedEntry` (src/feed/selected-entry.ts) derives the class from those facts, and the chrome mirror re-derives it after every body draw so a replaced card inherits it. The stylesheet flashes an inset `--selected-entry` outline on a non-bubble card, and rings a selected bubble with an inset canonical purple (`--blocked`) outline instead; the old `.row-revealed` bar and `.response-selected` class are gone) | selected-mark-on-card, 2026-09-23 |
| `.response-revising` / `.response-revision-failed` classes | a response bubble whose `FeedResponse.revision` is `pending` (its border turns `--blocked`), and the line under its prose saying why the last revision `failed` | — (a pending revision also clears a DOM selection touching the bubble; the highlight a revision starts from is reported by `src/feed/response-highlight.ts`, and words selected in a final response's `.response-prose` wear `--blocked` as their `::selection`) | highlight-prompt-response-revision, 2026-10-28 |
| `data-selection-governed` / `data-selectable` on a root-feed row | a root-feed prompt or response row whose bubble the selection owns (`stampSelection`, src/feed/bubble-selection.ts); `data-selectable` while the daemon publishes `FeedRow.selectable` | a click selects it through `SelectFeedRow` `bubble` (or `clear` on the selected one); its box opens only while it is the selection (`expandSelected`, feed-view.ts), neither a click nor the auto-collapse toggles it, and every selected bubble kind wears a thin canonical purple ring (`.bubble.entry-selected`) | bubble selection, 2026-10-01 |
| `data-phase` + `.footer-activity-update` class | the footer activity line drawing a deploy's progress (`FooterStrip.deploy`), under `data-arm="deploy"` | the phase arm's case name (`building`, `installing`, `restartingServices`, `handingOver`, `waiting`); the waiting counts wear `data-datum="count"` | deploy-progress-in-footer, 2026-09-27; the strip's own field since footer-activity-refinement, 2026-12-22 |
| `data-arm` + `data-restart-cause` | the footer's `.footer-activity` cell (src/footer/activity-cell.ts) | the kind of line drawn: the status's own (`usage`, `sentence`, `cause`, `vendorSilence`, `wakeup`, `interrupting`, `mergeStep`, `gatedCall`, `questionLead`, `retrying`, `blockers`), or what stands over it (`deploy`, `restartScheduled`, `restarting`, `hover-stamp`, `editorNotice`, `workspace-moved`). A restart's cell also names the drain reason's or shutdown cause's arm in `data-restart-cause`; `data-tier` is GONE with the tiers | footer-activity-refinement, 2026-12-22 |
| `.footer-activity-usage` + `data-line` | the account's usage line (it inherits the retired `.footer-activity-rate-limited` layout: figures elastic); only each allowance's percentage is colored, by the percent gradient, the `.footer-rate-separator` "|" between allowances is blue (`--footer-rate-separator`) and bold, with exactly three no-break spaces on each side (`FOOTER_RATE_SEPARATOR_GAP`, drawn by `drawFooterRateDivider`), and no reading age is drawn | `data-line`: `usage` \| `unobserved` (said in words) | fa-webapp; one line since the combined model |
| `.footer-next-attempt` + `[data-countdown]` | the `retrying` line's next-attempt span: "next try in 12s", ticking down off `FooterStatusActivityRetrying.next_attempt` and holding at "next try in 0s" once the instant passes | always a countdown, never an overdue count-up (owner ruling, 2026-10-20); the line also names "of N" when `max_attempt` is set | retry countdown, 2026-09-30 |
| `.footer-chip-waiting` + `data-waiting-for-api` | the agents chip's waiting-for-the-API glyph holder, whose `.footer-chip-glyph[data-glyph="waitingForApi"]` is ⧗ | the daemon's waiting count; absent when no agent waits | fa-webapp |
| `data-state` / `.footer-row-state` | every agents-panel row (`data-state`), and the waiting row's "waiting for the API · gives up in …" span | `running` \| `waitingForApi` | fa-webapp |
| `data-datum` on the failed-deploy overlay | each line of a `deployFailed` warning's detail overlay (src/topbar/warnings.ts) | `step` \| `component` \| `rollback` \| `detail` \| `log` (absent when the build archived no log); the `detail` line also wears `.topbar-warning-whole`, which keeps its line breaks. The first push carrying a failed deploy is logged at ERROR as `topbar.deploy-failed` | deploy-failure-every-client, 2026-09-28 |
| `data-local-arms` / `data-local` | the topbar's `.topbar-warnings` chip (`data-local-arms`), and each client-local row in its list (`data-local`, with `data-arm`) | the standing client-local `FailureKind` arm names, space-separated, first-filed first — absent when none stands; the `#failure-overlay` and its `[data-arm]` cards are GONE | owner ruling, 2026-09-23 |
| `data-merge-test-log` + `.merge-test-log-link` | the merge bubble tests tab's log link (`renderMergeTestLogLink`, src/link.ts), inside `.merge-test-log` | — (drawn in the response bubble's link blue, `var(--accent)`; its text is `FeedMergeTestLogLabel.text`; a click sends `OpenInEditor` with `target.merge_test_log` = the served token, which never appears in the markup) | merge queue rework, 2026-09-30 |
| `.footer-columns` / `.footer-row-main` / `.footer-column-header` + `data-column` | the agents and children panels' rows (`.footer-columns`, sharing the section's grid through `subgrid`), a row's first cell (`.footer-row-main`: glyph, label, description, any wait, any "not on screen"); no expanded panel draws column titles (owner request, 2026-12-07) | the agents header is the "stop all" control alone (the "live agents" title is gone), and the row's tokens figure carries no "tok" (the daemon dropped it); widths are measured in test/webkit/footer-columns.webkit.test.ts | footer columns, 2026-10-01 |
| `data-suite-state` / `data-so-far` / `.merge-suite-counts` | every suite row of the merge bubble's tests tab (src/feed/merge/tests-tab.ts), a running suite's so-far arm, and the counts column on the right of its head line | `data-suite-state`: `running` \| `waiting` \| `notRun` \| `passed` \| `failed` \| `reused` (a `notRun` suite also reads "not run", `.merge-suite-not-run`); `data-so-far` (running only): `unreported` (grey dot) \| `passing` (green) \| `failing` (red), never purple; the counts read "passed/failed/total" with `.is-passed` in `--ok` and `.is-failed` in `--err`, the failed figure drawn only once it is above zero (else "passed/total"), and are absent while the daemon knows none | merge bubble suite counts, 2026-10-08 |
| `data-paused` on `.footer-status` + `.footer-status-paused` | the footer's status word while its merge record is paused or held (src/footer/strip.ts) | — ; the word is the record's (`FooterStatus.merge`), drawn under `merging` and the statuses a merge outranks | merge record, 2026-12-26 |
| `data-merge-stale` on the root element | every drawn merge status while the page is disconnected (src/merge-record.ts `markMergeStatusStale`) | — ; its styles append " (out of date)" | merge record, 2026-12-26 |
| `data-step` + `.footer-activity-merge-step` | the `merge_step` line under `merging` (src/footer/merge-step.ts) | the step's case name: `enqueued` \| `preprocessing` \| `rebasing` \| `conflictResolution` \| `testing` \| `fixing` \| `committing` \| `updatingMain` \| `postprocessing`; a testing line also wears `data-edge` (`started` \| `passed` in `tone-green` \| `failed` in `tone-red`), a rebasing line `data-line` (`running` \| `failed`), an updating-main line `data-update-step` (`fetching` \| `fastForwarding`) | merge queue rework, 2026-09-30 |
| `data-merge-progress` / `data-merge-attempt` / `data-update-step` | the merge bubble's rebasing tab progress ("3/7"), a fixing attempt's place ("attempt 2/3"), and the updating main tab's step (src/feed/merge/step-tabs.ts) | `data-update-step`: `fetching` \| `fastForwarding`; the other two carry no value | merge queue rework, 2026-09-30 |
| `.merge-queue-header` / `.merge-queue-stage` / `.merge-queue-duration` + `data-queue-place="current"` | the merge bubble's queue tab, a COLUMN TABLE sharing the agents panel's `.footer-columns` subgrid, `.footer-column-header` and duration column (src/columns.ts, src/feed/merge/queue.ts) | the header's `data-column`: `workspace` \| `stage` \| `duration`; each row is exactly three cells (`.merge-queue-label`, `.merge-queue-stage`: the front's active tab label or "waiting", `.merge-queue-duration`: a `.footer-row-clock` ticking from the entry's `stage_entered_at_ms`); "you are here" is gone and this workspace's own row (`data-queue-place="current"`) is subtly highlighted; widths and row heights are measured in test/webkit/merge-queue-columns.webkit.test.ts | merge bubble durations, 2026-10-01 |
| `data-tab-state` + `.merge-tab-glyph` | every merge tab and subtab (src/feed/merge/merge-body.ts, tab-strip.ts) and a lone tab row | `pending` (no glyph, no clock: a commit the replay has not reached) \| `live` (●) \| `settled` (✓ or ✗ by `data-tab-outcome`) \| `waitingOnUser` (❓, on a commit whose conflict resolution asks, a fixing attempt that asks, and the rebasing or tests tab it is drawn in, while the merge's agent has a permission ask or question open: the footer reads "merging · waiting on user" for exactly as long) | merge waiting on user, 2026-10-08 |
| `.merge-tab-duration` | every merge tab badge, between `.merge-tab-label` and `.merge-tab-glyph` (src/feed/merge/tab-strip.ts) | — (a live tab ticks from its state's `started_at_ms`, a settled one shows `ended_at_ms - started_at_ms`; muted, never wrapping, measured in test/webkit/merge-tab-duration.webkit.test.ts) | merge bubble durations, 2026-10-01 |
| `.repo.open-section` + `.sb-open-count` | the OPEN WORKSPACES SECTION (`frontend.v1.RosterOpenSection`), the first box of every `.sb-pane`, holding that grouping's `.sb-sections`; and its header's `(N)` count (src/sidebar/roster.ts `drawRosterOpenSection`) | its fold is the daemon's (`foldViewKey("open")`); folded, its `.sb-sections` is not displayed. The count is the shown grouping's `open_count`, shown folded or not, in the Recently Merged count's grey and size | open workspaces section, 2026-10-13 |
| `data-when` | every row's `.when` column (src/sidebar/row.ts `drawRosterRowWhen`) | the arm drawn: `turnRunning` (ticks `liveElapsedReading` from the footer clock's start, so it reads the strip's number) \| `noTurnRunning` (`0s`, never ticks) \| `backlogged` \| `merged` (ages). An unreceded row's column wears `--receded-opacity`, so every when-column reads in the receded rows' grey | open section turn duration, 2026-10-13 |
| `data-band-lines` | each band the fit sizes: `.repo.open-section`, `.repo.merged-section` and `.repo.backlog-section` | the number of lines the band's scrolling rows viewport shows (`fitBands`, src/sidebar/band-fit.ts, re-fitted after every push and on every resize of `.sb-scroll` or a `.sb-pane`).  absent while the band is folded, left out or not laid out. The `(N)` count stays the daemon's | sidebar band scroll limits, 2026-10-11; Deploys split, 2026-11-01 |
| `.repo.merged-section` + `data-groupless` + `data-partly-loaded` | the RECENTLY MERGED section (`frontend.v1.RosterMergedSection`, under Open), drawn by src/sidebar/roster.ts `drawGroupedSection` | its `.repo-head` is the merge purple, and it draws the daemon's count of every merge (`[data-section-count]`, grey) while it is folded or `data-partly-loaded` (a group's merges not all loaded, its rows being paged, src/sidebar/merged-pages.ts); a section with no group is left out of the pane (`data-groupless`). Its fold is the daemon's (`foldViewKey("merged")`); Recently Merged and Hidden ask to collapse whenever the page's focus leaves (src/sidebar/section-fold.ts `installFocusFold`) | Deploys split, 2026-11-01 |
| `.merged-group` + `data-group-section` + `data-repository` | one repository's group in the Recently Merged section (`drawRepositoryGroup`), the section it is drawn in (`recently-merged`) and its repository id | every group is open until its `.merged-group-head` is clicked (src/sidebar/deploys-fold.ts, this page's own, keyed by section and repository); the choice drops when the focus leaves, or a workspace outside the groups is clicked. A group's header carries "(K today, last D ago)" from the band's summary, and its rows `data-merged-at` (epoch ms), the pages `zettel.v1.ListMergedWorkspaces` answered, ten rows each: nothing while the section is folded, page 0 once it opens, the next page once the group's end (`.sb-deploys-more`) scrolls into view, a later page (`.merged-page`) let go once it lies wholly below the viewport, a folded group's pages let go; pages are drawn only beside the summary carrying their token (src/sidebar/merged-pages.ts) | Deploys groups, 2026-10-31; Deploys split, 2026-11-01; roster streams, 2026-11-16; merge queue space, 2026-12-05 |
| `.sb-mq-place` + `.sb-mq-label` + `.sb-mq-requeue` + `data-queue-waiting` | a merge queue member's standing on its standard row (`frontend.v1.RosterRow.queue`, src/sidebar/queue-space.ts `drawRosterRowQueue`): a waiting member's place (or a GitHub merge queue's "#3 of 5") before its name, an evicted member's one purple word after it (a merge at work draws its `RosterRow.merge` record's word instead, with `.sb-mq-paused` while paused; only a batch's mediator carries one), an evicted member's re-enqueue control after the word, and `data-queue-waiting` on a waiting member's `.ws` | a press on a `data-queue-waiting` row drags it among the waiting members, and the drop moves the real queue (`installQueueDrag`, `UpdateMergeQueueMoveTo`); an evicted member's discard is its row menu's `data-verb="discard-merge"` item; a member of a cold-gated workspace's re-enqueue selects it instead | merge queue space, 2026-12-05 |
| `.sb-subsection[data-space-kind="merge-queue"]` + `data-paused` + `.sb-mq-glyph` + `.sb-mq-head-word` | the merge queue's space (`frontend.v1.RosterOpenRowSpaceMergeQueue`, src/sidebar/queue-space.ts `decorateQueueHeader`): the glyph before its label, what the last deploy is at after its count (`.sb-mq-deploy`), `data-paused` (`pause`, `hard` or `check`) on the box while its queue is held, and the head's word after the label while the daemon sends one (a folded queue) | the glyph's click pauses a running queue, or one held only for its deploy check, and resumes a paused one; its hover says who paused it and when; a held queue's label, glyph and words wear the canonical orange | merge queue space, 2026-12-05 |
| `.repo.merged-section .ws > .row` | a Recently Merged row (src/sidebar/row.ts, place `merged`) | drawn as a waiting merge's line is, with no bullet: its name in the waiting names' size (`calc(var(--merged-group-head-font-size) * 0.96)`) starting at `--mq-list-indent`, where a waiting merge's bullet starts, in the merged rows' grey | Deploys split, 2026-11-01 |
| `data-search-toggle` / `data-search-bar` + `.open` / `data-search-input` / `.sb-search-miss` / `.sb-search-empty` | the rail's magnifier control (first in `.sb-head`, left of `.sb-title`), the `.sb-search` bar hung absolutely under the head (between `.sb-head` and `.sb-scroll`, overlapping the rows, so the band fit never re-measures for it), its input, a `[data-roster-row]` the query hides, and a `.repo` section or `.merged-group` it leaves no row in (src/sidebar/search.ts) | the query's whitespace-separated words must appear in the row's name in order, case aside, anything between them; a row stays when a row nested under it matches; every pane, the Backlog and Recently Merged included; re-applied after every push; closing the bar (toggle or Escape) clears the query. Folds and `(N)` counts stay the daemon's | sidebar search, 2026-10-12 |
| `data-component="news-digest"` + `data-news-digest-close` / `data-kind` / `data-effective` / `data-outcome` | the news digest overlay's host (fixed on `#feed-scroll`'s rectangle, src/news-digest/news-digest.ts), its close control, each `.news-digest-section`, an item's effective-date pill, and each `.news-digest-source` row | `data-kind`: the `NewsDigestSectionKind` arm (`backend` \| `deprecation` \| `policy` \| `feature` \| `release` \| `incident`; `backend` is drawn in the warning red); `data-outcome`: `read` \| `failed`; `data-week` (`risks` \| `quiet`) is the "Since last week" section, drawn FIRST, its risk items each carrying a `data-risk-reason` element under the summary and its quiet sentence a `data-week-quiet` element; `data-sdk-version` (`known` \| `unknown`) is the header's middle "SDK Version: …" element; the close control and Escape send `DismissNewsDigest` with the served id, which never appears in the markup, and only the daemon's `none` push takes the overlay down | news digest, 2026-10-02 |

## Commands

```
npm run typecheck          tsc over src/, test/ AND rules/, integration suite included
npm run build              typecheck plus vite build
```

Tests run through the daemon, naming only the tests the change added or changed (`zettel test run`); the `zettel-tests` skill says how, and the full suite is the merge queue's gate. The suites: the unit
suite (vitest + jsdom), the integration suite (the whole app against a
loopback fake daemon), and the roster's `webapp-webkit` suite (real headless
WebKit over the real stylesheet, test/webkit/).

`webapp-webkit` (`vitest.webkit.config.ts`) is the suite for behavior
jsdom cannot lay out, run in Playwright's headless WebKit, the Emacs webview's
engine. `playwright-core` is a pinned devDependency (1.48.2, whose WebKit build
is `webkit-2083`); a machine without that build fetches it once with
`npx playwright-core install webkit`. Each test bundles a page entry
(`test/webkit/*-page.ts`) into one classic script with esbuild and loads it with
`src/styles.css` through `setContent`, with no page server and no network. One
WebKit serves each vitest process: a file opens its own connection with
`openBrowser` (test/webkit/browser.ts), never `webkit.launch()`, and closing it
closes that file's pages alone. A file names its page, stylesheet and pictures
as `new URL("./x-page.ts", import.meta.url)`, which is how the runner knows what
the file reads and reruns it only when one of those changed
(rules/webkit/named-files.rules.test.ts). A page that sets its own `window`
property is bundled with no name; a page of modules alone is given the name its
exports are published under (test/webkit/bundle.ts). It is out
of `npm test` because it takes seconds; a file is named to
`zettel test run -vitest` like any other, and the merge queue's gate runs
the suite. `anchoring.webkit.test.ts`, for one, scrolls a fresh 400-row feed up
120 steps and asserts that no PAINTED frame moves the content under the reader.
It samples in a ResizeObserver created after the feed's own, so it reads the
layout the feed's corrections left, not a between-frames state no frame ever
shows.

The test and coverage scripts (and their `pre*` hooks) run through
`../../tools/test/background.sh`, at background priority; every vitest config imports
`../../tools/test/require-background.mjs`, so a bare `npx vitest` refuses to start;
an agent runs vitest through `zettel test run`. `build`, `dev`, `lint`
and `typecheck` stay at normal priority.

`tools/build/build-frontend.sh webapp` is what actually SHIPS a build: it writes
`dist/.built-sha` and `dist/.build-id` beside the artifact, and the build id is
what the webview URL carries as `&build=`, which is the only thing that defeats
a cached bundle. `npm run build` alone leaves those stamps stale, and a missing
`dist/.build-id` is a hard error at webview-mount time, not a degraded mode.

### Dependencies come from a SELF-HEALING shared store

`node_modules` is a symlink into ONE shared store entry per lockfile hash,
`$ZETTEL_NODE_STORE` (default `$ZETTEL_HOME/node-store`)
`/<name>-<lockhash>/node_modules`, made by `tools/build/build-frontend.sh deps` (and
every build target). The `pre*` hook of every test, typecheck, lint and
coverage script runs `tools/build/ensure-deps.sh` first. Nobody repairs an entry by
hand any more:

- An entry is judged by whether it SATISFIES ITS OWN LOCKFILE, never by whether
  its directory exists: `npm ls --depth=0` passes inside the entry, and npm's
  own record of what it installed (`node_modules/.package-lock.json`) names the
  lockfile's packages at the lockfile's versions. The 2026-09-23 outage was an
  entry that existed but had been EMPTIED; on 2026-12-23 an entry's record was
  another lockfile's, so no gate could record a webapp or e2e pass.
  - The test runner holds a run to the same rule before it records a pass. Both
    run every case of `tools/test/runner/internal/reuse/testdata/npm-records.json`, so a
    change to the rule starts there.
- A CHANGED LOCKFILE GETS ITS OWN ENTRY. `node_store_link`, the one link path,
  replaces a link to another lockfile's entry with one to this lockfile's,
  installed when it is not there yet, so a deploy never builds on the old
  packages.
- A broken entry (empty, partial or falsely recorded) is REPAIRED IN PLACE, by
  both `link_node_modules` and `ensure-deps.sh`, through the one repair path in
  `tools/lib/lib-node-store.sh`:
  - under an exclusive per-entry lock, `<store>/.<entry>.lock` (flock is
    not on macOS); a second repairer waits, re-checks, and skips the entry the
    first one fixed; a dead holder's lock is broken, loudly;
  - the replaced tree is kept for a day for whatever still runs on it, then
    removed by the entry's next repair or by `gc`;
  - into a fresh tree `<entry>/.trees/<id>/`, swapped in by renaming
    `<entry>/node_modules` (a symlink to the tree) atomically, so a concurrent
    reader of the link never sees a half tree;
  - announced on stderr with the `[node-store]` prefix.
- NOTHING EVER RUNS `npm ci` THROUGH A SYMLINK: that is what emptied the entry.
- AN ENTRY'S TREE IS READ-ONLY (`node_store_seal`), so an npm command that
  would change it through a checkout's link fails with `EACCES`. Only the
  directories tools write to stay writable (`NODE_STORE_WRITABLE_DIRS`). Never
  `chmod` a tree back: every worktree on that lockfile runs on it.
  - `npm ci` changes nothing. `npm install --package-lock-only` fails too, but
    by then npm may have rewritten this checkout's own lockfile.
  - Plain `npm install` does not fail: npm removes the link and installs a
    private `node_modules` here, which nothing links back. To return to the
    store, remove `node_modules` and run `tools/build/build-frontend.sh deps`.
- TO CHANGE A LOCKFILE, run npm away from the link, in a scratch directory,
  and copy the result back. From the package's directory, with npm's own
  arguments in place of `<package>`:

  ```text
  scratch="$(mktemp -d)"
  cp package.json package-lock.json "$scratch"
  (cd "$scratch" && npm install --package-lock-only <package>)
  cp "$scratch/package.json" "$scratch/package-lock.json" .
  ```

  The next `tools/build/ensure-deps.sh` (every `pre*` hook runs it) installs the new
  lockfile's own entry and links it; the old entry stays as it is for the
  checkouts still on it.
- `ensure-deps.sh` keeps the link when the repair works. A link to ANOTHER
  lockfile's entry is replaced by one to this lockfile's own, installed in the
  store when it is not there yet. It removes the link (never the entry) and
  installs a private `node_modules` only when the repair FAILS or this
  lockfile's whole entry does not satisfy the package, and says so loudly.
- `tools/build/test-build-frontend.sh` pins every one of those cases over a fake `npm`.

## Standing rules

- **NEVER `new MutationObserver`; ASK `pageMutationObserver`** (src/dom.ts;
  measured in WebKit 2026-10-17). A page torn down with an observer still
  connected goes on mutating its DOM after its script context stops (a
  visibilitychange handler, a cancelled stream's failure redraw); the
  observer queues a record it can never deliver, WebKit parks it for good,
  and its pending nodes keep the whole document alive. Every hidden page
  held a whole-document observer (host/unshown-animations.ts), so every
  webhost reload and every page unload stranded nearly every hidden page.
  `pageMutationObserver` disconnects at `pagehide`, before the context stops,
  and watches again on a `persisted` `pageshow`. `test/dom.test.ts` fails on
  any other source that constructs one.
- **NEVER `querySelectorAll`; ASK `queryAll` OR `childrenMatching`**
  (src/dom.ts; measured in WebKit 2026-10-16). A `querySelectorAll` that
  matches anything leaves its answer cached on the node it was asked of, and
  only a later change under that node drops it. A document unloaded while
  such an answer stands is never freed, with its whole JS realm: one web
  process held 537 dead documents and 11.6 GB after 26 hours, and every full
  garbage collection marked them, stalling the main thread about 0.5 s each
  time. `queryAll` walks the subtree and asks each element whether it
  `matches`, which answers the same set and caches nothing;
  `childrenMatching` is the `:scope > X` form, since `matches` cannot read
  `:scope`. `test/dom.test.ts` fails on any source that calls
  `querySelectorAll`. `querySelector`, `getElementsByClassName` and
  `getElementsByTagName` do not leave such an answer and stay allowed.
- **EVERY DOCUMENT FREES WHAT IT REDRAWS OVER** (src/removed-children.ts;
  measured 2026-12-24 on WebKit 21623.1.14, macOS 26.2). An element, in the
  document or outside it, that is emptied by `replaceChildren`, or by a write to
  `textContent`, `innerHTML` or `innerText`, keeps up to 100,000 of the nodes it
  dropped, with their listeners and what those close over, for as long as the
  page's window is not the active one.
  `main.ts` calls `releaseRemovedChildren` before any document draws, which
  makes those four remove the children one at a time first, and those are
  freed. So all four stay allowed, in our code and in a library's. A new
  document of this bundle, or a harness that measures memory without
  `main.ts`, calls it too. The WebKit the webkit suite drives (18.0) has no
  such leak, so no suite can show it: `node test/retention/removed-children.mjs`
  asks the installed WebKit, and says when the module can go. Run it after a
  macOS update.
- **STATELESS RENDERER.** No phase-to-word tables, no state-to-color mapping
  beyond a CSS class per arm, no counting rows to label chips, no token
  arithmetic, no ANSI parsing, no per-tool knowledge. Whole-view pushes replace
  their unit whole; feed rows upsert by `FeedId`; nothing accumulates across
  pushes.
- **NO BUSINESS LOGIC, EVER** (owner ruling, 2026-09-21). The daemon is the
  source of truth and this is a renderer of it. The webapp does not decide
  what is true: not a status, not a substatus, not a count, not whether
  something is live, not an ordering. It draws the arm it was pushed.
  In particular it NEVER repairs a cross-surface invariant — reconciling the
  footer's status with the sidebar's here, so the screen reads consistently,
  is forbidden, because that invariant is the daemon's to guarantee (root
  `AGENTS.md`, "Workspace status is a cross-surface invariant") and a fixup
  here hides the daemon's defect from Emacs and from every other consumer
  while leaving it in place. A surface that looks wrong is reported to the
  daemon and fixed there. When a view needs a fact it does not have, the fact
  gets PUBLISHED; it is never inferred locally.
- **FOOTER TEXT IS FOR A HUMAN USER, NOT A DEVELOPER** (owner ruling,
  2026-09-29). Every status, substatus and activity line the footer draws is
  short, plain words a person reads: "enqueued 3/5", "conflict resolution",
  never `merge_conflict`, `awaitingTurnEnd` or any other camelCase,
  snake_case or identifier spelling. It carries only what matters to a user
  who is not a Zettel developer, never debug detail or an internal
  mechanism (what gates a surface, which component holds what). The code
  underneath may spell things however suits it; what reaches the footer
  follows this rule.
- **A ROW IS PLACED BY ITS KEY, NEVER BY ARRIVAL** (owner ruling,
  2026-09-27: a late row lands where it would have been had it not been late;
  plan `docs/investigations/2026-09-27-feed-row-order-plan.md`). Every
  `FeedRow` a page or a push carries holds `order` (`FeedRowOrder.key`), the
  daemon's opaque place for it. `feed-view.ts` inserts every NEW row, page or
  push, at the index a binary search over the held rows' keys finds
  (`positionOf`; keys compare as JS strings, code unit by code unit, and are
  never parsed); `order.splice(index, 0, id)` in `insertAt` is the one place a
  row enters the order, and a source scan in `test/feed/feed-view.test.ts`
  fails any arrival-order index. A pushed row whose key sorts before every held
  row while the walk's edge is `has_more` is unloaded history: it is not drawn,
  and load-more brings it in place; at `at_start` it goes on top. A re-push
  never moves a held row: a changed key is ERROR `feed.row-order-changed` and
  the row stays put, and a key another row holds is ERROR
  `feed.row-order-duplicate`. A row (a removal included) with no `order` or an
  empty key is a `MalformedView`, and a page holding one is refused whole
  before any row changes. Every pushed placement is INFO `feed.row-placed`
  (`key`, `outcome` `inserted` | `appended` | `unloadedHistory`, `position`);
  a page is one INFO `feed.page-placed` (row count and key span) with each row
  at DEBUG `feed.page-row-placed`, and the responses it draws are counted in
  one INFO `feed.page-drawn` (a resumed page's in `feed.page-resumed`) with each
  at DEBUG `feed.draw-response`, which stays INFO for a pushed row
  (`src/feed/response-draws.ts`). A new row landing above the viewport keeps
  the reader still through `prependCompensation` (`feed.insert-kept-place`),
  and a following reader stays at the tail. Every fixture row carries a key
  (`test/feed-order.ts`: minted per id on first build, reset before each test;
  a test about order states its keys with `withOrder`).
- **A PAGE THAT OPENS AT ITS TAIL IS PLACED IN PIECES, AND NOTHING ELSE MAY
  MEET HALF OF IT** (2026-12-24). Shown or not (`opensTailFirst`: the feed
  scrolls and no row is selected), the newest rows that fill the view stand in
  the first frame, and the rest of the same daemon page land
  above them over later frames (`PageRest` in `src/feed/feed-view.ts`; which
  rows and where a page may be cut, `src/feed/tail-first.ts`). Until then the
  waiting rows are not in the feed: not in `rows()`, not drawn, not in the
  order. So a new consumer either goes through `serializeWalk`, which waits for
  them, or places them at once first (`placeWaiting`), as a push that touches
  them (it is for one, sorts among them, names one as its container or its
  turn's answer, or is a separation) and a selection or jump naming one do;
  "load previous page" is offered only once the page stands whole. Each piece
  lands as a page of the walk does (`landAbove`), in a turn of the page's draw
  pace after its pushes (`nextPiece`, `src/draw-pace.ts`). A row holding a tree
  ends its landing: a tree is drawn as its row enters the document, not when
  the row is drawn, so only a budget read after the landing counts it. A row whose body
  cannot be read stands as its failure in its place, as in any feed. A failure
  that leaves a row's draw (a crash, or a bubble whose head cannot be read)
  gives up the rows not standing: the walk's edge moves to the oldest row that
  stands and ERROR `feed.page-rest-given-up` names the row. `feed.page-placed`
  says how many rows the first pass places (`first_pass_rows`),
  `feed.page-painted` how many stood in the first frame (`first_rows`), and
  INFO `feed.page-whole` when the rest stood, in how many `pieces` and
  `placed_by` what.
- **THE ONE EXCEPTION TO IT: THE CLIENT'S LINK VERDICT** (owner ruling,
  2026-09-13, `docs/decisions/REALTEST-JUDGEMENT-CALLS.md`, "webapp-side failures reach
  the footer"). When a call to the daemon fails at THIS end, no daemon can push
  the fact — the footer is written over the link that just failed, and
  `FooterStatusDisconnected` describes the daemon→shim link, not this one. So
  the webapp draws it: every failing site reports
  `reportClientFailure(kind, context)` (`src/rpc/link.ts`), and while a verdict
  stands the footer composes its three status cells itself — status
  `disconnected`, the kind's substatus ("daemon unreachable"; "feed not
  tailing" for an `OpenFeed` the daemon ANSWERED and refused; "frame
  unreadable" for a frame that would not decode), and the reporting site's own
  ad-hoc line as the activity. The clock, tokens and chips stay the daemon's
  last pushed ones, the composer gate is NOT closed by a verdict (the retry is
  what lifts it), and a push does NOT lift one: only a unary the daemon
  answered, or a stream that reads again, does. Nothing else in the webapp
  composes a footer cell, and no new arm was added to the proto for it.
- **A PLANNED ENDING IS NOT A FAULT.** The daemon, roster and host streams
  carry an `ending` arm (`DaemonStreamEnding`) a daemon standing down in a
  planned exit sends as a stream's last frame. `watchStream`'s
  `plannedEnding` recognizer (wired by the sidebar and the lifecycle's
  `WatchDaemon`) consumes the frame before `onPush`, and a run that then ends
  cleanly is logged at info (`rpc.stream-ended-planned`) and reopened at once
  with NO `daemonUnreachable` filed. A clean end without it, or an error after
  it, is the unreachable failure it always was. The page's own stream carries
  the arm too (`WatchPageResponse.ending`), sent once every subscription on it
  has sent its last frame, and the page reopens from it the same way.
- **A PAGE CALL ECHOES ITS ATTACHMENT, AND TWO ENDS ARE PLANNED REOPENS.**
  `PageAttached` issues a `PageAttachment` naming the daemon that holds the
  page's stream, and `SubscribePage` and `UnsubscribePage` echo it
  (`src/rpc/page-streams.ts`), so the daemon that receives a call sends it to
  the one holding the page. Two ends throw `PlannedReopen`
  (`src/rpc/planned-reopen.ts`), which `watchStream` reopens from at once with
  nothing filed (`rpc.stream-ended-planned-reopen`):
  - `SubscribePage` answered `page_gone`: the attachment is over. The page
    detaches and reopens its own stream (`StreamHandle.reopen`), and the
    subscription is made again under the next attachment.
  - A subscription ended `moved`: the daemon serving a relayed view ended it
    cleanly, and the view is made again.
  An attach that issues no attachment is a malformed frame, and the page
  subscribes nothing on it.
- **A DAEMON MOVE REOPENS EVERY STREAM AT ONCE.** The web view host's daemon
  moves at a handover (`Host.setDaemon`, `src/rpc/daemon-origin.ts`), and its
  context passes the move on (`DaemonContext.onDaemonMoved`). `watchStream`
  ends the run and reopens it at the daemon now named, logged at info
  (`rpc.stream-ended-daemon-moved`) with nothing filed. The page mux detaches
  every subscription synchronously inside the move (`rpc.page-daemon-moved`),
  so no reopen can subscribe on the generation being left. No stream waits for
  the old daemon to end it: a handover that cannot finish leaves the old
  daemon serving, and a roster read from it never moves again (2026-10-26).
- **NO ERROR SURFACE** (owner ruling, 2026-11-25, superseding the warning
  chip of 2026-09-23). The topbar draws no warnings, and nothing else draws
  an error: no overlays, banners, toasts or corner cards. The page's own
  client-local failures (`src/failure/local.ts`) are recorded at ERROR with
  their arm's evidence (`failure.report`, retracted under `failure.retract`),
  and the ones about the page's link to the daemon reach the footer as cards.
- **TYPED ARMS, NO FALLBACKS.** Every oneof is switched exhaustively. An unset
  oneof, an unset non-optional message field, or an unknown arm is a
  `MalformedView` — never a default, never something else drawn instead. An
  absent `optional` field means draw nothing.
- **ONE VIEWED MODE.** `viewedMode` (src/sidebar/viewed.ts) decides every
  row's FULL/PARTIAL display mode, and nothing else reads `RosterRowViewed`. In
  PARTIAL the row's NAME greys to `--muted` and NOTHING else changes — the
  status dot keeps its tone. It reads the wire's marker and nothing else: the
  daemon derives the marker from the workspace's read-result fact in the same
  render that resolves the status, so a status change never overrides it (a
  read turn end returning from `idle_async` arrives PARTIAL on that very push).
  The module-root AGENTS.md section "The viewed mode" owns the cross-surface
  invariant.
- **ONE REFUSAL HOOK.** `src/rpc/refuse.ts`. `refusalOf` for a call site that
  words its own refusal, `drawTypedRefusal` for one that lets the hook draw it,
  `crossCuttingSentence` for one that composes its own sentence — all three
  share a single implementation, and all three raise the page-wide move notice
  on `transferring_away`. The cross-cutting four are worded once in
  `src/rpc/refusal.ts`; never call `refusalSentence` from outside `src/rpc/`.
- **ONE CLICK GUARD.** `guardMalformed` (src/rpc/guard.ts). Every
  fire-and-forget click handler goes through it, so a `MalformedView` is logged
  once and filed as `frame_undecodable` instead of escaping as an unhandled
  rejection.
- **ONE CONTROL, AND IT IS NEVER A `<button>`** (owner ruling, 2026-10-02:
  WebKit starts no text selection inside a `<button>`, and all text must be
  selectable). Every clickable control is built by `createControl`
  (src/control.ts): an `<ar-button>` with the `button` role, `tabindex`, Enter
  (keydown) and Space (keyup) activation, and a `disabled` property reflected
  as `aria-disabled="true"` that drops it from the tab order and refuses every
  click (DEBUG `control.click-refused`). Stylesheet rules name `ar-button`,
  a type selector like `button` was, and `[aria-disabled="true"]` in place of
  `:disabled`; the user agent's button look is restated once under
  `:where(ar-button)`, and the controls macOS drew as native push buttons are
  drawn to that bezel's geometry. `test/control.test.ts` fails any `<button>`
  built in `src` or named in the stylesheet, and
  `test/webkit/control.webkit.test.ts` holds a control's box to a button's.
- **A CLICK THAT ENDS A DRAG-SELECT IS NOT A CLICK** (owner ruling,
  2026-10-02: all text everywhere is selectable, and selecting it must not
  break the click targets it lies on). `installSelectionClickGuard`
  (src/selection.ts), installed once by `main.ts`, swallows at document
  capture every MOUSE click whose press-drag-release changed the selection
  into one holding text (DEBUG `selection.click-swallowed`); a click beside an
  unchanged old highlight, and every keyboard click (`detail` 0), go through.
  The selection's text is read through `selectedText` alone.
  `test/webkit/selection.webkit.test.ts` drags the real mouse in WebKit.
- **ONE BUBBLE** (owner rulings, 2026-09-23). Every blue (prompt) and purple
  (response) bubble — a response, thinking, an agentic card, a compaction
  summary, a user or agent prompt, a peer message, a held prompt — is built by
  `drawBubble(spec, previous)` (src/bubble/draw.ts), and a kind's module only
  builds its spec: role, variant and state, the header strip (plus a
  bubble's copy control, src/bubble/copy-room.ts), the content, the collapsed line count and, on a
  prompt, the working flag. Content goes through ONE body pipeline
  (src/bubble/body.ts): prose is a `markdownSlot`, painted by the body, so a
  metaprompt tree in any bubble wraps at that bubble's cap (`--bubble-max-width`)
  and a bubble below its cap never wraps; a paint that needs a width waits for
  the bubble to be laid out, and an unmeasurable width still fails loudly. A
  redraw given the row's previous draw updates it IN PLACE. The stylesheet has
  ONE rule set on `.bubble`: one size and leading, `[data-role]` sets only the
  side and `--bubble-bg`, a variant or state only the border (the owner-named
  fills apart: a held prompt's, below, and a thinking bubble's and an interim
  response's (`.interim-response`), which is the page's own `--bg`, owner
  request 2026-10-08, and whose prose is the dimmed `--interim-text`),
  `[data-cap-lines]` the collapsed limit; one scroll box,
  one has-more measurer (bubble-more.ts)
  and one toggle (expand.ts, which also opens a bubble from its header strip).
  A kind's chrome the reader should see only once the bubble is open goes in
  the spec's `expandOnly`, which the same toggle reveals; there is no second
  fold. A capped bubble's spec also chooses its MORE SIGNAL (`data-more`,
  2026-09-27): the shared fade, or the ELLIPSIS, drawn at a one-line cap only
  (the spec types refuse it elsewhere) — the collapsed body is clamped to its
  line (`-webkit-line-clamp`), so the engine ends that line in `…` exactly when
  anything follows it (a wrapped over-long line, a further line, a further
  block), and the fade is hidden; the measurer still sets `has-more`, reading
  the clamped body's `scrollHeight`, and nothing keys on it. That `…`, and a
  title fold's, never follows a space, period, comma or hyphen (owner request,
  2026-10-15: "hello world…", never "hello world …" or "hello world.…"): the
  same measurer reads the clamp's first line and narrows it through
  `--ellipsis-trim`, a transparent right border, so the engine drops the run
  itself (src/feed/ellipsis-trim.ts; real-engine placement in
  test/webkit/ellipsis-trim.webkit.test.ts). A COLLAPSED bubble is as wide as
  the lines it SHOWS (owner request, 2026-10-16), never a longer one only its
  expanded view shows: the same measurer reads the visible lines at the
  natural width and states the box width they need as `--collapsed-width`,
  which counts only toward the bubble's fit-content size, so a wider header
  strip still widens it and an expanded bubble widens to all it holds
  (src/feed/collapsed-width.ts, which also follows the column's width; real
  engine in test/webkit/collapsed-width.webkit.test.ts). A one-line box is
  measured again only when its text changed up to the end of the first word
  past the line (src/feed/line-stands.ts; real engine in
  test/webkit/line-stands.webkit.test.ts). A HELD prompt
  (owner spec, 2026-09-23) is HALF the one width
  (`calc(var(--bubble-max-width) / 2)`, so its trees wrap at the half), shows
  collapsed only its ONE first line under the ellipsis (owner ruling,
  2026-09-27) and its status badges, and keeps the rest expand-only; its fill
  is the RESPONSE bubble's own token, `--assistant` (owner ruling, 2026-10-08,
  superseding the earlier 5% `--held-prompt-bg` tint mix, now retired); each status badge's color comes from ONE table,
  `HELD_STATUS_BADGES`, and its words are the ones the card already said for
  that arm (the proto carries no status text), a hold's standing sentence
  included. A THINKING bubble is FOLDED BY
  DEFAULT (owner request, 2026-12-27): arriving or landed it is at most THREE lines under
  the ellipsis (`THINKING_CAP_LINES`, `responseCap`,
  src/feed/cards/response.ts), so its own text landing never changes its
  height. An INTERIM response (owner request, 2026-10-08: `isInterimResponse`,
  any non-thinking response the daemon has not named the turn's answer and the
  turn's death did not cut short, arriving or settled into the pear) is OPEN BY
  DEFAULT (owner request, 2026-12-27): drawn expanded at its whole height
  (`openByDefault`, `data-open-by-default`), with no 50vh ceiling and no wheel
  containment, and closed by no auto-collapse. The reader's click folds it to
  ONE line under the ellipsis (`INTERIM_CAP_LINES`), and a redraw or page
  replace keeps that fold. The turn's terminal naming it the answer redraws it
  as a fresh uncapped bubble.
  THE TURN'S ANSWER IS NEVER ABBREVIATED (owner request, 2026-09-27): the
  final green response and a response cut short are drawn `BUBBLE_UNCAPPED`
  (`data-cap-lines="none"`), the one bubble's first-class uncapped mode. Its box wears `.bubble-box` (the
  structural rules every box shares) but never `.bubble-scroll`, which every
  cap, clip, gutter, zoom cursor, fade, click toggle, carried fold and
  auto-collapse keys on, so it cannot be abbreviated or opened by construction;
  the spec types forbid `expandOnly` on it, a box never switches mode in place
  (`drawBubble` builds a fresh bubble), and `toggleSection` refuses at ERROR
  (`expand.toggle-uncapped`) anything that is not a capped section. Thinking
  bubbles, interim responses, prompts, held prompts, peers, agentic cards and
  compaction summaries stay capped.
- **ONLY A JUMP'S EXPANSION AND A CLICKED THINKING BUBBLE
  CLOSE ON LEAVING THE VIEW; THE READER'S OTHER EXPANSIONS CLOSE AT THE TAIL** (owner rulings, 2026-10-01, replacing the wheel-armed close of
  2026-09-30). EVERY JUMP to a feed entry (a footer detached-work row, a
  breadcrumb, a hook's gated-call link: `reveal` in `src/feed/feed.ts`)
  EXPANDS the entry (its sub-feed bubble, else every capped section its row
  owns), then CENTERS it on the expanded layout, then marks it. An entry the
  jump expanded is watched (`src/feed/out-of-view-collapse.ts`) and collapsed once NO
  PART of it is visible; one already open when the jump landed, or one the
  reader toggles by hand afterwards, is the reader's and is never watched. A
  root-feed THINKING bubble a click opens is the one hand-opened entry that is
  watched the same way (cause `ownClick`, owner specification, 2026-10-14). A
  click on it, or on an interim response, never selects it
  (`src/feed/bubble-selection.ts` `expandsOnOwnClick`), and its open box wears
  no eggshell border. Any
  other entry the READER expanded does NOT close when scrolled out of view: it
  closes when the reader scrolls back to the tail so the follow re-latches
  (`TailFollow.onTailReached`, the one re-latch in `latchIfAtTail`,
  fired only for the reader's own scroll back to the tail after the view had
  left it), which closes EVERY expanded entry once (INFO
  `feed.tail-reached-collapse`) and drops the jump watches. A MERGE BUBBLE
  (`data-merge-bubble`) IS ALWAYS OPEN AND CANNOT BE FOLDED (owner ruling,
  2026-12-26; module AGENTS.md "A merge bubble is always open and cannot be
  folded"). The return to the tail skips it and a jump that lands on one never
  watches it (DEBUG `feed.jump-merge-unwatched`). "Left the view" is
  ONE detector, `createLeftViewWatch` (`src/feed/left-view.ts`: seen first,
  then wholly out, once; a detached row is no departure), shared by the jump
  watch and the selection's `left_view` (selection-visibility.ts). Every
  expansion is client-owned. A bubble the daemon will not
  open for a jump is ERROR `feed.jump-expand-failed` and a
  `controlPlaneFailed` on the chip.
- **ONE COLOR RULE FOR EVERY TOKEN COUNT** (owner, 2026-12-27): green through
  150k, yellow through 250k, orange through 400k, red above. The daemon
  classifies the count (`frontend.v1.TokenHeat`, `src/daemon/internal/figures`),
  and every surface draws the band through `heatColor` (`src/heat.ts`): the
  topbar's context figure (inline, so no stylesheet rule can override it), the
  footer's token count, the response's hover stamp, the sidebar row's duration
  and the cold gate's figure. The sidebar row's duration alone takes no color
  for a green count (owner, 2026-12-27). No surface re-derives a threshold. A percentage is
  not a token count: a footer percentage is painted by `pressurePercentColor`
  (`src/pressure-color.ts`) over `src/percent-gradient.ts`.
  `test/bubble/consolidation.test.ts` fails any bubble, box, body, wrap, paint,
  has-more or toggle logic built anywhere else. Three rulings of 2026-09-23 ride
  it: "more below" is the FADE (or the ellipsis a spec chooses), never a chevron, and `has-more` means the
  BODY's rendered lines run past the cap (never the box's `scrollHeight`, which
  counts any chrome's hit area); no prompt wears a border: the user's own and
  a held prompt wear none, and an agent-to-agent bubble (an agent-addressed
  prompt or a peer message) is marked by its header alone, the other end's
  name beside one arrow glyph (`src/feed/rows/peer-arrow.ts`), on the final
  response's fill (owner spec, 2026-10-17); every scroll box wears the SYSTEM default bar (no
  `::-webkit-scrollbar` rule anywhere) and the bubble scroll box declares
  `scrollbar-gutter: stable`, so its gutter is the system bar's width in both
  states; and a tree's column budget takes off that gutter as MEASURED on the
  `.bubble-box` (`offsetWidth - clientWidth - borders`), so it never
  re-wraps on a click (an uncapped box reserves no gutter and measures 0).
- **ONE VIEWPORT CLAMP.** `clampReveal` (src/topbar/clamp.ts). Any panel that
  must hang under an anchor and stay inside the window places itself through
  it — the topbar reveals and the sidebar row's detail panel both do — rather
  than growing a second set of edge rules.
- **ONE TOKEN FORMATTER.** `formatTokens` (src/format.ts), mirroring the
  daemon's `format.go`: below 1000 unscaled; at or above it, k or M with
  exactly one fractional digit, a trailing ".0" trimmed, and the unit chosen by
  the RENDERED value (999950 reads "1M").
- **CLOCKS TICK CLIENT-SIDE.** The wire ships instants; subscribe to the shared
  ticker and format with `src/duration.ts`. Never a `setInterval` of your own,
  and never `ctx.ticker.subscribe` directly either: go through `tick`
  (`src/feed/ticking.ts`), which is what makes the subscription FINDABLE by
  `stopTicking` from a replace site, a dispose, or the turn-end backstop.
- **A TIMER STOPS WHEN ITS UNIT SETTLES.** A card drawn with a terminal arm
  calls `stopTicking` on its own element and shows the span the MESSAGE
  reports, never a wall-clock reading. Whoever discards an element stops it
  first — every site that replaces a host's children goes through the ONE
  helper, `replaceTicking`, which stops what it drops and keeps what it merely
  moves. As a backstop, `feed-view` stops every remaining clock in a turn once
  that turn's `turn_ended` row lands, and records one DEBUG
  (`feed.turn-end-stopped-clocks`) naming the rows it had to stop — a card that
  needed the backstop failed the first rule, and that log is how it is found.
- **STREAMS ARE STANDING.** A client ends a watch only by aborting it. A stream
  ending on its own is a transport failure: report it and reopen. Stopping
  anything is an `Interrupt` rpc, never a stream close. The webapp never
  redials a successor daemon.
- **THE PAGE HOLDS ONE CONNECTION, AND NOTHING BUT THE MUX MAY OPEN ONE.**
  Every standing watch goes through `ctx.streams.watch(kind, request, signal)`
  (`src/rpc/page-streams.ts`), which multiplexes it onto the page's single
  `WatchPage` stream. NEVER call `client.watch*` for a server-streaming rpc from
  anywhere else; `test/rpc/page-streams.test.ts` reads the whole `src` tree and
  fails on any module that does.

  This is not tidiness. A webview negotiates **http/1.1** — the daemon serves
  h2c, but no browser negotiates cleartext HTTP/2 — and HTTP/1.1 caps a page at
  **six** connections per host, measured exactly on this daemon in the e2e
  sandbox: standing streams 1-6 reached it within 9ms and were logged as
  accepted; streams 7, 8 and 9 produced NO daemon record at all, and a plain
  same-origin `GET` taken while six were held timed out in the browser after 5s
  while the same `GET` with five held returned 200 in under a millisecond.

  The page used to open six dedicated watches — `WatchWorkspaceRoster`,
  `WatchWebWorkspace`, `WatchDaemon`, `WatchTopbar`, `WatchFooter`,
  `WatchDaemonHolds` — before its feed tail. `WatchFeed` was the seventh, and it
  did not fail: it QUEUED, forever, with no request on the wire and therefore no
  `daemon_unreachable` card, so the root feed never drew a row produced after
  the page loaded. Every expanded subagent bubble opens another feed tail, so no
  fixed budget could have contained the count — which is why the guarantee is
  "one stream exists" rather than "few enough streams exist".
- **A FEED DRAWS A GROWING RESPONSE AT MOST ONCE A TURN, IN ITS NEWEST STATE**
  (2026-12-24). A feed's tail passes `feedDelivery(ctx)`
  (src/feed/feed-delivery.ts) as the mux's fourth argument: a waiting push of
  a response still arriving is replaced by a newer one of its row, and the page
  yields to the event loop between turns (src/draw-pace.ts). So nothing may
  count on such a push having been drawn. IT IS REPLACED ONLY ONCE PROVEN THAT
  ITS DRAW WOULD REFUSE NOTHING, so a malformed push is always drawn, refused
  and reported where it arrived. The proof is the draw's own readers
  (`readFeedResponse`, `readRowHover`, `readAnswers`, `readTree`,
  `readEntryTree`): a new check of what a response's bubble is drawn from goes
  in one of them, never in the drawing alone. Every other push (any other row
  kind, a frame that is no row) is a barrier: drawn in each step it took, with
  nothing crossing it. What needs every waiting push drawn awaits
  `pageDrawPace().caughtUp()`, as `reveal` does. AN UNSHOWN PAGE RESTS
  10 s between draws (`UNSHOWN_REST_MS`), and each queue on ONE state alone: a
  second frame that replaced none ends the rest. A show therefore draws what
  rested before its first frame, and nothing catches up on the screen. A page
  shown in the middle of a longer backlog draws ONE turn before that frame,
  since a workspace switch waits for it. Either records how far behind the page
  was (`page.show-caught-up`); never drain a backlog on a show. A turn's end (`turnEnded`) ends an unshown
  page's rest, so a finished turn is already drawn when the reader switches
  in.
- **THE USER OWNS THE SCROLL** (owner rule, 2026-09-23). `src/scroll.ts` is
  the ONE module that writes a scroll position; `test/scroll.test.ts` scans
  every other `src` module and fails on a `scrollTop`/`scrollLeft` assignment,
  a `scrollIntoView`/`scrollTo`/`scrollBy` call, or a park/place/shift call.
  A bubble's own scroll box (an expanded thinking, prompt, tool or async
  bubble) has NO implicit writer: it moves only on the reader's input. A
  merge tab's agent or test output OPENING is that input (owner request,
  2026-10-24): a step's panel newly drawn (`TabPanel.opened`: a click,
  the view following on, or the bubble opening) and a run's view newly
  shown each bring the output's newest page into view once
  (`openAtNewest`), never on a push that restates the tab. A settled run's
  stored output arrives a moment after its tab opens and FINISHES THAT OPENING
  (`finishOpeningAtNewest`): it shows its newest page unless the reader
  scrolled away in between. A wheel over an
  unarmed box nested inside the armed one scrolls the armed box, never the
  feed, and an open merge bubble's boxes wear `overscroll-behavior:
  contain`. The
  feed moves implicitly only for the closed set `SCROLL_CAUSES` —
  `promptSent`, `promptHeld` (a held prompt's card drawn in the held section for the
  FIRST time parks the feed at its tail and follows, as a sent prompt does; a
  re-push or a removal moves nothing), `selectionMoved`, `detachedWorkSelected`,
  `entryJumped` (every other jump: a breadcrumb, a hook's gated-call link,
  centered by the same `revealCenterDelta`), `composerEntryRevealed` (the
  composer's entry moved to another node of a response's tree whose boxed
  subtree is not wholly in view: the feed moves only as far as the subtree
  needs, `revealNearestDelta`, and a subtree in view moves nothing),
  `initialPlacement`,
  `replaceRestore`, `rolledBack` (a row removal the daemon marks
  `frontend.v1.FeedRowRemoved.rolled_back` parks the feed at its tail and
  follows), `olderRowsFreed` (a page the host stopped showing freed the rows
  older than its newest daemon page, `src/feed/unshown-trim.ts`: the feed parks
  at its tail and follows, ending any click hold and lifting its floor),
  `workspaceSelected` (the roster's `current` moved to this
  page's workspace, by any switch path: `src/sidebar/selection-edge.ts` parks
  the feed at its tail and follows; returning to Emacs from another
  application is not a switch), `tailJumped` (the reader pressed the feed's
  jump-to-tail control, `src/feed/jump-to-tail.ts`, which shows while the
  reader stands more than a page above the tail: the feed parks at its tail
  and follows, and the reader has returned to the tail, so `onTailReached`
  runs), `prependCompensation`, `latestVisible`
  — each a named `TailFollow` cause, each move recorded at DEBUG as
  `scroll.feed-moved` with its cause. A follow starts from a parking cause, or
  (`latestVisible`) whenever the view ALREADY STANDS AT THE TAIL (`atTail` in
  src/scroll.ts: the view's bottom within `PIN_PX` of the content's end) with
  the feed column's latest entry drawn (`latestEntry` in src/feed/feed.ts),
  and the reader's own last movement did not go up, evaluated on every scroll
  event, resize and row upsert (owner ruling, 2026-11-20, superseding the
  2026-09-23 latch on the reader merely SEEING the latest entry, which
  re-latched a reader scrolling up through a tall streaming response and
  pulled them back down). Auto-scroll only MAINTAINS the tail: a reader who
  scrolls up, momentum included, is never re-latched until they return to the
  tail. A refused latch is recorded at DEBUG as `scroll.follow-latch-refused`
  once per gesture, with `from_tail` and whether the latest entry still
  showed. That latch moves nothing; later content then keeps the tail in view.
  An active reply selection holds it off until the selection clears, and a
  click on the feed OUTSIDE ANY BUBBLE (owner ruling 2026-09-23;
  `isFeedBackground` in src/feed/background-click.ts is the one hit test: the
  scroll box, its direct children, or a root row's `.feed-item` wrapper) is
  what clears it — by sending the daemon `SelectResponse` CLEAR, never locally;
  the daemon's cleared push ends the selection where the view stands
  (`selectionEnded`, owner ruling 2026-11-20, superseding its return to the
  tail), so the follow restarts only at the tail. A follow
  ends on any upward movement of the reader's, and on a downward one that
  stops short of the tail. The reader's own wheel
  redirect and
  collapse click are input, not causes, and are the only other writes.
  `detachedWorkSelected` CENTERS the picked card in the feed's viewport
  (`revealCenterDelta`: midpoint onto midpoint, a card taller than the
  viewport top-aligned, clamped at the feed's edges); the walk opens only the
  containers selecting the row requires, and the landing then expands the
  entry itself (owner request, 2026-10-01). THE READER'S CLICK NEVER MOVES
  THE FEED (owner requests, 2026-10-15 and 2026-10-16, superseding the
  expand-centering rulings of 2026-09-29, 2026-09-30 and 2026-10-14): ANY
  click in the feed is no cause, whatever it lands on — expanding or
  collapsing an item, answering a question or a permission, pressing any
  card's control, the docked gate's choice. The scroll box takes the hold
  itself, captured, on every click on its way in (`holdViewOnClicks`,
  src/scroll.ts), and so does every click zone outside it that draws part of
  the feed (`FeedDeps.clickZones`: the gate dock), so no click site asks for
  it. `TailFollow.readerClicked` ends the follow, the latest-visible latch
  waits for the reader's next input, and until then the anchoring holds the
  clicked ENTRY still, wherever its top sits: the innermost feed row holding
  the click (`entryOf`), not merely its root row, since a root row can be a
  group (a run of final responses) whose other entries change height on the
  click, and its root row once a redraw takes the entry away. The fold of the
  feed's LAST bubble is no exception (owner ruling, 2026-11-20, superseding
  the `lastBubbleExpanded`/`lastBubbleCollapsed` parks of 2026-10-17) save
  for ONE exception of the same ruling: a click in the feed's last drawn row
  WHILE THE FOLLOW STANDS takes no hold, and the follow stands
  (`TailFollow.followsLastRowClick`, INFO `scroll.last-row-click-followed`),
  so an expansion is followed down to the new bottom and a collapse leaves
  no blank tail. Off the tail, the last bubble's click holds the view as any
  click does. The press that began a click
  is no scroll gesture. A click on a selection-governed
  bubble goes through the daemon: its push carries
  `frontend.v1.FeedSelectionRowViewport.hold` (or
  `frontend.v1.FeedSelectionNone.viewport` `hold` for a click on the selected
  bubble) and `applySelection` holds through `TailFollow.selectionClicked`
  before the bubble expands. This is specific to the click: a jump that
  expands an entry centers it (`entryJumped`), and a selection stepped from
  Emacs (`frontend.v1.FeedSelectionRowViewport.center`) centers its row
  (`selectionMoved`).
  ONCE THE FEED STANDS AT ITS BOTTOM, NOTHING AUTOMATIC SCROLLS IT AWAY
  (owner rule, 2026-12-26). Two rules hold it, both in src/scroll.ts.
  NO LAYOUT CAN CLAMP THE VIEW: the scroll floor (`ScrollFloor`,
  `scrollFloor`) stands at the view's position at ALL times
  (`TailFollow.standFloor`), so the scrollable height never falls below the
  view's bottom, however a redraw takes content's height away and gives it
  back, and whatever reads the layout in between. The floor stands where the box
  RESTS (`restingTop`), never at a stretched elastic edge: WebKit reads
  `scrollTop` past the end while it rubber-bands, and a floor raised there turns
  the stretch into real room under the last row. A real shrink is taken up on
  the final layout: the resize pass parks a following reader on the new end,
  and a reader off the tail keeps what they are reading still, over blank they
  scroll out of. The at-tail latch measures the content, never the floor's
  blank. A follow made mid-render never lifts the floor, so it only moves
  down; a content root that reserves no height while it draws is still a
  defect (a title typing out holds its line, `.title-fold` `min-height`).
  ONLY MOVEMENT THE READER'S INPUT MADE ENDS A FOLLOW (`ReaderGesture`): an
  input covers movement in its own direction, for as long as it is held
  (pointer, finger) and then while the box keeps moving or the input keeps
  arriving, ending at the first `WHEEL_QUIET_FRAMES` frames with neither.
  Never a flag left standing until the next park, never a time window. The
  inputs are `READER_INPUTS` plus a selection in the box (find); a new way to
  move the box joins them. A new kind of content redrawing at the bottom joins
  `REDRAWS` (test/webkit/stays-at-bottom-page.ts).
  THE EXPANDED-ITEM CEILING (owner request, 2026-09-30): an expanded item that
  is neither a response nor a prompt (a tool or skill card, a subagent's,
  detached work's or merge bubble, a detached shell, a hook card, a standalone
  title) is never taller than `--feed-item-max-h`, 80% of `#feed-scroll`'s
  visible height (`80cqh` on its size container), declared ONCE there; its
  header keeps its height and its inner section gives way and scrolls.
  test/webkit/expanded-ceiling.webkit.test.ts measures it in real WebKit. `prependCompensation` also covers
  a bubble whose sub-feed lies wholly above the viewport collapsing (a
  negative shift). THE FEED OWNS ITS SCROLL ANCHORING (2026-09-27): WebKit has
  no native CSS scroll anchoring, so a row above the reader changing height
  (a late render, a card settling) would move the content under them. Every
  `.feed-item` is laid out at its real height: no `content-visibility` (but an unshown page's body, which nobody sees), so no
  row ever stands in a guessed height (owner ruling, 2026-10-11). `TailFollow` holds one anchor, the first root row that
  starts in view (`feedAnchorRows`), at its top in content coordinates. On every
  size change and scroll event it measures that anchor BEFORE re-taking it, and
  shifts by however far it moved (`prependCompensation`). The prepend,
  sub-feed-collapse and thinking-collapse compensations are the same pass
  (`compensate`), and a tail-following reader holds no anchor. Each correction
  is DEBUG `scroll.anchor-corrected` (cause, trigger, delta, anchor). A height
  change off the tail with no row to anchor on is ERROR `scroll.anchor-missing`.
  `npm run test:webkit` is its regression test. The anchor's rows are the
  ROOT BODY'S ROW LIST (`.feed-body > .feed-rows`, `rootRows` in
  src/feed/feed.ts), never the feed host's own children, which are one box
  for the whole feed. NO ROW IS EXEMPT FROM THE FOLLOW (owner ruling,
  2026-10-10): a running merge's bubble is the row pinned to the feed's
  bottom (`FeedRowOrder.pinned`), so its growth is growth at the tail, which a
  standing follow keeps in view like any other. Its tab body is drawn before
  the old one comes down, so its own scroll box is never clamped mid-redraw. The expanded footer's section is capped at
  `EXPANDED_FOOTER_MAX_ROWS` (4) and scrolls on its own; its scroll is the
  reader's, and a push redraws the rows INSIDE the kept section so it is never
  detached or reset.
- **A DETACHED-WORK ROW'S CLICK HAS EXACTLY ONE OUTCOME** (owner ruling,
  2026-09-23). Every agent, shell and monitor row in the expanded footer
  carries the daemon's `FooterJump`: `entry` selects that FeedId through the
  feed's `selectDetachedWork`, the one jump (expand, center, close again once
  wholly out of view); `unresolved` (and an entry the reveal could not
  land, an unreadable answer, or a throw) draws "not on screen" at the row and
  writes `footer.expanded.jump-unreachable` with `work_id`, `kind`, `feed_id`,
  `jump` and `reason`. The notice is the footer mount's state
  (`JumpNotices`), painted by every draw — never a mark on the clicked
  element, which the next whole-view push throws away. A MONITOR's entry is
  its Monitor call's ordinary tool-call card (owner ruling, 2026-09-23): the
  webapp draws it as any tool card and holds no monitor knowledge; the click
  centers it (`detachedWorkSelected`) and rings it with `.entry-selected`.
- **A COLLAPSED BUBBLE HOLDS NOTHING** (owner ruling, 2026-09-23). Expanding a
  subagent or async bubble paints the sub-feed's newest `OpenFeed` page and
  tails it; collapsing disposes the child controller, its rows and the
  bubble's composer, and the next expansion starts from a fresh page.
  NOTHING MOVES A SCROLL BOX INDIRECTLY EITHER: a redraw never re-attaches an
  element already in place (`placeChildren`, src/dom.ts), a response re-push
  updates its bubble in place, a card holding a box the reader scrolled is
  morphed rather than replaced (src/feed/keep-scroll.ts), an unchanged re-push
  draws nothing, and anything repainted on a tick or toggled by a measurer
  holds a fixed footprint (the shell clocks, `has-more`).
- **A REDRAW NEVER UN-TOGGLES, WHATEVER ITS SHAPE** (owner ruling, 2026-09-18).
  The wire's fold is the INITIAL fold: an upsert carries the reader's open folds
  off the element it replaces (`carryExpanded`), and a full page replace —
  reconnect, reload, compaction replay — snapshots them by row `FeedId` across
  the teardown (`snapshotExpanded`/`retainRows` in src/expand.ts, spent in
  `feed-view.ts`), the expanded bubble's own 50vh scroll box included.
- **AN OPEN SECTION CLOSES WHEN THE READER LEAVES IT** (2026-09-27; scroll
  triggers replaced 2026-10-01). The one `AutoCollapse` owner in
  `src/expand.ts` (one per document; every `installClickExpand` host registers
  with it) closes every open capped section through the same `collapseSection`
  a click uses, on: the reader's return to the tail (`tailReached`, called by
  the feed), the window's own `blur`, or `visibilitychange` to hidden. A wheel
  or a scrollbar grab no longer closes anything, and it never listens to
  `scroll`. Each close is a DEBUG `expand.auto-collapse` with `trigger` and
  `kind`.
  Known gap: a keyboard-only Emacs window or workspace switch made while the
  WKWebView still holds first responder fires no DOM signal at all.
  Its twin: A WHEEL INSIDE AN OPEN SECTION NEVER MOVES THE FEED. The open box
  wears `overscroll-behavior: contain`, and `installIntentScroll` (scroll.ts),
  told which section is open by `expandedSectionAt`, never redirects that
  wheel and consumes it (`preventDefault`) once no box up to the section can
  move further (`sectionTakesDelta`). A collapsed box's wheel is the feed's.
- **EVERY CLICK IS AN RPC**, and its refusal renders AT the clicked control,
  never as pushed state. Domain outcomes (deny, nothing-running, empty) are
  SUCCESS arms.
- **THE FOUR IDENTIFIER SPACES** — `FeedId`, `TurnId`, `WorkspaceRef.id`,
  `FeedWatchToken` — are never interchangeable. Echo them verbatim.
- **LOGGING** goes through the one logger in `src/log.ts`. Its public emission
  API is exactly one method per level: `log.debug`, `log.info`, `log.warn` and
  `log.error`. A call marks tracing-only evidence with
  `verbosity: "verbose"`; omitted verbosity is `normal`. Every forwarded
  `zettel.v1.ClientLogRecord` carries the client-side `timestamp` captured
  before throttling and the record's `verbose` class. Its `context` contains
  the call site's fields plus logger-bound connection and session identities,
  never a nested copy of the complete record.

  `ZETTEL_LOG_LEVEL` is the only threshold. The Emacs webview host reads it
  and carries its effective value in the page URL as `log_level`; the page
  validates `debug|info|warn|error` during boot. An absent parameter uses the
  contract's `info` default for ordinary browser development. An invalid
  present value aborts boot. A level other than `info` is a window: the host
  carries its end as `log_level_until` (Unix seconds), the page boots at
  `info` when that end has passed or is absent, and a window that ends while
  the page runs reverts to `info` by itself (`webapp.log.level-window`). There is no `localStorage` logging toggle and no
  second verbose-console switch.

  The daemon persists forwarded records to the workspace's canonical
  `.claude/emacs/webapp.log`. Every nontrivial function logs its entry at
  debug; every branch selecting a materially different outcome logs its
  selection; every error is logged exactly once by its owning layer with
  resolved inputs and cause. `npm run lint` forbids direct `console.*` outside
  `src/log.ts` and the documented pre-logger bootstrap path in `main.ts`.

  Read forwarded webapp records and harvest run windows through
  `../../bin/logs.sh`; the full path, rotation, attribution, and level-switch
  table is in `../../AGENTS.md`.
- **SEMANTIC COLOR** comes from `src/proto/vocab/render-colors.json` and
  `paint-classes.json` through `src/vocab.ts`, and every consumer asserts its
  table row for row against the file, so a new arm without a color fails loudly.
- **THE FOOTER'S ACTIVITY SECTION IS ALWAYS EXACTLY ONE LINE.** A line longer
  than the cell is truncated with an ellipsis (`.pfooter-cell` never wraps,
  `.pfooter-grow` hides its overflow behind `text-overflow: ellipsis`), and the
  footer, barring its expanded section, never grows in height for it. The
  cell's hover title carries the whole line. `test/styles.test.ts` pins both
  declarations.
- **THE FOOTER'S ACTIVITY CELL DRAWS THE STATUS'S ONE SOURCE.** Which, and
  what may stand over it, is `../../AGENTS.md` "Each footer status shows exactly
  one activity source". `src/footer/activity.ts` draws the pushed line and
  ranks nothing; the page's own lines are ranked in one place, `pageLine`
  (`src/footer/footer.ts`).
- **A TOOL CARD'S OUTPUT DRAWS A DIFF CLASSIC AND MARKDOWN FORMATTED** (owner
  request, 2026-10-08). The daemon's `diff` form, and a `text` output that
  `parseUnifiedDiff` reads as a unified diff, draw as the classic diff
  (`src/feed/cards/diff-view.ts`: green and red line backgrounds, no +/-
  markers). A `text` output is markdown only when the call is not a shell
  (the input line's `command` form), did not fail, and carries a block
  construct (`isMarkdownOutput`, `src/feed/cards/markdown-output.ts`), drawn
  through `renderMarkdown` and its safety. Both detectors are conservative;
  each module's header states the exact rule.
- **CSS** is appended in a delimited section headed
  `/* ---- <component> (<file>) ---- */`. Existing classes are never renamed or
  restyled.
- **NEVER edit `src/proto/`.** The contract is frozen and the bindings are
  committed; a schema gap is reported, never patched locally.

## The merge bubble's tabs are its record's

`src/feed/merge/merge-body.ts` draws the bubble from two things it never
merges or copies.

- TABS AND SUBTABS are `FeedMergeHead.record`'s (`record-tabs.ts`), read off
  the bubble's head row (`RowContext.bubbleRow`). The view follows the current
  step until the reader picks another; the subtab row shows only for two steps
  or more; more than seven top tabs fold behind "+N earlier".
- A STEP'S DETAIL is the sub-feed's tab rows naming it (`FeedMergeTab.step_id`),
  drawn by `tab-panels.ts`. Another workspace's conflict step shows its files
  and names that workspace.
- A TEST RUN OPENS into its suites' tests and a test into its failure
  (`run-tests.ts`, `ReadMergeTestsRunTests`), read as the run is drawn and on
  each push; an older revision never replaces a newer one. The depth is kept
  per run log token; the suite list is hidden, never rebuilt, so back finds it
  where it was. A run that wrote no results says so and files no chip.
- A REBASE LISTS ITS COMMITS and opens one at a time into its narration and the
  files it changed (`commit-files.ts`, `ReadMergeCommitFiles`), read once. A
  fixing attempt's commits open the same way.
- A DEPLOYING STEP draws its deploy's hot reload (`cards/hot-reload.ts`), a
  service opening into its steps.
- WHAT OPENS STANDS UNDER THE ONE PATH (`drill-path.ts`), never a back control
  of its own, and `openedIn` remembers it for the page's life.
- WHAT THE DATA LACKS IS SAID: no record, a record begun part-way, a step with
  no detail, a row naming no step. Nothing is invented and no row is dropped.
- AN ENDED MERGE'S BUBBLE OPENS WHEN IT IS SEEN (`deferOpen`, bubble.ts), so a
  page loads no detail for a bubble nobody scrolled to. A running one opens at
  once. An integration test reports it in view (`fireIntersection`).

## Verification

```bash
npm run lint             # eslint, type-aware, over src/, test/, rules/ and the root configs
npm run typecheck        # tsc over src/, test/ and rules/
```

The package's coverage is a coverage run of its suite (`zettel test run
-suite webapp -coverage`); its `coverage` and `coverage:verify` scripts are
what that run executes.

### Coverage is istanbul, and the per-file numbers moved when it became one

The package reads **98.47% of lines, 97.95% of statements, 94.82% of branches
and 98.31% of functions**, against 97.97 / 97.98 / 95.96 / 97.09 under the old
provider. The AVERAGE barely moved, which is exactly why the defect went
unnoticed for so long: the per-file numbers underneath it were wrong in both
directions and roughly cancelled.

`@vitest/coverage-v8@2.1.9` merges each test-file window's RAW V8 coverage with
`mergeProcessCovs` BEFORE remapping it through the source maps, so a module
compiled in more than one window keeps one contributor's ranges instead of the
sum. `src/scroll.ts` read 100% of its statements with only `test/scroll.test.ts`
running and 47.71% with `test/feed` added; `src/format.ts` 100% against 84.61%;
`src/markdown.ts` 100% against 59.52%. Which contributor survives depends on
which files shared a process, so the figures also moved run to run: two whole
suite runs differing only in test-FILE order disagreed on 66 of 100 files, some
of them about how many lines the same module even has. `--isolate`,
`--pool=forks` and `coverage.all: false` were each tried and none of them
touches it.

Under istanbul the files that were losing counts to the merge came back up
(`scroll.ts` 47.71 → 98.82, `markdown.ts` 59.52 → 100, `format.ts` 84.61 →
100), and files v8 had been flattering came down. The largest single fall was
`src/main.ts`, from a fictional 100% to 0%: it is the mount entry, and no unit
test loaded it -- its only exercise was `test/integration/` and the webapp
layer, neither of which counts here or can say which of its branches a
regression hit. `test/main.test.ts` now runs the real boot under jsdom, with
only the wire and the mounts substituted, and it reads 100% again -- honestly
this time.
Three type-only modules (`src/feed/cards/context.ts`, `src/topbar/context.ts`,
`src/held/context.ts`) left the report entirely, because a file of `interface`
declarations has no statement to cover and v8 was scoring it 100% of nothing.

`npm run coverage:verify` (`tools/test/coverage-honesty.mjs` at the module root) is
what stops a later provider bump bringing any of that back: it runs this
package's own `npm run coverage` three times — once naturally ordered, twice
with the test FILES shuffled under fixed seeds — and fails if any file's
covered or total count moves, then checks that a probe module reads no LESS in
the full suite than it does with only its own test file running. It is the
`webapp-coverage-honesty` suite, which a coverage run of every suite includes;
after any change to the provider, its version, or the isolation the coverage
script buys, run it by name: `zettel test run -suite
webapp-coverage-honesty -coverage`. Under the v8 provider it fails on 66 of the
100 files.

`npm run lint` (`bin/lint.mjs`) covers the whole package and skips only the files
no change since the last passing lint can reach (`bin/lint-reach.mjs`): a file is
linted again when its text changed, or when anything it imports, however far,
changed in more than its comments and the bodies of functions with a written
return type. So write a function's return type: an edit to its body then lints
one file. A change to the lint's setup or to what is declared global lints
everything, and a file edited while the lint runs fails it. Its state is
`.lint-cache/`; delete that directory and run it to lint every file.

It is TYPE-AWARE and is not a style pass: it reads the same program
`tsc` does, and the rules it adds on top are the ones that catch what `tsc`
cannot see — a floating promise, a `switch` with neither a missing arm's case
nor a default, an `any` that spreads through an object literal, a `||` that
substitutes a default for a legitimately empty string. Several of the standing
rules above are mechanized in it: logging goes through `src/log.ts` only, and
`no-console` now says so everywhere but the two documented bootstrap sites.

Its rule set and every deliberate omission are argued inline in
`eslint.config.js` — including the measurement behind the exhaustiveness rule's
setting. Disagree with a rule there, in one place, rather than with an inline
disable. An inline disable is legitimate when it carries a `--` reason a
reviewer would accept, and unused ones fail the run.

## Tests

- One test file per source module, mirroring the directory: `src/feed/feed.ts`
  goes with `test/feed/feed.test.ts`. Table-driven, Arrange/Act/Assert, ONE edge
  case per test.
- Fixtures are built with `create(XSchema, {...})` from the generated code.
  Verbs are scripted with `createRouterTransport` from `@connectrpc/connect`.
- **NO REAL TIMERS.** `vi.useFakeTimers()`; never `await sleep(...)`.
- **NO NETWORK AND NO VENDOR CALLS.** The integration config sets
  `ZETTEL_FORBID_VENDOR_CALLS=1` as a standing tripwire; the only "real"
  server is the loopback fake daemon the suite starts itself.
- **NO REAL GIT.** Nothing here shells out to git.
- Every branch has a test: every arm rendered, every malformed input rejected
  (unset oneof, unset required field, unknown arm), every refusal arm drawn at
  its call site, every tick and every format.

### Rule tests live in rules/, as the webapp-rules suite

A rule test reads the webapp's own source (`src/`, its stylesheets, the page
shell, the test code itself) to hold it to a structural rule: "the one
maker", "no source calls X but Y", the stylesheet's own shape. Every rule test
lives in `rules/`, mirroring `test/` (`test/feed/bubble.test.ts`'s rules are
`rules/feed/bubble.rules.test.ts`), with the readers they share
(`rules/files-under.ts`, `rules/stylesheet-text.ts`). They run as their own
suite, `webapp-rules` (`vitest.rules.config.ts`), which the merge gate runs
first, in a tests round of its own; the ordinary config excludes
`rules/`. A behavior test that needs the real stylesheet or shell loads it
through `test/stylesheet.ts` or `test/shell-html.ts`.
The suite's `webapp-rules:lint` unit runs `npm run lint`, so a lint error cannot
reach master.
`rules/source-reads.test.ts` fails any file under `test/` that reads the
webapp's source anywhere else, naming the file and the read; its
`BEHAVIOR_READS` lists, each with its reason, the few reads that load the
source to run it rather than to check it.

### A unit test waits with `settle()`

`settle()` (`test/settled.ts`) resolves once the work under way is done: every
microtask queued now and every one those queue has run, and every timer set
before the call and due has fired, under the real clock and a fake one alike.
One turn is the whole wait, because the event loop runs the microtask queue dry
before its next task, so a call over the in-memory router transport and all its
answer sets off has ended by then. Never spin turns or hand-roll a
`setTimeout(resolve, 0)`: `rules/settled.rules.test.ts` refuses both. Work that
leaves the microtask queue (a later timer, a socket, a file) is awaited by its
own promise, or by moving the clock. `settledByNextTask` asks whether a promise has settled by then.

### Integration cases share one mounted app

The canonical process of `test/integration/` is the app itself, mounted and
settled under jsdom against its fake daemon: booting it is ~45ms of a case's
~55ms (gate metrics, 2026-11-20). The rule is `../../AGENTS.md` "Integration
tests share one canonical process, each case on its own slice"; this is how
this suite applies it.

- **One mount per FILE.** `const shared = sharedMount(options)` at a file's
  top level mounts the app in a `beforeAll`; a case takes it with
  `harness = await shared()`. Per file, not per worker: the integration setup
  resets the page and the clock before each file
  (`test/setup-shared-integration.ts`), and the run is un-isolated.
- **A case's slice** (`beginCase` in `harness.ts`) is its own TURN: every row
  it pushes keeps the turn the case gave it, and is removed through
  `FeedRow.removed` when it ends, so the next case starts on an empty feed.
  The fake daemon's recorded calls and its script (`answer`, `refuse`,
  `failNext`, injected fields) and the composer's handed panels start empty
  per case, and the clock starts back at `HARNESS_EPOCH_MS` on the page
  ticker's beat, as on a fresh mount.
- **Chrome is pushed, not booted.** A case about the footer, topbar or rail
  pushes its whole view onto the shared mount (`setFooter`, `setTopbar`,
  `setRoster`), as the daemon pushes every change. Page-wide UI state a case
  changes through a control (an open panel, menu or reveal, the roster's
  rows) is undone through the page's own controls by the file's
  `endCase` (`sharedMount({ endCase })`): `closeOpenPanel` in footer,
  `closeTopbarMenus` in topbar, `undoSiteChrome` in refusals, `emptyRoster`
  in sidebar. A new case that leaves such state adds its undo there.
- **A control's refusals: one shared arm and one of its own**
  (`REFUSAL_SITES` in `refusals.integration.test.ts`). Every arm's words are a
  unit table's, checked against the schema (`ownRefusalArms` in
  `test/arms.ts`); the integration file proves that the control passes its own
  table and draws where it should. A new control adds its row there, and its
  own arms to its unit table.
- **An assertion on the whole page** (`refusalArms()`, every row) is scoped
  to the case's own slice (its control's wrapper, its panel, its rows).
- **A FRESH mount** (`startHarness`, a `withFresh*` helper) only where the
  case's subject is the page's own boot or lifecycle, or it leaves state on
  the whole page nothing on the page can undo, each with a comment saying
  which:
  - what the boot reads (stored panel and rail preferences, storage that
    throws);
  - the arms that move the page (`transferring_away`, `not_yet_adopted`:
    the `movesPage` rows in refusals), adoption, the login terminal;
  - a page error, which stays on the page. (A filed client failure does not:
    the harness retracts every failure still standing at a case's end.)
  A fresh mount displaces the file's shared one (one document holds one
  page) and the next shared case mounts it again, so a file runs its fresh
  cases together where it can (refusals runs them last in the file).
- **One act read by several cases** is run once, by `actOnce(act)`
  (`harness.ts`): `const page = actOnce(async () => ...)` in a `describe`
  boots and acts in a `beforeAll`, and each case reads `page()`. It is for
  cases that provoke the same thing on a fresh mount and each check a
  different part of the result (a dead stream's card, its log record, its
  count). Such a case reads, or moves the page on in a way no later case's
  answer depends on (a case that advances the clock stands last). It never
  assigns `page()` to the file's `harness`, whose `afterEach` would stop the
  page under the cases after it.
- Measured alone, CPU before and after (2026-11-20): feed-kinds 25.7 to
  10.2 CPU-s, footer 22.7 to 8.3, refusals 24.7 to 19.6, topbar 13.3 to 8.2,
  sidebar 10.7 to 9.5, feed-routing 8.4 to 8.1.

### Wait/timeout bounds

Every wait bound in both suites is set to roughly 3x the slowest healthy
duration actually observed, never left at a tool default. Measured against
97 unit files (3279 tests) and all 13 integration files (1601 assertions):

| bound | old (default) | new | observed healthy max | why |
|---|---|---|---|---|
| unit `testTimeout`/`hookTimeout` (`vitest.config.ts`) | 5000ms / 10000ms | 850ms / 850ms | 272.8ms (`test/feed/cards/shell.test.ts`, re-measured; see below) | no real I/O, everything fake-timered |
| integration `testTimeout`/`hookTimeout` (`vitest.integration.config.ts`) | 5000ms / 10000ms | 3000ms / 3000ms | 1475ms under the merge queue's full-host gate run (445 passing `refusals.integration.test.ts` tests across 251 gate runs, 2026-10-13; p50 368ms, p99 1006ms); 274.8ms unloaded | in-process loopback fake daemon, instant to start, so the spread is the host's load; a 900ms bound from the unloaded figure timed out 34 healthy tests in gate runs |
| `COLD_BOOT_TIMEOUT_MS` (`bootColdOnce` and `sharedMount`, `test/integration/harness.ts`) | 900ms (the hook bound) | 1800ms | 602ms at a load average of ~60 (971ms at 100-300) | a file's FIRST app boot compiles the whole app lazily, ~3-4x a warm boot; it is paid in a `beforeAll` so no test body carries it |
| `COLD_BOOT_TIMEOUT_MS` (`beforeAll`, `test/main.test.ts`) | 5000ms (the file's test bound, paid by its first test) | 15000ms | 3.15s over 20 runs at a load average of ~112; 5.59s once on the contended host | the first `import("../src/main.js")` in a worker fetches and compiles the whole graph, ~10x a warm import; paid once before any test |
| `BOOT_TIMEOUT_MS` (`test/main.test.ts`, each test and its `afterEach`) | 5000ms | 4500ms | 536ms at ~112; 1.45s on the contended host | each test re-evaluates the whole mocked graph (`vi.resetModules`), because `main.ts` boots at import time; `afterEach` awaits a boot still in flight so none outlives its test |
| webkit `hookTimeout` (`vitest.webkit.config.ts`) | 10000ms (default) | 90000ms | 16.7s over three runs of the suite at a load average of 21 to 26 (`anchoring.webkit.test.ts`: its bundle and the 120-step pass, all in `beforeAll`); 29.4s on the contended host, when the hook launched its own browser too | a real browser pass; the tests only read its result, so `testTimeout` stays 850ms |
| `LAUNCH_TIMEOUT_MS` (`test/webkit/browser-server.ts`) | 180000ms (Playwright's default) | 15000ms | 604ms over 8 launches at ~21; about 4.2s at the 7x a wait takes in a full run (tools/test/runner/internal/reuse/limits.go) | `globalSetup` has no bound of vitest's, so a hung launch would hold the unit |
| `CONNECT_TIMEOUT_MS` (`test/webkit/browser.ts`) | none (Playwright's default) | 5000ms | 193ms over 47 connections at ~21; about 1.35s at the same 7x | a file's connection to a browser already running |
| `SETTLE_ROUND_CAP` (`test/integration/harness.ts`) | 60 rounds | 60 rounds (unchanged) | 24 rounds (also in `refusals.integration.test.ts`) | already a ~2.5x margin; the 3x rule would ask for 72, which is looser than the current cap, so it stays — a bound is never loosened to fit a formula |

**Every integration file that boots the app pays its cold boot once, at its top
level**: through its `sharedMount(...)`, or through `bootColdOnce()` in a file
that shares no mount, never both. The first boot in a file is its cold start,
and under load it alone crossed the then-900ms `testTimeout`, failing exactly
the first test of each file. Both pay it in a `beforeAll` under its own measured
bound (above); `rules/integration/harness.self.rules.test.ts` fails a file that
pays it no time or twice.

Apart from those cold boots and `test/main.test.ts`'s per-test boots, no per-site exception was needed: nothing in either suite (xterm/login
terminal included) took long enough to need its own raised `timeout`. If a
future test genuinely needs more than these globals, give it its own
`{ timeout: ... }` with a one-line comment naming why, rather than raising
the shared bound.

**Unit `testTimeout` re-derivation (300ms proved too tight).** The 300ms unit
bound tripped three times under load on tests that pass alone —
`test/feed/asks/question.test.ts`, `test/feed/cards/shell.test.ts`, and
`test/feed/feed.test.ts` ("tails the token the reopen minted") — with no real
timer or heavy fixture in any of them. Re-measured with
`npx vitest run --reporter=json`, four passes: two quiet, two with the box
pinned on all 16 cores (`yes > /dev/null &` x4, killed after). All 3359 tests
passed every time; per-run slowest-test figures:

| run | slowest test | duration |
|---|---|---|
| quiet 1 | `shell.test.ts`: "the stop control interrupts the detached target by this row's own id" | 272.8ms |
| quiet 2 | `question.test.ts`: "answering sends the allowOnce arm from the allowOnce button" | 211.4ms |
| loaded 1 (`yes` x4) | `shell.test.ts`: "the stop control clears the outcome once it has been readable long enough" | 197.9ms |
| loaded 2 (`yes` x4) | `question.test.ts`: "the entry click is SelectWorkspace and nothing else (R8) echoes the ref the queue served, verbatim" | 174.7ms |

The old 88.9ms baseline no longer holds: the healthy max across these four
runs is 272.8ms, inside the old 300ms bound with essentially no margin —
that gap, not a slow test, is the flake. Ruling: (b) — the bound was too
tight for the suite's own variance, not any one test's arrangement.
`testTimeout`/`hookTimeout` are re-set to 850ms (~3x the 272.8ms measured
max).

## Performance lessons (living document)

THIS SECTION IS A LIVING DOCUMENT. Whenever an important performance lesson
about the webapp is found -- at runtime or in its tests -- add or update an entry
here: what was slow or heavy, the evidence with numbers and the date, the fix
and its commit (or the open item). Test-performance lessons also go into the
`/zettel-tests` skill; runtime profiling and the perf-sensitive list live in
`/zettel-profile`.

- A page stall named no work: 335 stalls of three days, 151s of a shown page answering nothing, and every record said only how long. Each `page.stall` record now carries the work ledger's account of the blocked window (src/work-ledger.ts, "The seams"), and the `page_stall` metric its culprit. Noting one piece costs about 55ns and allocates nothing (headless WebKit, 300,000 pieces, 2026-12-23; WebKit's clock read is 27ns of it, twice); following a stream frame's microtasks makes it about 130ns, and one burst of frames about 4us more. In the WebKit scenario (test/webkit/stall-cause.webkit.test.ts) a 342ms stream stall and an 852ms layout stall are accounted for whole. Unattributed still means: decoding the first message of a network read, the browser's own input handlers, the rendering after one (or after a timer's tick of a millisecond or less) that no observer of the page saw, and what the engine does outside style, layout and paint.
- WebKit lays out what a stream or a timer changed in a task of its own BEFORE the animation frame, not in the frame's rendering: 134ms of a 15,000-row layout passed between the change and the frame's callbacks, and a measure that began at the frame's callback saw almost none of it (2026-12-23). The style is one task and the layout the next, and a posted message can arrive between the two (18ms of style charged, 121ms of layout missed), so `src/render-probe.ts` ends a rendering at the second of two messages, one posted on the other's arrival.
- A hidden page rebuilt the rail on every roster push; it now holds only the newest roster and draws it once on show (55a22a48e). jsdom, 139-row roster: 23 queued pushes 2,513ms -> ~600ms, 153 pushes 13,365ms -> ~880ms; per push ~83ms -> ~2ms.
- Each live page costs about 89MB in its WebKit process: 32 processes held 2.85GB RSS and used 28.5% CPU in one snapshot (2026-10-12). Footer and topbar streams are not coalesced for hidden pages yet; the feed is drawn there about once in ten seconds (src/draw-pace.ts).
- A queue read in one chain of microtasks holds the page until it is empty, however small each draw: a live page drew about 330 pushes of one growing response in a single block of 4,351ms, and 82% of the feed's drawing was on pages the host was not showing (2026-12-23). A waiting push of a response still arriving is now replaced by a newer one of its row, once its draw is proven to refuse nothing; the page draws for 8ms and yields to the next frame, and an unshown page rests between draws, a second then and 10 s since 2026-12-26 (src/draw-pace.ts, src/feed/feed-delivery.ts). Measured in headless WebKit, once each, load average about 35 (2026-12-24): 300 queued pushes of one response went from 300 draws, 379ms of drawing and a longest block of 469ms to 2 draws, 29ms and 78ms. A show with 120 rows waiting painted its first frame at 9ms and drew the last of them at 356ms, with no block above 21ms. The proof costs 0.003ms a push of prose and 0.03ms a push of a 78-branch tree.
- First show of a hidden page: switch -> painted p50 679ms, p90 1,477ms, max 2,619ms, mostly the push backlog replayed before the page shows (first-switch investigation).
- Most of the webhost's CPU is the rendering update, not the streams' JavaScript: a 10s native sample with the sidebar drawn once read 61% of the main thread's busy time in `updateRendering`, 33% in style recalculation, 7% in JavaScript (2026-10-13, docs/investigations/2026-10-13-page-cost-by-component.md). A page hidden with `visibility: hidden` keeps its CSS animations running, so every working workspace's loops forced a style pass a frame; a page now pauses every animation while the webhost does not show it, and moves each on by its frozen time when shown (src/host/unshown-animations.ts). Each show logs `page.animations-resumed` with the count, `hidden_ms` and `took_ms`, and `page.shown-frame` with the `ms` from the show to the frame after the first painted one (src/host/shown-edge.ts); re-sample the webhost's WebKit process to measure the saving.
- An unshown page's iframe keeps its graphics layers and backing stores however the webhost hides it: `visibility: hidden`, `display: none` and `content-visibility: hidden` on the iframe all left WebKit's layer counts unchanged (Emacs web view, 2026-11-30). Only the page's own content letting go of its rendering frees them, so a page unshown for three minutes skips its body's rendering (`html[data-page-skipped] body { content-visibility: hidden }`, src/styles.css; `SKIP_AFTER_MS`, src/host/unshown-animations.ts): about 22MB of graphics per 2,500-row page, for a first frame 48-57ms after the show against 7-15ms. It waits because 84% of the switches back to a page come within three minutes of its hide (1,820 switches over two weeks), and a page skipped at once drew its first frame 54ms after its show against 32ms (p50 of 24 switches, test/switch-bench, 2026-12-23). Only the four pages left last wait (`zettel-workspace-webhost-kept-layers`, src/emacs/lisp/webhost.el, told to the page as `keepsLayers`): of the 75% of returns that come within three minutes, 91% are to one of those four (1,806 returns over 10 days, read 2026-12-23), and three minutes alone kept up to 18 pages' layers at once. Every other page, one never shown among them, is skipped at once. A page not skipped yet is styled, laid out and painted by its own pushes, its `ResizeObserver`s run, and WebKit's `IntersectionObserver` reports there as on a shown page. So every viewport watch goes through `pageSightObserver` (src/sight-observer.ts), which reports nothing while the page is not shown and looks at every element afresh when it is; `rules/dom.rules.test.ts` refuses one of its own. Never `display: none` on the page's own body, which loses its scroll positions and its layout reads.
- A bubble measured alone lays the page out alone: each box of the feed had its own `ResizeObserver` and cleared, measured, fitted and measured again in turn, so a page of 41 to 58 boxes made 97 to 136 measurements as it opened, 42 to 269ms between its rows and its first frame (three served pages in a WKWebView, 2026-12-23). The boxes now share one observer and one pass, all its writes together and all its reads together (`refreshAllHasMore`, src/feed/bubble-more.ts), and a box that stands as it was last measured is skipped. Measure many elements this way: one observer for the page, never one each.
- The system WebKit never frees a CSS animation that script has asked for: a `getAnimations()` call gives each animation a JS wrapper, and on the installed WebKit (21623.1.14.11.9, macOS 26.2) a cancelled CSS animation's wrapper is never collected, so the `CSSAnimation`, its keyframes and the detached element it animated stay alive for the document's life. Measured 2026-11-18: the sidebar's web process held 14,237 retained `CSSAnimation`s and gained about 45 a minute; the pages' process about 2,850, while the pages' censuses counted 0 to 20 running. WebKit fixed it upstream on 2026-07-15 (commit 02706b24eb, 317227@main, https://bugs.webkit.org/show_bug.cgi?id=318856), but Emacs's web view runs the system WebKit, which only a macOS update replaces. So production code calls `getAnimations()` nowhere: it reads and moves a CSS animation through `src/animation-delays.ts`, by its computed style and its `animation-delay` (a pseudo-element's through a custom property on its element), and `test/animation-delays.test.ts` fails any source that calls it. When a macOS release ships 317227@main, check `heap <WebContent pid> | grep CSSAnimation` stays flat, and only then may a `getAnimations()` call come back.
- The test suite paid every module's transform once per vitest process: vitest 2 kept no transform across processes, so each of a run's batches re-transformed the graph every other batch had. On vitest 5 with its module cache in `.vite-cache/vitest-modules` (`vite-cache.ts`), the suite's units summed 176.3 CPU-s against 269.3 on vitest 2 (2026-11-20, `/zettel-tests` pitfall 21).
- A file's first paint assertion paid jsdom's cold parse of `src/styles.css` (about 490KB) and its first cascade over it: 168ms and 35ms, against 23-26ms and 3-6ms warm (jsdom 29.1.1, quiet host, 2026-12-07). Every install re-parses (jsdom parses a `<style>` again on each attach and ignores a sheet's `disabled`), so only the first parse is cold. Under a loaded host `test/sidebar/folded-strike.test.ts`'s first case took 1628ms, past the unit suite's 850ms bound. `test/stylesheet.ts` now parses and cascades once at its top level (`coldParseRules`), which vitest runs while it collects the file, outside every case's and hook's bound. Profiled run: that first case went from 233ms to 36ms (d6d8b5198b).
- A push of a growing metaprompt tree cost the response's whole length: every push laid out every branch again (about 5.5 of its 7.4ms split each word into characters whose widths almost no line needs, about 1.6 looked for links in text that holds none), then parsed, marked, compared and revealed every line. 300 pushes growing one tree to 78 branches took a mean of 12.1ms each, 22.3 over the last ten; they now take 2.2, 1.9 over the last ten, and no longer grow with the length (headless WebKit, 2026-12-23, one run each, load average about 30). What holds it there:
  - A branch's layout is kept by EVERYTHING it is computed from (`TreeLayouts`, src/metaprompt-tree.ts), and nothing clears it by hand: a new input to a line's layout goes into its key, or into `TreeMeasure.basis` when it changes what a piece measures.
  - Only pieces the slot has not measured are probed, and a word's characters only when the word is wider than a whole line.
  - Only lines whose HTML changed are parsed, marked and reconciled (`SlotDraw`, src/bubble/slot-draw.ts). A mark that reads the whole tree (`addSlotMark`) makes a paint a whole one, so give it the narrowest `active` it can have; a slot that grows by many pushes, its own mark reading one line at a time, says so with `markSlotByLine`, and what that mark reads beyond the line goes in `measureSlotPiecesMarked`'s `reads`. The slot is watched for changes anyone else makes in a line, so such a line is drawn again.
  - A frame of the type-out walks only the lines its cut moved over.
- A push of workspace mention targets re-linked every drawn text and repainted every slot holding a tree, each with a forced layout, whatever had changed: 41ms a push and 1.6s at most over 728 pushes in three days, on every open page at once (2026-12-23). A push now compares names, reads the scopes' text without layout, and redraws only a scope a changed name occurs in (`applyMentionTargets`, src/feed/workspace-mentions.ts). WebKit, a feed of 220 responses (55 trees, 300K characters) against 170 names: a workspace created or renamed 739-905ms -> 2-4ms, a standing alone 767ms -> 1ms, a name lost from 9 responses 736ms -> 7ms. The first targets to reach a feed already drawn still redraw every response that names a workspace (771ms -> 671ms), so the feed's first open carries them (`OpenFeedSuccess.mentions`) and the page takes them before it places a row.
- A page linked its workspace names only once their stream first pushed, 120ms after its first rows were placed, and drew 6 of the 9 texts drawn by then again; 107 live pages spent 74ms each on it (2026-12-26). Taking the names from the open's answer alone moved 30ms of it in front of the first row: the expressions that find a name were built for all 150 names, though no text was drawn yet. Built only for a name a text may hold (`nameTest`), taking them costs 1ms, and the first painted frame of a 50-row feed came 109-128ms after the open's answer, from 180-210ms (headless WebKit, three loads each, load average about 15).
- One alternation of every workspace name, with a lookbehind, ran over every text of every paint: 8ms of a 16ms paint of 50K characters. Reading each word once and looking it up (`nameScanner`, src/feed/mention-names.ts) answers the same matches for about 1ms (same measurement, 2026-12-23). A lookup by word beats an alternation of names whenever the list grows with use.
