# The news digest service (`src/services/news-digest`)

The daemon reaches this service over its socket and never links its code. Paths are from the repository root. What every auxiliary service keeps is `src/services/AGENTS.md`, and what the daemon and the services share is `src/shared/`.

## The news digest is its own service (`src/services/news-digest`, `src/services/news-digest/internal/newsdigest`, `src/services/news-digest/internal/newsdigestrpc`, `src/services/news-digest/internal/newsdigeststore`, `src/daemon/internal/newsdigestfront`)

A daily digest of Claude news (new features, and above all announced changes
to the Agent SDK and Claude Code this backend runs on), drawn as one overlay
over the feed in every webview until one of them dismisses it. Contract:
`frontend.v1.NewsDigestOverlay`, `zettel.v1.NewsDigestStanding`
(`WatchDaemonResponse.news_digest`), `DismissNewsDigest`,
`RefreshNewsDigest`; design records `docs/design/protobuf-design/news-digest.md` and
`docs/design/protobuf-design/news-digest-service.md`.

- THE DAEMON DOES NOT MAKE THE DIGEST. The fetch, the condensing, the cadence
  and the standing digest run in the news digest service,
  `com.zettel.news-digest` (`src/services/AGENTS.md`), a Go module of its own
  that imports no core proto (its closure holds `newsdigest.v1` alone, proved by
  `go list -deps ./cmd/zettel-newsdigest | grep src/proto/`), so a daemon
  restart or deploy never interrupts a run or loses the cadence.
- THE DAEMON IS A PASSTHROUGH (`src/daemon/internal/newsdigestfront`). It follows
  `newsdigest.v1.NewsDigest.WatchDigest` on a socket a socket holder owns and
  translates each standing into `zettel.v1.NewsDigestStanding`, stating the
  one fact the service does not know: the header's Agent SDK version
  (`workspace.Fleet.SDKVersion`; the version drawn is the one known when the
  digest is served). It passes the dismissal, the refresh and a new Emacs's
  redisplay through. A standing the service did not serve is never drawn: the
  client publishes `none` the moment a serving connection ends, and the
  service's absence is recorded, never covered by a fallback. The watch dials
  only after the boot's standalone step has ensured the holder (`afterGate`).
- THE SERVICE'S STATE IS ITS OWN FILE, `<state root>/news-digest.db`
  (`src/services/news-digest/internal/newsdigeststore`). On its first start with an empty file it copies
  the digest tables (`news_digest*`) the daemon's `wsm.db` held, once and
  read-only; the daemon's tables stay in its add-only schema, unused. The stored
  overlays decode across the two spellings because they share field numbers
  (`newsdigestfront.TestDigestMirrorsFrontend` holds that).
- Every model call is the service's own run of the vendor CLI
  (`src/shared/headless`, free of core protos through `src/shared/vendorcall`), billed
  to `CLAUDE_CONFIG_DIR` (`--config-dir`). Its calls are recorded in the
  service's log (`daemon.newsdigest.service.spend`), not in the daemon's vendor
  spend series.

**Sources.** `newsdigest.DefaultSources`, the design record's eleven: Atom
release feeds, the status RSS, the npm `time` map, the Claude Code
`CHANGELOG.md` (`## ` headings), and five pages with no feed. A FEED entry is
new when its id was not read before (on a source's first reading: dated after
the previous digest's end, or one cadence ago); a PAGE's new text is the
blocks its stored snapshot did not hold (a first reading is only the
baseline). Each fetch has its own 20s bound. A source that fails is an INFO
record and a `failed` source row, and the digest goes on; every source failing
is ERROR and `no_source_read`. The real sources' fetches ask the vendor guard
(`news_digest_fetch`), so no test reaches Anthropic.

**Condensing.** Sonnet (`headless.ModelSonnet`, through `src/shared/headless`,
billed to `--default-config-dir`), from the brief
`harness/prompts/news-digest-from-sources.md`. The answer is JSON validated HARD: an
unknown field or kind, a repeated kind, an empty section, an item without a
title, summary or link, a blank effective date, or a link that is not one of
the URLs the sources gave each refuse the whole answer as `model_failed`
(ERROR `daemon.newsdigest.model`); there is never a guessed digest. Sections
are ordered backend first; their headings and the title are the daemon's. A
digest nobody dismissed is handed to the next run's model to keep, and the
new digest's period starts where it did. The same answer marks every item that
could REGRESS Zettel with a one-line `risk` (blank or multi-line refuses
the answer); the per-run sections on the wire carry no mark.

**Since last week** (`week.go`, `NewsDigestOverlay.week`). Every digest-making
run keeps all its items in the service's `news_digest_items` with their run's
end and mark, pruning rows older than 14 days in the same transaction. The
weekly section is the marked items of the runs that ended in the past 7 days
plus this run's. Items of ONE run come from one answer that already merged
them, so they are told as is; items spanning runs go to a second Sonnet call
(`harness/prompts/news-digest-week-risks.md`, site `news_digest_week`) that groups
them by story: every item in exactly one group, a dated member's date kept
verbatim, links composed by the daemon as the members' union, all validated
HARD as `model_failed`. No marked item is the `quiet` arm, whose text names
the history's start (`news_digest.history_since` in the service's file) when it began inside the
week. A failed merge fails the run as a condensing failure does.

**IPO outlook** (`ipo.go`, `NewsDigestOverlay.ipo`). Every digest-making run
asks a third Sonnet call (`harness/prompts/news-digest-ipo-outlook.md`, site
`news_digest_ipo`) for the current best guess at when Anthropic and OpenAI go
public. It is the one headless call given a tool (`headless.KindToolCalls`): `headless.Request.Tools`
makes `WebSearch` alone available and pre-approved, because the watched
sources carry no IPO reporting. The latest digest's outlook (wsm
`latest_overlay`, so a dismissed one still counts) is handed to the call so a
guess moves only when the reporting does. The answer is validated HARD (both
companies, a one-line estimate, a basis, at least one link through
`validLink`, the one https check every model-written link passes); its links
come from the model's search, so they are not checked against the sources'
set. A failure fails the run as `model_failed`; the outlook is INFO
`daemon.newsdigest.ipo` with both estimates.

**Cadence and exclusivity.** One run every 24h from the previous run's END,
read from the service's file (`news_digest.last_run_end`) at every look, a look never more
than 15m away (a sleeping machine does not advance the monotonic clock). A
run with nothing new, or none worth reporting, stands nothing and is still
recorded. A model failure or no source read records only the run's end, so
the cadence moves but the same material is read again. One run at a time:
`TryLock` in process, and `<state root>/news-digest.lock` (`src/shared/recordlock`)
across processes; a scheduled run re-reads the cadence UNDER that lock and
does not run (republishing the standing instead) when another process's run
just ended. The service is one process, so no daemon handover decides who
starts a scheduled run. A `RefreshNewsDigest` runs whatever the cadence and
moves it.

**Standing.** The standing overlay is stored encoded in the service's file
until dismissed, republished at the service's start (so it survives restarts),
and pushed on WEBVIEW `WatchDaemon` streams only. A dismiss naming the newest digest takes
it down everywhere (twice is success); any other id is `unknown_digest`.
