# agent-shim/claude/shim-sidecar/

The Claude FILE-PLANE READER (Go, singleton, launchd-managed). It observes what
the vendor's agent binary writes to disk, tails it with cursored,
truncation-aware reads, converts each record into `conversation.v1` vocabulary,
and writes it to the store as `store.v1.StoreEntry` batches with the reader
position riding the same transaction.

It is a COPIER. It has no view of process liveness, no session semantics, and
owns no database. Its daemon calls are the read-only `WatchWorkspaceRoster`
lookup needed to obtain a daemon-minted ref, the read-only `LocateWorkspace`
lookup for a directory that lookup misses, and `ClientLog` for file-scoped
diagnostics; the daemon persists those records into workspace `sidecar.log`.

A MERGED WORKSPACE IS ROUTED THROUGH THE REGISTRY (2026-11-16, the roster's
split into snapshot streams). A merged workspace is in no roster stream, so a
directory the first push's streams do not carry is asked of
`LocateWorkspace{At: dir}` ONCE, never retried, under `locateTimeout` (600ms,
about 2.4x one in-budget hold of the daemon's state-database connection plus
the sub-millisecond indexed read it answers from), and its record
goes to the workspace the registry answers. A locate that fails (transport, no
success arm, more than one workspace at the directory) is recorded at error as
`workspace-locate-failed` (global, `path` and `rpc` keys) through the canonical
logger, and only then does the record fall back as `forward_undelivered`; a
registry that holds no workspace there falls back with nothing recorded
(`internal/daemonclient/client.go` `locateWorkspace`).
The only thing it concludes on its own is that it STOPPED SEEING a detached run.

Dual-plane relationship with the shim: `StoreEntry.plane` names the producer.
The SHIM (stream plane) watches the SDK live — first to know, authoritative for
session and turn LIFECYCLE, and the only source for anything not yet on disk.
The SIDECAR (file plane) reads what the vendor itself recorded — authoritative
for conversation CONTENT, EXCEPT where the transcript's rendering of a unit is
lossy against what the stream plane already holds; that unit is stream-owned and
the file plane writes no part of it (`internal/convert/streamowned.go`). Both write through the same envelope, into one
upsert-key space, over one write path.

THE TURN STAMP (`StoreEntry.turn`) is set only for a turn the vendor's own
records name — an adopted external prompt's uuid (the FIRST version's, for an
edited or re-sent one — `internal/convert/resend.go`), followed by `promptId`
and `parentUuid` (`internal/convert/turn.go`). A Zettel turn's id is in no
vendor record, so its rows stay unstamped here and the store keeps the stream
plane's stamp.

The sidecar is 100% specific to Claude's file formats BY DESIGN; its entire job
is converting that vendor reality into the vendor-agnostic contract.

## The store surface: two verbs, over Connect

`internal/storeclient` is a `storev1connect.ShimStoreClient` over an
`http.Transport` whose `DialContext` opens the store's unix socket. Plain
Connect protocol, binary codec, HTTP/1.1 — both verbs are unary, so no h2c
upgrade is involved.

- `WriteBatch`, `GetSidecarCursors`, `GetShellRunClaims` and
  `GetRunSettlements` are the WHOLE surface. The read side
  (OpenAgentSession / WatchAgentSession / ReadAgentPage / GetWorkflow /
  GetLiveWork) is the SHIM's; the sidecar never calls it. In particular the
  sidecar never calls `GetLiveWork`, so it holds no authoritative open-task
  snapshot and re-derives its files and cursors itself; what SETTLED it asks
  `GetRunSettlements` (`settle.go`, below).
- THERE IS NO CONNECTION TO HOLD AND NO HEALTH VERB TO ASK. The
  length-prefixed Any-over-UDS framing, its Subscribe/Ack dial protocol,
  `ConnectionHeartbeat`, `Health`, `ErrNoHealthProbe`, `ErrNotConnected`, the
  15s beat timer and the beat-driven teardown are DELETED. Streams and the
  transport own liveness: LIVENESS IS WHETHER THE LAST RPC WORKED. Do not
  reintroduce a probe, and do not add a health rpc to the contract.
- THE RESPONSE IS ALWAYS READ. A failure arm is a `storeclient.RefusalError`
  (the store was reachable and said no); a transport error is a plain error; a
  response carrying NEITHER arm is raised, never read as an empty success.
- `WriteBatch` success means DURABLE — records and cursor advance in one
  transaction — and a replayed batch fully absorbed by `write_id` is the SAME
  success arm. Failure means NOTHING was committed, so the sidecar does not
  advance, holds NO retry buffer and spills NOTHING: its sources are durable
  files it re-reads from the last committed cursor.
- A SUBAGENT TRANSCRIPT'S BATCH STATES ITS LOCATOR (`EntryBatch.agent_locators`,
  `agentLocators` in `cycle.go`): the vendor task id of `agent-<id>.jsonl`
  paired with the spawning call its meta names. Every batch of the file states
  it, so it is durable with the agent's first rows and the store absorbs the
  re-statements. The shim resolves a SendMessage-resumed agent it never saw
  spawn through the store's `GetAgentByVendorTask` over this pairing, and never
  reads a vendor file itself. A workflow agent (no spawning call), a main
  transcript and a spool state none.
- Producer string: `shim-claude-sidecar` (`storeclient.Producer`).
- THE AGENT REGISTER IS SOMETHING THE SIDECAR WRITES, NOT SOMETHING IT READS.
  A book comes into existence when a page-line write (or a spawn frame) first
  names its agent; until then the store has NEVER HEARD OF that agent and
  `OpenAgentSession` REFUSES it as `unknown_agent`. HEARD-OF BUT UNWRITTEN IS
  NOT THE SAME STATE: an agent already in the register serves an EMPTY page,
  never a refusal. Production is unaffected — the sidecar never opens a book —
  but the integration harness reads books back, and it must not confuse the two:
  a POLLING read (`awaitBookLines`, `awaitBookUnits`, `awaitBookLine`, via
  `bookLinesIfKnown`) treats `unknown_agent` as "the first batch has not
  committed yet" and keeps waiting, while a ONE-SHOT read (`openBook`,
  `bookLines`, `watchBook`) fails the subject on it, because naming an
  unregistered agent there means asserting against a book nothing ever wrote.
  NEVER seed a book by any path but a real write.
- `ZETTEL_STORE_SOCKET`, when set, is the DEFAULT of `--store-socket`; an
  explicit flag beats it. Default when unset:
  `$ZETTEL_HOME/sock/store.sock` (`XDG_CACHE_HOME` honored).

## Flags

The launchd plists reference these; every one has an env var standing in for
it, and AN EXPLICIT FLAG ALWAYS BEATS THE ENV.

| flag | env | default |
| --- | --- | --- |
| `--store-socket` | `ZETTEL_STORE_SOCKET` | `$ZETTEL_HOME/sock/store.sock` |
| `--config-roots` | — | `~/.claude,~/.claude-chesscom` |
| `--spool-root` | — | `/tmp` |
| `--state-dir` | `ZETTEL_STATE_DIR` | `$ZETTEL_HOME/state` |
| `--log` | — | `$ZETTEL_HOME/log/shim-claude-sidecar.log` |
| `--rescan-interval` | — | `30s` |
| `--pprof` | `ZETTEL_SIDECAR_PPROF_ADDR` | OFF |
| `--stale-grace` | `ZETTEL_STALE_GRACE` | `30s` |
| `--stale-shell-silence` | `ZETTEL_STALE_SHELL_SILENCE` | `30m` |
| `--stale-agent-silence` | `ZETTEL_STALE_AGENT_SILENCE` | `60m` |
| `--stale-workflow-silence` | `ZETTEL_STALE_WORKFLOW_SILENCE` | `60m` |
| `--unowned-spool-window` | `ZETTEL_UNOWNED_SPOOL_WINDOW` | `60s` |
| `--recover-backoff-min` | `ZETTEL_RECOVER_BACKOFF_MIN` | `250ms` |
| `--recover-backoff-max` | `ZETTEL_RECOVER_BACKOFF_MAX` | `10s` |

The seven windows take GO DURATION SYNTAX (`250ms`, `1m30s`). UNSET KEEPS THE
PACKAGE DEFAULT — zero is the only meaning "unset" has, and `internal/stale`,
`held.go` and `cycle.go` fill their own defaults, so there is one place that
knows each. A MALFORMED OR NEGATIVE VALUE IS A BOOTSTRAP ERROR: the process
states it once on stderr and exits non-zero rather than starting on a window
the operator did not choose. They exist so the integration suite can exercise a
policy that is otherwise measured in half-hours; nothing in production passes
them.

The last two are the STORE-RECOVERY LADDER's floor and ceiling (`cycle.go`,
`recoverBackoffMin` / `recoverBackoffMax`). They were the only windows in this
process with no override, which is why the outage subjects — which run a REAL
sidecar, so the injected clock the cycle's unit tests advance does not reach it
— used to wait out real rungs of production's ladder. A CEILING BELOW THE
EFFECTIVE FLOOR IS REFUSED, not clamped: it describes a ladder that cannot
climb, and the check is against the effective pair, so a floor above the
DEFAULT ceiling is refused as well.

`--pprof` opens the surface the store has too (`zettel/logging/pprofsurface`): a
unix socket path or loopback `host:port`, opened before the boot walk, recorded
once as a `pprof.enabled` WARN; an unsafe bind is refused. No plist names it: on the live
system run `launchctl setenv ZETTEL_SIDECAR_PPROF_ADDR <addr>` and restart
the sidecar agent (`launchctl unsetenv` turns it back off).

## Build reporting

The sidecar has no connection to the daemon at all, so it reports the build
it is running through a FILE: `reportBuild` (`buildreport.go`) writes
`<run dir>/shim-claude-sidecar.build.json` — this process's pid and the
content hash of its own executable — as soon as the canonical logger exists
and before the sidecar starts its discovery loop. The run dir is
`zettel/logging/buildreport`'s `ResolveDir` (`$ZETTEL_LOCK_DIR`, else
`$ZETTEL_HOME/run`), the same directory the kernel locks already live
under.

The daemon's deploy reads this file and compares it against the build it just
made to decide whether the launchd-managed sidecar is stale and needs a
restart. A failure at any step (resolving the process's own build, resolving
the run dir, or writing the file) is logged once at `error` through the
canonical logger and swallowed: the sidecar keeps booting regardless, because
a service that cannot report its own build still has every reason to keep
tailing transcripts with the one it has. The daemon simply reads the missing
or stale report as "not running the fresh build".

**Every harness that boots a real sidecar (or the real store it talks to)
must set `ZETTEL_LOCK_DIR` to a private directory.** Without it, a real
process spawned by a test resolves the run dir to the developer's actual
`$ZETTEL_HOME/run` and overwrites their real build-report file.

## The cursor-first production cycle, and the store-unreachable invariant

`cycle.go`. EVERY PRODUCTION CYCLE BEGINS WITH A SUCCESSFUL
`GetSidecarCursors`. Any store error — refused or unreachable, cursor read or
batch write — SUSPENDS ALL PRODUCTION until a full
recover-cursors-then-rescan succeeds. While production is suspended the
sidecar reads nothing, loudly.

It is structural rather than a retry around a special case:

- `cursors` is nil unless a cycle recovered it, and only `beginCycle` sets it;
- `watchTargets` is the ONLY place a tailer is ever built, and it asserts that;
- suspension DROPS every tailer with the cursors, so a resumed cycle rebuilds
  each one from the position THIS cycle's store handed it — never from a
  remembered one;
- after construction a tailer advances only through `Commit`, which a read
  calls only on a durable `WriteBatch` success;
- every step of a turn runs through `producing`, so nothing reads, sweeps or
  rescans while production is suspended.

Boot ordering is therefore irrelevant by construction: a store that starts late
simply means the first cycle has not begun yet, which is the same state a store
that dies mid-run produces, handled by the same code. There is no boot path to
get wrong.

- THE CYCLE'S CURSOR SNAPSHOT IS NOT THE WHOLE ANSWER. It is taken once, when
  the cycle begins, so a file that appears afterwards — a spool whose hold
  expired, a transcript the vendor RENAMED mid-cycle — is absent from it.
  ABSENT FROM A SNAPSHOT IS NOT "THE STORE HOLDS NO CURSOR": a miss asks
  `GetSidecarCursors{file_id}` for that one identity before a tailer is built,
  the answer is remembered for the rest of the cycle, and only a REACHED store's
  empty answer means offset zero. A store that cannot answer leaves the file
  unwatched and abandons the rest of the pass, because production is suspended
  from that moment.
- THE CURSOR IS FOUND BY `file_id`, NEVER BY PATH. The store keys its cursor row
  by the file's dev:inode precisely so a rename cannot lose it, and
  `CursorState.path` is where the file was last SEEN — a thing to display.
  Keying the recovered-cursor index by path made every renamed file read as one
  nobody had ever read.
- NEVER BUILD A TAILER FROM A POSITION THE STORE DID NOT HAND US. The
  predecessor of this design recovered cursors once at boot and, on failure,
  re-read every watched file from offset 0 — a fallback masking a down
  dependency, which re-ingested whole conversations in production.
- "COLD" means exactly one thing: a REACHED store that genuinely holds no
  cursor for a file. That is the backfill path and it reads from offset 0
  honestly.
- AN OUTAGE ENDS WHEN THE STORE IS PROVEN TO TAKE RECORDS (`recovered`): it
  accepted a write, or, if no write had failed, a turn came to rest
  (`noteAtRest`). After a failed write rest proves nothing, for what was refused
  may be offered again only later (a re-derivation's next step, a held record's
  delivery, the next LOST sweep). A cursor read that succeeds proves nothing: a
  store whose disk is full answers every read and refuses every write, and
  ending the outage there had the loop convert and offer the same batch for ever
  with no wait between. So a write refused in a cycle that opened inside an
  outage climbs that outage's ladder (`climb`), exactly as a failed cursor read
  does, and only the first refusal after a proven store is retried at once.
- Recovery is a jittered ladder (250ms doubling to a 10s ceiling, held
  forever, no attempt budget), and the schedule is a DEADLINE THE LOOP
  COMPARES AGAINST, never a timer someone must re-arm: a lost re-arm silences
  recovery with no state left saying one was owed, and that is exactly what a
  production store bounce once produced.
- One WARNING opens a suspension, one normal record closes it
  (`production suspended` / `production resumed`). The levels of the retries
  between them are "Logging"'s.

### The refusal KIND decides what happens (ruling R-S2)

`WriteBatchFailure` carries a `kind` oneof, and it is not decoration: it says
whether a retry can help. The two arms drive OPPOSITE reactions, so the kind
travels on the typed error (`storeclient.RefusalError.Kind`, and
`storeclient.InvalidRequest(err)`) rather than being re-derived from `detail`,
which the proto documents as never switched on.

- `storage_failure` — the transaction failed in the DATABASE and a retry may
  succeed. This is the ordinary outage: production suspends and the
  recover-cursors-then-rescan cycle above runs until it comes back.
- `invalid_request{field}` — the batch violated validation and the store can
  NEVER accept these bytes. That is a PRODUCER DEFECT, so:
  - production is NOT suspended (the store is reachable and answering, and
    stopping the whole file plane over a defect in one file would be a lie
    about the dependency);
  - ONE ERROR record is written, `operation: "producer-defect"`, carrying the
    store's `field`, the `write_ids` of the whole refused batch (a batch is
    refused whole, so naming one record would misreport it), the `path`,
    `file_id` and `offset`;
  - A REPEAT OF THE SAME DEFECT FOR THE SAME FILE IS RESTATED ONLY ON POWERS
    OF TWO, and every record carries `repeat_count`. A park normally states
    the defect once and that is the end of it — but a park is not permanent:
    the un-park below re-reads the file, and if the identity that decides its
    book oscillates the same refusal returns on every poll. That is a record
    per second for a condition that never changes, which is the exact drowning
    the park exists to prevent arriving through the un-park door. The ladder
    keeps such a defect visible (1, 2, 4, 8 ...) without letting it become the
    log's entire content, and the count says "seen ten thousand times" without
    ten thousand records. A defect naming a DIFFERENT `field` is a different
    bug and is always stated, starting its own tally;
  - THAT FILE's tailer is PARKED for the life of the process. Nothing more is
    read from it, because re-reading the same durable bytes re-mints the same
    rejected batch forever — a tight identical replay loop that makes no
    progress and drowns the log. Its cursor stays exactly where the store has
    it, so a fixed sidecar resumes from the same byte;
  - every OTHER file keeps being read;
  - parking is PROCESS-scoped, not cycle-scoped: an outage in between does not
    make the defect go away, so a suspension that drops every tailer must not
    quietly un-park the file.
- A failure carrying NEITHER arm is illegal on this contract. It is stated at
  ERROR as a contract violation and then treated as `storage_failure`, so the
  sidecar keeps recovering rather than parking a file on a verdict the store
  never actually gave.
- Inferred records (the LOST sweep, a cancelled terminal) name no file
  position, so there is no tailer to park; an `invalid_request` for one is
  stated as the same producer defect and simply not restated.
  Where one write concludes many runs (a LOST sweep, the shells from before the
  boot), a refused batch is written again in halves until the refused run is
  alone, so one run's defect never keeps the others open
  (`writeLostTerminals`).

## Restart correctness: the boot rewind

Every watch that RESTORES a cursor is rewound, once, before its first read:
`tail.RewindToTurnStart` moves the restored cursor back to the first record of
the in-progress turn — ONE bounded backward scan (`tail.DefaultRewindWindow`)
ending at the committed offset, targeting the last user-prompt record within it.
The scan reads from the cursor back, 64 KiB first and then as much again as it has
read, and stops at that record, so a turn that began close by costs one piece.

- WHY: the cursor is exactly-once for BYTES, but the converter's joins are
  in-memory. A tool result whose call was converted by an earlier converter has
  no open call to settle. Re-reading the in-progress turn re-warms those joins.
- IT BELONGS TO THE WATCH, NOT TO THE FILE OR THE PROCESS. `watch()` builds a new
  tailer and a new converter every time: at a restart, after a store outage
  (`suspend` drops every watcher), at a renamed file's new path, and when a
  dropped file is watched again. Until 2026-12-24 a mark by `file_id` kept it to
  one rewind per process, so every later watch of a file in mid-turn started
  cold and the result of a call read before then was stored as
  `orphan_tool_result` residue: the settle was lost.
- WHAT AN OUTAGE READS AGAIN, at most, for each transcript that is not at rest
  (below): one backward scan, of the whole `tail.DefaultRewindWindow` (4 MiB)
  only where the prompt is far back or not in it, and the
  bytes from the prompt found in it to the cursor, so 4 MiB more. A transcript at
  rest costs one `stat`. The next outage starts from the committed cursor again,
  so repeated outages never reach further back. (A prompt line over 1 MiB can be
  the exception: a batch bound may cut it, and the next rewind then finds the
  prompt before it.)
- A FACT READ AGAIN IN ONE PROCESS IS THE SAME FACT. A launch, a stop and a
  conclusion are remembered by task id and a settled run is never tracked again.
- A SHELL'S STOP OR TASK NOTIFICATION READ AGAIN NEVER REPLACES THE RUN'S
  TERMINAL, in this process or the next. The vendor may have removed the spool
  since, so the fact would look like the run's whole account. The store is asked
  first (`commitStated`, `GetRunSettlements`), and a run it holds as ended ON
  EVIDENCE is left as it is. One it holds as LOST gets the fact's
  terminal: LOST says only that the reader stopped seeing the run. A store that
  says neither (`RunSettlement.ending` unset, an older one) is answered as for
  LOST, at WARN, never as if it had said "on evidence".
- SO A HEAL DOES NOT RE-DERIVE A TERMINAL MINTED FROM A NOTIFICATION ALONE: the
  record holds that run as ended on evidence, and its row stays as the older
  conversion wrote it.
- WHY IT IS FREE: every record mints a DETERMINISTIC `write_id` from its source
  coordinates, so the re-emitted records are absorbed as the same success arm
  rather than duplicated.
- The store's cursor row is NOT rewritten; only the in-memory position moves,
  and the next successful batch advances the durable cursor normally.
- Spools are never rewound: they carry no turns, and a resumed spool's tail
  reseeds its window from the file's prefix (see "Detached shell spools"). When the window holds no turn start the store's cursor stands —
  reading from an arbitrary older position would be worse than not rewinding.

### It is for files that can carry a turn in flight, not for the corpus

The joins the rewind re-warms exist only for a turn this reader was half-way
through. A transcript that stopped growing hours ago, whose restored cursor
already sits at its end, holds none — and rewinding it anyway is how a restart
came to re-read the owner's entire history. Realtest 9, sweep rt-run37: a deploy
restarted the sidecar at 23:44:21, catch-up did not end until 23:46:45, the first
rescan rewound 1353 transcripts of which 1132 had last grown over 108 hours
earlier, and each produced a `residue-drop-summary` for two records it stored
none of.

- A TRANSCRIPT IS REWOUND IFF IT COULD STILL BE MID-TURN: its mtime is within
  the LOST tracker's own `AgentSilence` window, OR its restored cursor is behind
  the file's current end. The second arm is what makes the first safe — durable
  bytes this reader never converted ARE the half-converted turn, however old the
  file is — and the window is REUSED, not duplicated: "an agent has stopped
  working on this" is a bound this process already owns (`Tracker.Windows()`).
- WHAT THE WINDOW GETS WRONG: a call that waits longer than `AgentSilence` with
  nothing written (a permission nobody answers, a long foreground subagent)
  leaves its transcript at rest in mid-turn. If its watch is replaced meanwhile,
  the result that comes later settles nothing.
- A FILE WHOSE mtime AND SIZE CANNOT BE READ IS REWOUND, and the refusal to read
  them is stated. Nothing there can prove the file cold.
- DISCOVERY IS NOT NARROWED BY ANY OF THIS. Every file is still enumerated,
  classified and watched; a file at rest is watched FROM ITS CURSOR, and the
  ordinary poll reads it the instant it grows. Narrowing discovery "only serves
  to obfuscate inefficiency" (owner's standing rule) and nothing here does.
- THE SHAPE OF THE WALK IS STATED ONCE. Both per-file decisions are verbose, so
  one INFO `boot-rewind-summary` at the catch-up edge carries the two counts —
  rewound, and at-rest — beside the other summaries the walk owes. Each
  transcript counts once, by `file_id` and its latest decision, though an outage
  or a rename had the walk watch it twice. A rewind after the edge is in no
  count; each states its own `boot-rewind` record.

## A conversion change heals the store

A fix to the conversion only ever reached bytes read after it: a re-read writes
the NEW keys, and the rows the old conversion wrote under the old keys stood
forever (owner ruling 2026-09-27: the 214 `prompt:` rows minted for task
notifications, command envelopes, local-command output, bare `/compact` lines
and interrupt markers). So every row and every cursor records the conversion
that produced it, and a transcript whose rows predate the current conversion is
RE-DERIVED (`heal.go`, `internal/convert/version.go`).

- **ONE VERSION, `convert.ConversionVersion`.** Bump it whenever a record
  converts differently — becomes a different row, stops becoming one, or changes
  one's content — and never lower it. A bump re-reads every transcript whose
  rows predate it, which on the owner's machine is the whole corpus once.
- **EVERY ENTRY IS STAMPED AT THE ONE DOOR.** `storeWrite` sets
  `StoreEntry.conversion_version` on every entry, and `writeBatch` states the
  advance's `CursorConversion` on every cursor: `current`, or `healing` with the
  offset the older conversion had read to while the re-read is short of it. The
  store refuses a file-plane entry without a version and an advance without a
  conversion. The version is also digested into every `write_id`, so a re-read
  under a new conversion is a new write the store's ledger does not absorb as a
  replay; a row whose content did not change is RESTAMPED by the store (new
  write id and version, no `write_seq` bump, nothing published).
- **WHO OWES A HEAL (`healOwed`).** A session or subagent transcript whose
  stored cursor names an older version (or none: a cursor stored before
  versions existed reads as 0) at an offset past 0. A spool and a journal are
  never re-read: their cursors state the current version on their next batch. A
  cursor from a NEWER version (a rollback) is resumed as it stands, stated once
  at `conversion-heal`, and nothing is re-derived. A file never read owes
  nothing.
- **THE RE-READ STARTS AT 0 AND IS RESUMABLE.** A fresh heal restores the
  tailer at offset 0 with no boot rewind; each batch commits `healing.through`
  in the same transaction as its rows, so a restart resumes at the last
  committed offset (rewound to its in-progress turn like any restart), and the
  batch that reaches `through` states `current`. A file now shorter than
  `through` (rewritten or truncated since) ends the heal at its end
  (`healShort`) rather than waiting for bytes that no longer exist.
- **WHAT IS RETIRED (`convert.RetiredKeys`).** For each re-read record, the keys
  minted from that record's uuid ALONE — `prompt:<uuid>`, `peer:<uuid>`,
  `session:api_error:<uuid>` — that its current conversion does not carry. A key
  another record can also produce (a context cut) is never named. The handler
  puts them on `Context.Retired`, the tailer carries them out on
  `PollResult.Retired`, and only a batch that began below `through` sends them
  (`EntryBatch.retirements`): bytes read for the first time produced no row to
  retire. The store retires only a page line the FILE plane last wrote under a
  LOWER version, so naming a still-valid or stream-owned row is a no-op there;
  a retired row leaves every page and reaches every standing watch on the
  `retired` arm, which the shim relays and the daemon's feed removes.
- **A HEAL NEVER HOLDS A LIVE FILE BACK.** `readChanged` skips a healing
  watcher; `healStep` runs after it on half a read slice (`healBudget`),
  one file at a time, active conversations first, at least one bounded batch a
  step, and rests between two steps `healSpacing` times as long as a step took.
  A dormant transcript that owes a heal is admitted to the watched set for it
  (`owesHeal`, asked through `healDebt`, which reads no file's identity in a pass
  whose recovered cursors owe nothing), is never drained while it is owed, and
  drops back to dormant once it has finished and drained. The cycle's cursor
  index follows
  every durable advance, so a file re-admitted later in the cycle does not
  start a heal it already did.
- **IT IS STATED PER FILE.** One INFO `conversion-heal` when a heal begins or
  resumes, VERBOSE per batch, one INFO when it ends (batches, retirement
  candidates named, legacy book-conflict skips). A heal-end write that fails is
  the `store-write` ERROR every failed write is.

## The hold

A record can be UNSETTLED at the end of a batch: its meaning depends on the
line after it (today: the compaction boundary and its following summary, written
~1ms apart, so a read the kernel prompted lands between them nearly always). A handler may HOLD the trailing
frame; the cursor then advances SHORT of what was read, to the held frame's
offset, so a restart re-reads it too.

- THE REDELIVERY WAITS FOR A RECORD, OR FOR ONE SECOND. The file is read again
  when a complete record follows the held one (`tail.Tailer.HoldStands`), or
  `lookInterval` after it was held. A change that brought no complete record
  does not use the redelivery up.
- BOUNDED TO ONE REDELIVERY. The second delivery sets `Context.HoldForced` and
  the handler MUST convert on whatever evidence it has; a hold that survives
  the forced delivery is refused (WARNING) and the cursor advances past the
  frame. A record held forever is a record never stored.
- AN OUT-OF-BATCH `HeldOffset` REJECTS THE BATCH (`tail.ErrHoldOutOfBatch`,
  ERROR record) as a producer defect. Obeying it would rewind over already
  converted records or park the cursor ahead of the frame it claims to hold,
  and each of those loses or duplicates records. The batch begins where the
  carried bytes do, so a held line that began in the carry is inside it, and the
  cursor goes back to that line's first byte.
- DEFERRING IS NOT SKIPPING, and the bound is what keeps that true.

## A drained file stays dropped until it is owed something again

`active.go`. A conversation whose shim is gone DRAINS file by file, and stays
`draining` while any file of it is still owed something, such as a run the LOST
policy tracks.

- A file dropped as drained is remembered on its draining conversation with its
  identity, its size and the offset the store held for it (`drainedFile`).
- `admits` is the one gate the dormant set and every scan go through. For a
  dropped file it asks `owedAgain`, which offers the file only when one of the
  three has changed (it grew, was truncated or replaced, or the store lost its
  rows), or when it cannot be read about (`watch-admit`, WARN once per path per
  distinct error).
- A shell's spool is owed a read again too once a stop or a notification of its
  run is pending (`endOwedAt`), and is not dropped while one is. A shell concluded
  LOST is tracked no more, so its spool drains before the transcript that may
  still state its end.
- While a conversation drains, a file of it with no drop on record is always
  read, such as one found for the first time after its session ended.
- The memory lives in the `drainingConversation`, so it ends when the
  conversation becomes active or is retired. A file that is gone is forgotten
  with it.
- A run whose LOST terminal the store REFUSED as an invalid request is dropped
  and remembered like any other file, so the drain does not mint the refused
  terminal again (ruling R-S2) unless its spool is owed a read again. An
  activation watches its spool again.
- A watched file SHORTER than its cursor, or replaced under its name, has not
  drained: its next read takes it from its start. A parked file is never read,
  so neither keeps it.
- A CONVERSATION IS RETIRED WHEN A LOCK, A RECORD OR A BACKFILL REQUEST IS TAKEN
  UP, OR AT A RESCAN'S END (`retireDrained`), never before a rescan has enumerated: the first rescan after a store outage
  starts with no watcher, so nothing yet says its files are owed nothing. One
  whose dropped file has moved since, or cannot be read about, is kept for one
  more full scan.

## Backfill requests

`backfill.go`. Only an active workspace's files are watched (`active.go`), so
a conversation whose shim has not started a session is never read, which
leaves it empty after the store loses its rows. To read such conversations
once, drop a file into `<state dir>/sidecar-backfill/` that names one vendor
session id per line. Write it under a `.tmp` name and rename it into place.

- Each named conversation that is not already active is entered as DRAINING.
  Its dormant files are admitted, read from the store's cursor, and dropped
  back to dormant by the ordinary drain bounds. There is no second read path.
  It enters with no file dropped as drained yet, so every file of it is read.
  One that is draining already is entered afresh, so its drained files are
  read again too.
- An applied request is removed. A request that cannot be read or parsed is
  renamed `.rejected` and recorded once at ERROR.
- THE SIDECAR MAKES THE DIRECTORY AND WATCHES IT, so a request is taken up as it
  is renamed into place. While the directory cannot be made or read, which is one
  ERROR, it is tried once a second.

## Discovery

`internal/discover`. BOTH account config roots are discovery roots
(`--config-roots`, default `~/.claude,~/.claude-chesscom`): the second
account's transcripts are invisible otherwise.

### Two discovery paths

- `Scan` (`RescanInterval`, 30s) is the FULL enumeration and the backstop. It
  answers every file of every shape under every root, refreshes the holds and
  the meta re-checks, and is the authority: whatever the kernel did not say is
  found here.
- `ScanChanged` (`change.go`) finds a file AS IT IS MADE. The kernel watches the
  directories the scan enumerates ("The loop", below) and names the ones that
  changed; only those are enumerated again, one `ReadDir` each.

A SCAN COSTS WHAT CHANGED, NOT WHAT IS THERE (`tree.go`, 2026-12-24). It keeps
every directory's listing and lists a directory again only when its stamp moved.

- EVERY DIRECTORY IS STAT'ED ON EVERY SCAN, so the scan stays the authority: a
  file created, removed or renamed at any level moves its directory's stamp.
- THE STAMP IS READ BEFORE THE LISTING, and a listing is trusted only when the
  stamp was already older than `filestamp.Margin` at that moment. A listing
  taken in the same clock tick as a write is used and taken again next time.
  `internal/filestamp` says why no write can slip through.
- WHAT NO DIRECTORY SHOWS IS ASKED EVERY TIME: a symlink's target, a meta's
  bytes, and a held transcript. A subagent's spawning call is read out of its
  parent again only when the parent, a meta or the transcript changed.
- THE SPOOL ROOT'S OTHER ENTRIES ARE NEVER TOUCHED. It is listed by names, and
  only its uid dirs are stat'ed.
- A DIRECTORY THAT CANNOT BE READ KEEPS ITS TARGETS, and nothing under it is
  asked about until it can be read. It is stated once per directory per
  condition at `warn` (`discover-scan`), repeats verbose, and once at `info` when
  it can be read again or is gone. A directory that is gone is otherwise an
  ordinary end and states nothing.
- ITS COST IS MEASURED: `zettel_sidecar_scan_seconds`,
  `zettel_sidecar_scan_directories_total` and `zettel_sidecar_read_bytes_total`
  (`/zettel-metrics` CATALOG.md). A `listed` count near the `statted` one says
  listings are not being kept.
- Every question a kept answer turns on goes through `internal/disk`, so a suite
  counts them (`disktest.Watched`) instead of timing them. The globs live on in
  `tree_test.go` as the oracle of what a scan answers.

WHY THE SECOND PATH EXISTS. Discovery ran only on the rescan, so a transcript the
vendor wrote one instant after a scan waited out the whole 30s before a byte of
it was read. Realtest 9, sweep rt-run36: a fresh workspace's first turn concluded
at 23:22:44, the vendor wrote `projects/<slug>/e37f7527-….jsonl` at 23:22:44, and
`tail-pickup` came at 23:23:14. The daemon, the shim and the webapp had already
drawn the prompt, the turn end and the final-answer mark — only the ANSWER TEXT,
which nothing but this process reads, was thirty seconds late.

- IT IS NOT A NARROWER SCAN. Nothing was removed from what discovery looks at:
  narrowing it "only serves to obfuscate inefficiency" (owner's standing rule).
  The DIRECTORY is watched, not the files that may come: a new file changes the
  directory it lands in, so one watch answers for everything under it.
- THE FULL `Scan` of a tree of 9,426 targets with nothing changed costs
  13–26ms (2026-12-24).
- ONLY WHAT IS NEW IN A NAMED DIRECTORY IS CLASSIFIED. Classifying resolves
  symlinks and reads a meta file. Doing it again for every file cost 0.58s of
  CPU over 21 changed directories (2026-12-24).
- A HOLD FOUND AT ONCE IS NOT STATED AT ONCE. The vendor writes a subagent's
  transcript and its meta file one after the other, and the enumeration lands
  between them. The hold is stated only when it still stands a second later.
- THE SPOOL ROOT IS DELIBERATELY NOT A CANDIDATE. In production it is
  /private/tmp, which changes whenever anything on the box writes a temp file, so
  watching it would re-crawl 23539 entries most seconds. Every directory BELOW a
  spool tree the scan has already seen is a candidate, so a new `<task>.output` in
  a known `tasks/` directory is found at once; a brand-new spool TREE waits for
  the next `Scan`.
- A VANISHED DIRECTORY IS AN ORDINARY END. Session directories, workflow
  directories and task spools are deleted constantly; a candidate that is gone
  is dropped from the set and states NOTHING. A directory that is real and
  UNREADABLE is a different fact — every file under it now waits for the full
  rescan — and is stated once per directory per condition at `warn`
  (`discover-change`), repeats verbose, exactly like the `discover-meta` holds.
- ITS RECORDS: one `discover-change` INFO when a directory change actually led to
  a newly WATCHED file (naming the directory and the count, written by the cycle,
  which is what knows), and one `discover-change` DEBUG per enumeration otherwise.
- BOTH PATHS BUILD TAILERS THROUGH ONE FUNCTION. `cycle.go`'s
  `watchTargets` is the only place a tailer is ever built and it asserts the
  store-unreachable invariant, and every caller is bound by every clause of it
  (including abandoning the rest of the work when the store cannot answer for a
  file's cursor).

Four kinds of file, all written by the vendor's agent binary:

1. session transcripts — `<config root>/projects/<cwd-slug>/<vendor session>.jsonl`
2. subagent transcripts — `.../<vendor session>/subagents/agent-<id>.jsonl`,
   with `agent-<id>.meta.json` REQUIRED
3. workflow journals and their per-agent transcripts — under
   `.../subagents/workflows/wf_<id>/` (`journal.jsonl` and `agent-<id>.jsonl`
   + meta)
4. task spools — `<spool root>/[claude-<uid>/]<cwd-slug>/<vendor session>/tasks/<task>.output`

BOTH SPOOL-ROOT SPELLINGS ARE ACCEPTED: `--spool-root /tmp` resolves
`claude-<uid>` itself, and a root pointed straight at the uid dir works too,
because neither spelling may make a spool invisible.

- NOTHING IS EVER DECODED FROM `<cwd-slug>`. The vendor builds it by replacing
  every byte of the absolute cwd outside `[A-Za-z0-9]` with `-` (underscores
  included, case preserved), so `/private/var/folders/_m/x` becomes
  `-private-var-folders--m-x`. THAT MAPPING IS LOSSY AND NOT INVERTIBLE: two
  different directories can render to one slug. The slug is matched
  POSITIONALLY and its content is never read; every identity comes from what is
  INSIDE it — the session uuid file names, `subagents/`, `wf_*`, `agent-<id>`,
  and the `tasks/` basenames. Never add a slug-to-path decoder, and never
  compare slugs across roots as though they were paths. ENCODING a known cwd
  and comparing it to the folder it sits in is not decoding: that is how a
  transcript's workspace is chosen (below), with the one shared spelling of the
  rule, `zettel/logging.VendorProjectSlug`.
- The `<vendor session>` directory segment of a spool path is not read either:
  it is the harness's RUNTIME session id (see below).

- A SPOOL PATH IS A LOCATION, NEVER AN IDENTITY. The spool layout embeds a
  session-shaped segment; it is the harness's RUNTIME session id, which
  disagrees with the transcript's whenever a session was resumed. Trusting it
  once filed one task under two ids. A spool `Target` therefore carries NO
  `SessionID`.
- A SPOOL'S KIND IS ITS TASK-ID PREFIX: `b*` shell output, `a*` an agent
  transcript, `w*` a workflow journal. ANY OTHER PREFIX IS A MAPPING THIS
  READER IS MISSING (ERROR record, once per path). It is still discovered as
  `tail.KindResidueSpool` so the reader states its decision, and it is NEVER
  READ: no conversion can be selected, so nothing could render it (see "Only
  what is rendered is read").
- A TRANSCRIPT THAT IS GONE BEFORE ITS FIRST BYTE IS AN ORDINARY END, NOT A
  HELD ATTRIBUTION (owner ruling, 2026-09-13). Workspace attribution is the
  FIRST thing done to a discovered transcript, and a vendor session directory
  deleted between the scan and that read leaves nothing to attribute and nothing
  to wait for — no bytes were skipped, because none were ever read. So an
  `fs.ErrNotExist` from the attribution read is stated at INFO with
  `reason=transcript_vanished`, once per file, and summarized when it is startup
  backlog. A transcript that is PRESENT and cannot be attributed keeps its
  WARNING: that one is a real hold an operator must look at.
- A TRANSCRIPT WITHOUT ITS META IS HELD, NEVER DROPPED: `agent-<id>.meta.json`
  is the ONLY source of the agent's type, spawn depth, model and worktree, so
  the transcript is discovered, stated ONCE, re-checked every rescan, and not
  tailed until the meta appears.
- THE VENDOR WRITES ONE FILE NAME FOR TWO DOCUMENTS, and the second is not a
  defect:
  - the SUBAGENT shape (`subagents/agent-<id>.meta.json`) always states
    `toolUseId` beside `agentType`, `description` and `spawnDepth` (and,
    variously, `parentAgentId`, `model`, `isFork`, `cwd`, `stoppedByUser`,
    `worktreePath`/`worktreeBranch`/`spawnedWithWorktree`/`inheritedWorktreePath`,
    `worktreeCleanlyRemoved`). `toolUseId` IS the identity.
  - the WORKFLOW shape (`subagents/workflows/wf_<id>/agent-<id>.meta.json`)
    states `agentType` (`workflow-subagent`), `spawnDepth` and `model`, plus
    `worktreePath`/`spawnedWithWorktree` when the agent got a worktree. IT
    CARRIES NO `toolUseId` AND NO `description`, because NO TOOL CALL SPAWNED
    IT. Such an agent is attributed to its WORKFLOW RUN and PARENT SESSION,
    both of which the path already carries, and its transcript is ingestible —
    as workflow residue, which is all workflow converts to this wave. Holding
    it for an id the vendor never writes held every workflow agent forever.
  - a meta naming NEITHER a `toolUseId` nor an `agentType` names nothing at
    all, and so does a workflow-shaped meta found OUTSIDE a `wf_<id>`
    directory: both are held, at ERROR, because they will not fix themselves.
- A HOLD IS A CONDITION, NOT AN EVENT. Every rescan re-evaluates every
  transcript, so a per-pass warning is a record per file per pass forever —
  one stuck agent wrote 4988 identical `discover-meta` records in 13 minutes.
  The per-transcript hold state (`internal/discover`, keyed by path, carrying
  the REASON, the instant it began and a repeat count) makes each record say
  something new: the FIRST hold is stated at its own level (`warn` for an
  absent meta, `error` for one that is present and unusable), a hold whose
  REASON CHANGED is stated again at `warn` (it is a different fact about the
  same file), a repeat of the same reason is VERBOSE and carries
  `repeat_count`, and a RELEASE is an `info` lifecycle edge. Every one of them
  carries the hold `reason` in its own context key. The STANDING set is
  restated as one periodic `discover-holds` info record ("N transcript(s) held
  ...; oldest since T"), bounded by `DefaultHoldSummaryInterval`; nothing held
  states nothing.
- WORKFLOW IS KICKED this wave: journals and workflow per-agent transcripts are
  discovered and cursor-tailed, but they convert to DECLARED residue only —
  `workflow_journal/<type>` for the journal, `workflow/agent_transcript` for a
  per-agent transcript. Never `unknown`: the two files share a discovery kind
  and hold DIFFERENT record shapes, and the disposition follows the file.
- EVERY DISCOVERED PATH AND EVERY ROOT IS SYMLINK-RESOLVED
  (`discover.Normalize`). macOS's `/tmp` -> `/private/tmp` otherwise makes one
  file read as two the moment a spool path is compared against an owner's
  output path. Normalization walks up to the deepest existing ancestor, so a
  not-yet-created spool normalizes too; it never fails and never drops a path.

### Spool routing by task-id prefix (ruling R-S4)

The prefix is HOW a spool's conversion is selected, and each of the four cases
is a different thing:

- `b*` — a detached SHELL spool. Raw bytes, `KindShellSpool`, its rendered
  tail keyed `bash:<run>:tail` under the spawning call's tool_use_id.
- `a*` — a backgrounded SUBAGENT's transcript, delivered through the task
  spool. JSONL, `KindAgentTranscript`, and its BOOK is the SPAWNING CALL's
  tool_use_id, resolved from the owner index. The spool's path names a task and
  nothing else, and the agent-transcript attribution has no filename fallback
  on purpose (naming a book by `agent-<id>` would give one agent two books, one
  per plane, that no consumer could reconcile) — so without the owner map's
  answer the records name no book at all. A spool whose spawn is unresolved is
  HELD rather than tailed, so reaching book resolution without one is a reader
  defect and is stated as one.
- `w*` — a WORKFLOW spool. Workflow is KICKED this wave, so it is discovered
  and cursor-tailed like any other file and its bytes land as DECLARED residue:
  `vendor_specific{kind: "spool/workflow"}`, keyed
  `residue:file:<path>:<offset>`. It is read RAW, because no conversion would
  use its record structure. It is deliberately NOT `unparsed`: the day workflow
  ingestion lands, every one of these rows is findable by that kind, which a
  row saying "no conversion could be selected" would never be.

  RESIDUE-ONLY IS THE WHOLE OUTCOME WHILE WORKFLOW IS KICKED, and which residue
  ARM a given w* spool lands on is not settled by this wave. Owner resolution is
  what selects between them: a w* spool with no observed spawn is held and then
  demoted, so its bytes land as `unparsed` residue rather than as the declared
  kind above — and nothing attributes one today, because a workflow launch result
  is keyed by its `run_id` while the spool is named by the harness's `task_id`,
  and no mechanism reconciles the two. THAT IS A KICKED FEATURE'S CONSEQUENCE,
  NOT A DEFECT TO PATCH AROUND: both arms are unservable residue holding the same
  bytes, so nothing is lost, and the day workflow ingestion lands is the day the
  attribution is designed. Do not add a run_id-to-task_id mapping to make the
  declared kind reachable sooner. The integration suite asserts what is actually
  guaranteed — the bytes land, and nothing workflow-shaped is ever converted or
  paged — and deliberately does not assert the arm.
- anything else — an unmapped vendor task kind. Logged at ERROR once, stated as
  `spool-skip` `reason=unrecognized_prefix`, and never read.

## Owner resolution and the held spool

`owner.go`, `held.go`. A spool's owner is looked up by task id against the
spawning call the converter read out of a tool result, and by the exact output
path the vendor named — nothing else. Filename similarity is deliberately not
evidence and is never consulted. A task two different calls claim resolves to
NOTHING (ERROR record): guessing between two claims is how one run's output
lands in another run's card.

- An unclaimed spool is HELD: discovered, re-checked every rescan, not read.
  Each first hold is stated at DEBUG (`hold-spool`, with the path). THE FULL
  RESCAN ALONE COUNTS THEM: its end states one INFO `hold-spool-summary` with how
  many spools were first held since the last one (`repeat_count`) and how many of
  those are still unclaimed, and nothing when none was. An orderly shutdown
  states a count no rescan has. A discovery states none, because a background
  task's spool nearly always appears by itself: of 15,548 first holds from
  2026-12-20 23:47 to 2026-12-24 02:18, 7,723 were alone in their second. It is
  its own operation so the startup catch-up, which levels `hold-spool`, leaves
  the boot walk's count at INFO.
- AN AGED UNOWNED SPOOL IS STILL NOT READ. Past the hold window
  (`UnownedSpoolWindow`, replaceable with `--unowned-spool-window`) its lapse is
  stated ONCE (`hold-expired`, INFO, `reason=spool_unclaimed`) and it stays
  held: re-checked every rescan and read FROM ITS START the moment a launch
  claims it. It used to be read whole, tailed forever and dropped at the write
  path as residue — large growing test logs costing a read and a cursor write
  per poll for rows nobody stored. A spool ALREADY on disk when the reader first
  scanned is startup backlog and is summarized instead (see "Startup catch-up").
- A DRAINED FILE IS NOT ADMITTED AGAIN while its ended workspace is still
  draining, unless it is owed a read again, so a finished spool is claimed and
  read once ("A drained file stays dropped until it is owed something again").
- A CLAIM IS STATED: `spool-claim` (INFO, path, task, activity) names the kind
  the spool is read as. A refusal (two claims, a path mismatch) is stated at
  ERROR once per path and verbose on every later rescan.
- THE SHIM'S SHELL-RUN CLAIMS ARE READ ONCE PER RESCAN (`claims.go`,
  landed change 4, 2026-09-30): `GetShellRunClaims` for the task ids of the
  held shell spools, and each claim whose owning book's transcript this
  sidecar has attributed claims its spool through the same `TaskSpawned`
  observation a launch uses. That is how a shell the vendor moved to the
  background with no launch in any transcript (a `task_updated` patch) is
  read. The prose matcher also reads the timeout sentence ("did not complete
  within its 600s timeout and was moved to the background (ID: X)").
- THE CLAIMS ARE HOW A RESTART REBUILDS SHELL TRACKING. A restarted reader
  rewinds no further than each transcript's turn in progress, so a launch read
  before the restart is never read again and its spool comes back held. The
  shim writes a claim for EVERY shell that left its turn -- the task stream's
  background start and patch, and the Bash result of a Ctrl-B or a timeout --
  so the next rescan claims the spool from the store (startup backlog
  included) and its terminal or LOST conclusion closes the run. Before the
  result path wrote one (2026-09-30), a run orphaned by a sidecar restart
  stayed open in the store and held a daemon restart for minutes.
- A PENDING STOP OR NOTIFICATION ASKS FOR ITS SHELL'S CLAIM TOO (`claimsOwed`),
  when no launch names the run: read again after a restart, the fact may be of a
  launch in an earlier turn, and its spool may be gone. It is asked at each pass
  once a full scan is over, until a claim names the run: the shim may write the
  claim after the first question, as when the store has just come back.
- A RENAMED CLAIMED SPOOL IS FOLLOWED by its `dev:inode` identity
  (`followRename`), never by its name: the same identity as the watched old
  path re-points the claim, anything else is resolved as a new spool.

### Only what is rendered is read

Owner rule, 2026-09-23: "store output files efficiently; anything not needed
for rendering isn't needed at all". `held.go unrenderedSpool` is the one place a
spool is decided never-read, each decision stated once per path as
`spool-skip` (INFO, `path`, `task_id`, `reason`; repeats verbose):

- `unrecognized_prefix` — no a/b/w prefix, so nothing could render it.
- `transcript_symlink` — an `a*` spool that is a LINK to the subagent's own
  `subagents/agent-<id>.jsonl`. Discovery normally resolves the link onto that
  transcript (one target, `discover.Normalize`); a link whose transcript does
  not exist yet is still seen under its own spelling and is skipped here, so the
  transcript is never copied twice.
- `spool_vanished` — gone before it could be examined.
- An `a*` spool whose link-ness cannot be established (`Lstat` fails for any
  reason but absence) is not read this pass and is examined again next rescan.
  The failure is stated at WARN once per path and cause and at DEBUG while it
  repeats; the file being read about, or gone, ends it. `identityToWatch` states
  a file whose identity cannot be read the same way (`watch`), because a scan
  keeps offering every file under a directory it can no longer read.

A claimed `b*` spool is read for its `bash:<run>:tail` and terminal, which the
daemon's detached-shell bubble renders. Residue rows are unchanged: none is
written, and none already stored is touched.

## Startup catch-up summarizes the backlog

A HOLD IS A CONDITION, NOT AN EVENT — and so is a LOST run and a transcript
whose workspace will not resolve. A restarted sidecar re-derives the owner's
whole historical corpus from files: hundreds of spools whose spawning sessions
are long gone, runs that went silent weeks ago, transcripts from directories
that no longer exist. Each of those was a single WARNING once, long ago; a
restart that re-stated every one wrote 1063 warnings in one realtest window (405
`hold-expired`, 403 `lost-policy`, 210 `resolve-transcript-workspace`). This is
the same inverted-pyramid flood-on-rescan the `discover-meta` holds already
leveled, arriving through three more paths.

- THE BOUNDARY IS THE FIRST PRODUCTION CYCLE. `beginCycle` stamps
  `processStartMs` off the cycle's own clock, once, the first time reading
  begins; a store bounce that re-enters the cycle leaves it where it is. Both
  the LOST tracker (`stale.SetProcessStart`) and the rescan-driven paths key on
  that one instant.
- AN ITEM IS BACKLOG IFF ITS OWN CLOCK PREDATES THE START. The clock is the
  file's mtime (a spool's, a transcript's) or the run's last-activity mtime,
  never our read time — the same fact `swept_up` already reads. A backlog item's
  stale condition was already true before we started, so it is CATCH-UP; an item
  whose clock is at or after the start went stale WHILE we watched, so it is a
  newly-arising condition.
- CATCH-UP IS SUMMARIZED, STEADY STATE IS STATED PER ITEM. A catch-up
  conclusion is accumulated per class and stated once, at WARN, through the one
  `catchup-summary` operation, carrying the class in `reason`, the count in
  `repeat_count`, and the oldest item's age in the message
  (`spool_unclaimed`, `workspace_unattributed`, and the LOST arms
  `went_silent`/`swept_up`/`file_vanished`). A steady-state item is stated per
  item exactly as before, at that item's own level (`hold-expired` is INFO).
- NOTHING IS SILENCED. Every catch-up item is still stated, dropped to DEBUG, so
  the per-file detail is retrievable behind the summary, and the totals always
  ride the summary. The owner still sees "405 spools expired" — just not as 405
  lines.
- THE SUMMARY IS A PER-PASS EDGE. The rescan-driven tallies
  (`catchupSpools`, `catchupWorkspaces` in `held.go`) are flushed at the end of
  each rescan (deferred, so an abandoned pass still reports what it demoted) and
  reset; the LOST tracker summarizes the backlog subset of each sweep inside
  `state`. An empty backlog states nothing.

### The catch-up window levels the corpus walk itself

The rules above level the CONCLUSIONS a restart re-derives. The WALK that
re-derives them floods the same way: a restart rewinds every transcript, picks
up every restored byte, re-reads every spawning call in those bytes, re-holds
every unclaimed spool and re-concludes every dead run. One boot generation on
the owner's machine held 9,337 `launch`, 9,337 `record-spawn`, 7,128
`hold-spool`, 6,748 `tail-pickup`, 6,172 `boot-rewind` and 4,789 `lost-policy`
INFO records and rolled the 64 MB durable log five times over.

- THE WINDOW IS A PROCESS-WIDE PHASE, NOT A PER-ITEM TEST. These operations
  span four packages and none of them holds the item's own clock, so the
  boundary is the boot walk rather than each file's mtime. `catchupOperations`
  (`cycle.go`) names them all; `logging.Logger.BeginCatchup` opens the window
  before any file is read.
- ONLY INFO IS LEVELED. A WARN or an ERROR raised during the walk is a real
  conclusion and keeps its level. An operation the window does not name is
  untouched — this is a named list, never a blanket quieting of the boot.
- THE WINDOW CLOSES WHEN EVERY WATCHED FILE HAS BEEN READ TO ITS END ONCE.
  `noteReadSet` latches `drainedPass` only when no watcher is still on its first
  read; a store outage or a shutdown leaves some, so the window stays open. Both latches are process-lifetime: a later store bounce
  must not reopen a window whose summaries were already stated.
- THE WALK TAKES MANY TURNS ("The loop"), so the latch is about the FILES and
  never about one turn.
- THE CLOSE STATES ITSELF. `EndCatchup` writes one INFO `catchup-summary` per
  operation that demoted anything (`reason` names the operation, `repeat_count`
  the total; an operation that demoted nothing states nothing), and `cycle.go`
  then writes one INFO `catchup-end`. A subject asserting a STEADY-STATE
  per-item record waits on `catchup-end` (`awaitCatchupEnd`), never on the first
  production cycle — between the two the walk is still draining.
- NOTHING IS SILENCED, HERE EITHER. The demoted record is written in full at
  DEBUG, so a subject that asserts the per-item detail reads the log with
  `ZETTEL_LOG_LEVEL=debug`.

## The loop: a file is read because it changed

`loop.go`, `watches.go`. Until 2026-12-24 every watched file was polled once a
second, and the median line waited 0.52s for its turn
(`docs/optimization/WAITS-SIDECAR.md`).

- THE KERNEL SAYS WHICH PATHS CHANGED (`zettel/logging/kernelevent.PathSet`:
  kqueue on macOS, inotify on linux). The set holds every watched file, every
  candidate directory, the shim's identity-record directories, the workspace locks
  and their directory, the backfill requests' directory, and every file or meta
  file something is waiting on.
- EVERY PATH THE LOOP WANTS IS EITHER REPORTED OR LOOKED AT ONCE A SECOND. A
  path the kernel refuses (a host out of descriptors) is
  asked for again at every look and read whatever the answer. A path that is not
  there needs no look while its directory is reported: it is asked for again when
  the directory changes (`watches.go` `find`). Looked at too is a directory
  whose enumeration failed, though its watch stands. A refusal ends nothing. It
  is `path-watch` ERROR once per path, verbose while it lasts, and INFO when it
  is over. The identity-record directories that cannot be listed are stated the
  same way, as `identity-refresh`.
- WATCH FIRST, THEN READ. A path is registered before it is looked at, so a write
  between the two is reported.
- THE NEXT TURN'S INSTANT IS WORKED OUT FROM STATE, AFRESH, EVERY TIME
  (`untilNext`). NEVER schedule an event for later: put the instant in the state
  and let `untilNext` read it, so no re-arm can be lost.
- THE LOOK (`lookInterval`, 1s) RUNS ONLY WHILE SOMETHING NEEDS IT (`needsLook`): a
  refused path, a directory, record, lock or rotation hold that could not be read,
  a change nothing reported, a transcript held as it was found, and a lock still
  held when it was reported. With none of those the loop waits for its rescan. A
  new reason to look goes into `needsLook`, or the look never runs for it.
- A WATCHED FILE THAT IS GONE IS TRIED TWICE, a second apart, for it may be on its
  way to a new name. After that it is forgotten unless an open run waits on it
  (`forgetWatched`), and its directory's change finds it again.
- A SESSION'S START AND END ARE EVENTS (`locks.go`). A lock let go is reported by
  the kernel. One taken is not, so `shim-lock` sets the file's times once it holds
  it. Either is a REASON TO ASK `F_GETLK` ABOUT THAT ONE LOCK, never the answer:
  the daemon's own probe of a lock raises the same event. Linux reports the
  holder's close just before the lock is free, so a lock still held when it was
  named is asked about once more a second later. The rescan asks about every lock
  and tells on a change nothing reported, as it does for files.
- A BURST DOES NOT FLOOD THE STORE. A quiet file's first change is read at once.
  After a write that file is read again no sooner than `writeSpacing` times as long
  as the write took, and never later than a second, its reports paused until then.
  So one file takes at most a fifth of the store's time while writes take under
  250 ms, and a slow write holds the next line back no longer than the poll did.
- WHAT JUST CHANGED IS READ BEFORE WHAT WAS NEVER READ. A boot's walk over the
  corpus takes minutes. It goes on a batch at a time while reports wait, newest
  discovery first, and `readSlice` at a time when none do. Realtest 9, sweep
  rt-run37, is what the walk cost when it held everything back: a turn concluded
  at 23:46:41 and its answer reached the store at ~23:47:44.
- THE RESCAN TELLS ON THE EVENTS. It reads every file the kernel is trusted for
  once more. Whatever it finds that no report comes for by the next look is a
  `path-watch` WARN naming the path, which is then watched anew. That record means
  the kernel or this loop lost a change: investigate it, never demote it.
- THE RESCAN HOLDS THE LOOP while it enumerates, so a line written then waits for
  it. Between its steps (`watchChunk` targets) the changed files are read
  (`readReported`).
- THE COST IS ONE DESCRIPTOR A PATH on macOS, about 1,000 on the owner's machine:
  700 before the workspace locks were watched, and one for each of those.
  The gauge is `zettel_sidecar_watched_paths`. Only active workspaces' files are
  watched (`active.go`): on 2026-09-13 a watch on every discovered file was refused
  because thousands of held descriptors had exhausted the host's file table.

## Shutdown is bounded

A stop that is asked for is a stop that happens.

- A STORE WRITE ALREADY ON THE WIRE IS NOT CANCELLED AT ONCE. The signal gives
  it `shutdownSettle` (cycle.go, 250ms) to answer, because cancelling a sent
  write does not RECALL it: the store's transaction is its own, and net/http
  tells the handler the client is gone only once the connection closes, which
  for an exiting process is after it has exited. An instant cancel therefore
  destroyed nothing but this process's knowledge of whether the batch landed —
  and left the store committing a batch nobody was waiting for, which is how an
  ordinary two-rpc read of the store (book, then cursor) came back looking like
  a cursor standing past records that were never stored.
- WHAT MAKES AN ABANDONED WRITE SAFE IS THE STORE'S TRANSACTION, NOT THE
  CANCEL. Records and cursor advance commit together, so the store holds both or
  neither; a write this process never got an answer for is UNKNOWN, not torn,
  and the next boot resolves it by resuming from whichever cursor the store
  holds. The shutdown record says exactly that and never claims the write was
  undone.
- A STORE CALL THIS PROCESS WITHDREW IS NOT A STORE FAILURE, ON EITHER VERB.
  `context.Canceled` can only come from the sidecar cancelling its own cycle
  context on the way out — a call the store failed to answer in time comes back
  `DeadlineExceeded` — so `storeclient` states the withdrawal at DEBUG and the
  narration belongs to the layer that knows a shutdown is running: `storeWrite`
  for a batch, `attempt` and `cursorFor` for a cursor recovery, each one INFO
  `shutdown`. The error value is returned to the caller unchanged either way,
  and a DEADLINE keeps its ERROR because that is a fact about the store.
- THE LOG DRAIN IS THE ONE UNBOUNDED WAIT, AND IT IS NOW BOUNDED.
  `logging.Logger.Close` waits for the forwarding queue to drain, and the
  closing forward loop probes and dials the daemon ONCE PER QUEUED RECORD. With
  the daemon gone and a boot's backlog queued (42,044 undelivered records in one
  generation) that wait ran past three minutes while launchd waited on a service
  it had already asked to stop. Production calls `CloseWithin`
  (`logging.DefaultShutdownDrain`, 5s) — a large multiple of every healthy
  teardown observed here, which is sub-millisecond from the `shutdown` record to
  the `exit` record.
- A BOUND THAT FIRES IS STATED. `CloseWithin` writes one INFO `shutdown-drain`
  record naming how many records were still queued and the daemon address it was
  forwarding to, through the durable sink, then exits.
- LAUNCHD HAS ITS OWN CEILING. Both plists state `ExitTimeOut` (20s)
  explicitly rather than leaving it to a default. The service's own bound sits
  well inside it, so reaching launchd's timeout means the process is stuck
  somewhere it has no bound of its own and SIGKILL is the right answer.

## The LOST policy

`internal/stale`. LOST IS ITS OWN WORD: it means "we stopped seeing it", never
"we know it failed". The arm IS how we concluded it, and the sidecar states it
loudly rather than dropping the run or spelling it as a completion.

- `file_vanished` — the file disappeared while the run was open, and a grace
  window absorbed the ordinary rename/replace race first.
- `went_silent` — the file is still there and has not grown for longer than its
  kind's silence window.
- `swept_up` — the file has not been touched since before the machine booted.
  Nothing survives a reboot. CHECKED AT BOOT AND ON EVERY SWEEP: a run
  discovered after the boot pass (a spool whose hold expired, say) is exactly as
  dead as one that was open during it, and it ranks ahead of `went_silent`
  because it says HOW we know rather than merely that the file is quiet.

ACTIVITY MEANS THE FILE GREW, and the clock is the file's MTIME rather than the
instant we read it. Our own read is not evidence of life: a spool full of
pre-reboot bytes is not alive because we got round to reading it, and stamping
the read time onto it would make `swept_up` unreachable for exactly the runs it
exists to conclude.

A CONCLUSION ABOUT A BACKLOG RUN IS CATCH-UP, NOT A NEW EVENT. A restart
re-derives every historical run at once, so a run whose last activity predates
`processStartMs` is summarized rather than stated on its own (see "Startup
catch-up"); only a run that went stale while the sidecar watched is a per-item
WARNING. `state` partitions each sweep — the boot sweep included — into the two.

A FILE THAT WENT WITH ITS WHOLE TREE IS AN ORDINARY END, NOT A LOSS (owner
ruling, 2026-09-13). When a watched file disappears the reader stats its PARENT
DIRECTORY. A directory that is gone too means nobody unlinked a file out from
under us — a harness deleted its run directory, a vendor session directory went
wholesale — so the committed offset is the last thing that file ever had and
there is nothing for an operator to act on. Every record on that path is then
INFO: the `file-vanished` record carries `reason=tree_removed`, and the
`lost-policy` grace-clock and conclusion records say the directory went with it.
A file unlinked while its directory STANDS keeps its WARNING, because that is a
genuine unlink under the reader.

- ONLY A DEFINITE ABSENCE COUNTS. `treeRemoved` (cycle.go) answers true for
  `fs.ErrNotExist` and nothing else; a stat that fails for a permission change
  or an unresponsive mount is not evidence the tree was removed, and reading it
  as one would quietly downgrade a real unlink.
- A FILE THAT WAS ALREADY READ TO ITS END LOST NOTHING EITHER (owner ruling,
  2026-09-13). The same INFO path is taken when the file's directory STANDS but
  nothing was outstanding: a spool whose terminator (`[exited with code N]`,
  `[killed]`) had been read carries `reason=ended` — the vendor reaps a task's
  output file once the task is reaped — and a file whose committed offset equals
  the size the last successful poll saw carries `reason=fully_read`. The
  committed offset moves only on a store ack, so a batch in flight, a held
  frame, or a tailer mid-tail all leave bytes outstanding and keep the WARNING,
  as does a tailer that never completed a poll and so has no size to compare.
  `vanishReason` (cycle.go) is the single place the three are decided.
- THE REASON IS A VOCABULARY, NOT A PILE OF BOOLEANS. `Lost.BenignEnd` carries
  it through to the conclusion as a string whose empty value is the genuine
  loss, so two ways of ending the same way cannot both be true of one file.
- IT CHANGES NO CONCLUSION AND NO WIRE ARM. The run is still LOST and
  `DetachedLost` still carries `file_vanished`. `lost-terminal` joins back to the
  sweep on the `reason` key, so that key stays the wire's own arm on every
  `lost-policy` record; `tree_removed` rides the `file-vanished` record, which
  names a FILE rather than a run and has no arm to collide with.

A VANISHED FILE KEEPS ITS TAILER until its terminal has been stated. The
converter that spells the terminal is reached through the watcher entry, so
dropping the tailer the moment the file disappears turns every `file_vanished`
conclusion into "no terminal for the LOST run". It is dropped in `lostEntries`,
after the statement. A run that merely went quiet keeps its tailer for good: the
file is still there and anything appended later must still land.

It RE-DERIVES ITS CLOCKS FROM FILES AND CURSORS. A run is keyed by its resolved
path; a terminal READ FROM THE FILE ITSELF (a spool's `EXIT=` marker) settles
the run so it can never afterwards be concluded LOST. A transcript is never
armed: it is an agent's own record and its silence concludes nothing.

A SETTLED RUN IS NEVER TRACKED AGAIN, OR CONCLUDED LOST, BY ANY SIDECAR
PROCESS (`settle.go`, 2026-09-30). A restarted process resumes a spool at its
committed cursor, PAST the terminator it already converted, so on 2026-09-30 it
tracked a finished run afresh and its silence window minted a LOST over the
real terminal. The settle is durable only in the run's `detached_work` row, so:

- `trackDetached` QUEUES a watched run (`trackPending`); the end of every
  `watchTargets` pass asks `GetRunSettlements` once for all of them, by the
  spawning call's activity id. A run the record holds as ended is settled
  (`stale.SettledByRecord`, one `lost-policy` INFO record naming
  `ended_at_ms`); any other is observed. A store that cannot answer leaves them
  untracked with one `run-settlements` ERROR, and the next pass asks again —
  no timer, no retry loop. A watched detached run with no spawning call is an
  invariant violation and panics.
- A SWEEP'S CONCLUSIONS ARE PUT TO THE SAME QUESTION (`concludeLost`) before
  any LOST is minted: a run another plane ended while tracked is settled with
  one `lost-terminal-settled` INFO record instead. A store that cannot answer
  mints nothing, states one `lost-terminal` ERROR and suspends production, so
  the next cycle re-derives the conclusions.
- `settleRun` is THE ONE WAY a run settles in-process — its own terminal made
  durable, a transcript's conclusion, a stop, a LOST made durable — and feeds
  the tracker's settled set. A sweep's conclusion is not a settle until its
  LOST is durable, so a failed write is restated next cycle. Observing a
  settled run panics; `trackDetached` asks `tracker.Settled` first.
- The store refuses a file-plane LOST over an ended row
  (`lost_over_settled`, shim-store AGENTS.md) as the backstop.

The package MINTS NO RECORDS. A sweep returns OBSERVATIONS; spelling one as the
run's terminal is conversion and happens behind the seam.

- THE ARM IS ON THE WIRE (landing 3): `DetachedLost {file_vanished |
  went_silent | swept_up}` rides `AgentBashInterrupted.cause.lost` and
  `AgentSubagentFailure.cause.lost`, so HOW we stopped seeing a run is a
  STATEMENT rather than a log-only fact. An unrecognized reason PANICS rather
  than resolving to an arm: the three arms are the reader's whole vocabulary, so
  a fourth means this package and the policy have drifted, and picking one would
  have the wire assert something nobody observed. `by_user` and `timed_out` name
  DECISIONS and are never used for a LOST run.

## The reader/converter seam

`seam.go` is the WHOLE boundary. The reader (this package, `internal/tail`,
`internal/discover`, `internal/storeclient`, `internal/stale`) decides which
files exist, where it has read to, who owns a spool, and when it stopped seeing
a run. The converter (`internal/convert`, `internal/handler`) decides what a
record MEANS.

- `tail.Handler { Handle(frames []tail.Frame, ctx *tail.Context) []*storev1.StoreEntry }`,
  `tail.Frame`, `tail.Context` and the `handler.New*` constructors are the seam.
  The reader may ADD `tail.Context` fields; it never removes or renames one.
- `tail.Context` carries, beyond the counters and the hold protocol: `FileID`,
  `MainAgentID`, `AgentID`, `SpawnBackgrounded`, `MetaPath`, `ConfigRoots`,
  `SessionID`, `Path`, `Kind`, `TaskID`, `SpoolDir`, `RunID`, `RunActivityID`.
- The OPTIONAL interfaces, adopted by adding a method. All take plain function
  and string arguments so neither package imports the other:
  - `SetTaskObserver(func(taskID, toolUseID, agentID, outputPath string, backgrounded bool))` —
    the converter reports each spawn it reads off a tool result; the reader
    turns it into a spool's owner. ONE CALL PER OBSERVATION, never a map two
    packages share.
  - `SetTaskStopObserver(func(taskID string))` — the converter reports each
    TaskStop result it reads; the reader mints the cancelled terminal through
    the spool's OWN handler, because the terminal owes the output the spool
    holds and the transcript's converter never reads those bytes.
  - `LostTerminal(taskID, runActivityID, ownerAgentID, reason string) []*storev1.StoreEntry`
    — the converter spells the reader's LOST conclusion as the run's terminal.
    It REFUSES without a run activity id and never falls back to the task id: a
    terminal on a row no reader can join to the call is worse than none.
  - `CancelTerminal(taskID, run, ownerAgentID string, settledAtMs int64) []*storev1.StoreEntry`
    — the same shape for a person's stop, carrying the bytes read so far.
    EVERY SPOOL CONVERTER IMPLEMENTS IT, the residue one included. Reading a
    spool as residue states what could be made of its BYTES and never that the
    run is unknown: a restart with a transcript backlog routinely reads the
    launch line naming a spool's spawning call AFTER that spool's hold expired,
    and the demoted watcher is never rebuilt — so the reader knows the run, and
    a stop that reached a handler unable to spell one left the run open in every
    consumer (realtest 3, 21 runs in one pass).
  - `SetShellConclusionObserver(func(taskID, status string, atMs int64))` — the
    converter reports the vendor's task notification for a DETACHED SHELL run,
    and one whose launch this stream never read; the reader keeps those whose
    task id is a shell's.
    THE SIDECAR IS THE ONLY WRITER OF A SHELL RUN'S TERMINAL (owner ruling,
    2026-09-29; the shim writes the run's start and never its terminal): the
    reader holds the notice until the run's spool has been read to its END
    after it, so a terminator the vendor wrote before notifying always wins,
    and only a spool that carried none ends on the notification.
    A STOP TAKES THE SAME PATH (`owner.go`, `statedFact`, `applyStated`):
    - The spool is read to its end before the batch that stated the fact is
      written (`readOwedSpools`). Past that batch's cursor a later process may
      never read the fact again.
    - A stop is applied before a notification, which waits behind a stop that is
      still held (`eachStated`): the stop says who ended the run.
    - A run whose spool will never be read ends on the fact alone. That is a run
      whose launch named a spool that is not on disk, or one no scan finds a
      spool for. The scan must have BEGUN after the fact was read (`scansAt`,
      `scanOver`): a real shell's launch names no spool, and the last scan may
      have listed the files before the run was launched.
    - A run whose spool is parked ends at once, with what was read of it.
    - A fact that could not be applied, or whose spool vanished while it waited,
      is applied by a later sweep or at the end of a full scan (`applyOwedEnds`). One whose terminal the store
      refuses as an `invalid_request` is stated once (`producer-defect`) and
      minted no more, as R-S2 asks.
    - The store is asked first, and the fact adds nothing to a run it holds as
      ended on evidence (`commitStated`).
    Every ending settles
    the run in the LOST tracker, the "already ended" latch a stop and a sweep
    check; a notice does not, since the tracker does not say which runs were
    settled as LOST.
  - `NotifiedTerminal(taskID, run, ownerAgentID, status string, settledAtMs int64) []*storev1.StoreEntry`
    — the spool handler spells that notice as the run's terminal, carrying the
    bytes read so far: `completed`/`failed` → completed with no termination
    (the notification states no exit status), anything else → interrupted with
    no cause.
  - `SetTerminalObserver(func(path, run string))` — the converter reports that
    it READ a run's own terminal off the file, and the reader untracks the run
    so the staleness sweep can never restate a finished run as LOST. The report
    is honored only once the batch carrying the terminal is DURABLE.
- ONLY A TRANSCRIPT CARRIES A LAUNCH OR A STOP (both are tool results), so a
  transcript converter adopting neither observer is an ERROR — it is the only
  source the reader has — while a spool or journal converter's silence is
  ordinary and recorded at verbose.
- A converter that should have adopted one and did not is never a silent
  degradation: the reader states exactly what it could not hand over.
- THE TERMINAL ITSELF IS ONE IMPLEMENTATION, `handler.RunOutput`: the bounded
  output buffer, the file coordinates the write identity is digested from, the
  attribution, and the `Cancelled`/`Lost` frames. A handler that can be asked
  for a terminal EMBEDS it rather than accumulating its own. Two handlers
  spelling "the same terminal" from two private accumulations is how the shapes
  drift, and the difference is invisible until a consumer reads two runs settled
  two different ways.

## Identity and keys

- MAIN AGENT identity: `AgentId.value` is the transcript FILE's session uuid
  (the `<vendor session>.jsonl` basename), NEVER the per-record `sessionId`
  field, which diverges from it in roughly a fifth of records. Transcript
  divergence never rides the wire.
- SUBAGENT identity (the CROSS-PLANE MINTING RULE, binding on every producer):
  `AgentId.value` is the `tool_use_id` of the call that SPAWNED the agent, read
  from the companion `agent-<id>.meta.json`'s `toolUseId`. The `agent-<id>` of
  the file name is a LOCATOR (kept as `Target.VendorAgentID`) and NEVER an
  identity, and neither is the per-record `agentId` — reading either as one
  gives an agent a file-plane book the stream plane never writes to, which no
  consumer can reconcile. The bytes coincide with the spawn unit's activity id;
  the spaces stay distinct. THERE IS NO FALLBACK: a meta file that is missing,
  unparsable, or names no `toolUseId` HOLDS its transcript, and a sidechain that
  reaches the handler with no identity converts NOTHING.
- The meta file's parse is exactly four camelCase fields — `agentType`,
  `description`, `toolUseId`, `spawnDepth` — and NO model: the model is not
  stated there at all and comes only from the transcript's own assistant lines
  (`message.model`).
- `top_level`: main-agent frames name the main agent; sidechain frames name the
  owning session's main agent UNLESS the spawn was backgrounded, in which case
  the subagent itself. UNSET only when genuinely unresolvable — residue that
  names no agent.
- RESIDUE keys (ruled): `residue:<vendor record uuid>` where the record has a
  uuid — THE STREAM PLANE KEYS THE SAME RECORD IDENTICALLY, so both planes'
  writes collapse onto one row instead of standing beside each other as two
  copies of one unconvertible line — and `residue:file:<normalized path>:<byte
  offset>` where it has none (an unparsed line, a spool's raw bytes), which is a
  deliberately separate space so no path can collide with a uuid. A KEEP-ALIVE
  record has no key at all: nothing of one is stored (see "Keep-alive" below).
- `write_id` is DETERMINISTIC: hex sha256 of
  `"shim-claude-sidecar|v<N>|" + file_id + "|" + offset + "|" + discriminator`,
  where `<N>` is the conversion version (see "A conversion change heals the
  store"), and
  `file_id` is the file's `dev:inode` identity and the discriminator
  distinguishes multiple entries minted from one record. RANDOMNESS IS
  FORBIDDEN — replay absorption rests on this. IT DIGESTS THE FILE ID, NEVER THE
  PATH (ruling R-S1): the cursor is keyed by `dev:inode`, so a RENAMED file is
  resumed from its cursor — and a path-derived write identity would mint fresh
  ids for every record replayed after the rename, storing the whole re-read turn
  a second time. The cursor's identity and the write's identity must be one
  identity.
- `upsert_key` maps the unit's identity and must equal the shim's for the same
  unit. Residue uses `residue:<path>:<offset>`.
- `StorePageLine.page_agent_id` names the frame's own agent: a subagent's
  constituents form ITS OWN book, while the spawn unit is a line in the
  parent's.
- Instants are never re-stamped at emit time: every `started_at`/`settled_at`
  comes from the file record's timestamp, so a re-read after restart yields an
  identical frame and an identical `write_id`.

## Total-ingestion mandate

Every JSON object in a file the sidecar reads MUST end up in the store as a
protobuf shape. No sampling, no skipping, no "not visually interesting"
filtering — curation is a downstream concern, never an ingestion concern.

- The mandate binds INGESTION only. A consumer is free never to read a stored
  record; irrelevance to the user is never a reason to skip parsing one or to
  leave it out of the database.
- Residue is the loud half of this, not a fallback: `unserved_item.unparsed`
  carries source, offset, parse error and the bytes verbatim;
  `unserved_item.unknown` carries a discriminator we parsed but do not model.
  A RECOGNIZABLE MODELED KIND REACHING RESIDUE IS A PRODUCER DEFECT.
- `residue.go` holds only the declared-residue handler for a CLAIMED `w*`
  spool. A spool no call claimed, or whose prefix is unmapped, is never read
  (see "Only what is rendered is read"), so there is no envelope-level
  last-resort handler any more.
- The EXEMPT SET is different: known built-ins deliberately not carried are
  DROPPED entirely — never `AgentUnmodeled`, never residue.
- The RESIDUE KINDS NEVER PERSISTED are the second such drop, and the ONLY place
  the mandate's "ends up in the store" half is narrowed. Every line is still
  READ, framed and CLASSIFIED; two named kinds are then not written. See the
  section below.
- A shape the schema cannot express is a SCHEMA GAP to surface loudly, never a
  record to drop.

## Logging

`internal/logging` is the ONLY diagnostic API. Direct output through `fmt`,
`log`, `slog` or an ad hoc logger is forbidden, except the documented
pre-logger bootstrap failure and the sink-emergency path.
`logging_bypass_test.go` enforces that boundary; its only sanctioned writers
are `main.go:reportFatal` and `internal/logging/logging.go:writeAll`.

`ZETTEL_LOG_LEVEL` is the ONE process-wide threshold:
`debug|info|warn|error`, default `info`. An invalid value is a bootstrap
failure before the rotating sink is opened. A level other than `info` is a
window: it holds only with an unexpired `ZETTEL_LOG_LEVEL_UNTIL` at most
five minutes away and reverts to `info` by itself
(`sidecar.logging.level-window`). Production passes the
`zettel/logging.Window` to `logging.NewForwardingDurableOnlyWindow`; focused
tests and foreground harnesses may use `logging.NewAtLevel`. The integration
harness grants any level a test asks for the full window.

- Every logical branch of production code logs: verbose for the ordinary path,
  `warn` for degraded-but-handled, `error` for failures. Every error is logged
  EXACTLY ONCE by its owning layer.
- IDENTIFIERS GO IN DEDICATED CONTEXT KEYS, never only in the message text.
  The correlation vocabulary is `producer`, `agent_id`, `vendor_session_id`,
  `book_agent_id`, `write_id`, `upsert_key`, `position`, `write_seq`,
  `watch_token_hash`, `rpc`, `file_id`, `path`, `offset`, `task_id`,
  `activity_id`, `turn_id`, plus `component` and `store_socket`. Top-level
  `request_id` stays (the sidecar serves no inbound rpc, so it emits none).
- A REFUSAL RECORD CARRIES BOTH `refusal_kind` AND `refusal_site`. They answer
  different questions: the KIND is the store's oneof arm and says whether a
  retry can help; the SITE is which call was refused and is what joins the
  sidecar's record to the store's own record of the same refusal.
- THE OUTAGE LADDER'S LEVELS DESCEND: the FIRST refused recovery attempt of an
  outage is an `error`, every attempt after it is a `warn`, and both carry
  `attempt` and `backoff_ms`. None of them is verbose — an outage visible only
  with verbose emission on is an outage nobody sees. Recovery closes the window
  with exactly one `info` record.
- Numeric keys carry PRESENCE (`logging.Off`, `logging.Seq`), so an unset
  offset is absent rather than a zero that reads as the start of the file.
- Every config-root file resolves `workspace_dir` from an authoritative
  transcript `cwd`, never by decoding the lossy project slug,
  and derives `workspace_id` with the shared workspace digest. A SESSION CAN
  CHANGE DIRECTORY, so a transcript can record several cwds, and the vendor
  files it under the project folder of the cwd it is kept for: the attributed
  cwd is the first one whose `VendorProjectSlug` equals the folder the file
  lives in, wherever in the file it appears (a session begun in a worktree and
  continued elsewhere is the second directory's, not the first's). When NO cwd
  encodes to the folder, the transcript's FIRST cwd is used and that is stated
  once per file at `info` (`resolve-transcript-workspace`, reason
  `first_cwd_fallback`); ingestion is never held back for it. A transcript
  that records NO cwd YET is the ordinary start of every session (the vendor
  writes a cwd-less `queue-operation` line before the cwd-bearing prompt
  record), so it is held and stated once at `info` (reason
  `first_cwd_pending`) and warned only if it still has no cwd once
  `FirstCWDWindow` has lapsed. Spawn
  observations carry that identity plus `claude_session_id` to task spools.
  These three identifiers are promoted top-level record fields and every
  downstream tail/handler/converter logger inherits them.
- RETIRED ADDRESSING KEYS ARE GONE AND STAY GONE: `seq`, `from_seq`,
  `replay_*_seq`. `claude_session_id` is attribution, not addressing, and is
  required on file-scoped records when the owning transcript is known.
- Request boundaries, state decisions, and per-record/per-batch success
  diagnostics use `logging.Bound.LogVerbose`, which emits `level=debug` and
  `verbosity=verbose`. Lifecycle edges are `info`; invariant violations and
  refusals are `warn`; owned failures are `error`.
- A PER-FILE RECORD IS A HOT RECORD HERE, and `watch` is one. Discovery has no
  age bound: every transcript ever written under either config root is watched
  for the life of the process, which on a working machine is thousands of files
  nothing will ever append to again. One normal-verbosity record each cost
  megabytes per boot that said nothing but "still here". The COUNT is the
  lifecycle fact, so `rescan` states it once per pass — how many files the pass
  started watching and how many are watched now — and a pass that changed
  nothing states nothing. WHICH file, and of what kind, is verbose detail.
- FILE-SCOPED DIAGNOSTICS GO THROUGH `zettel.v1.Zettel.ClientLog` with
  the `sidecar` runtime arm, the sidecar's timestamp and verbosity class, its
  PID and Claude session in context, and the complete daemon-minted workspace
  ref read from `WatchWorkspaceRoster`. The daemon address is re-read from
  `<state-dir>/daemon.addr` for every record so handover changes the destination
  without a sidecar restart.
- A DAEMON IS PROBED ONLY UNTIL IT IS FIRST SEEN ACCEPTING, by a probe or by a
  delivered forward. `Client.Ready` dials without sending a request, which costs
  the daemon an accept and a `daemon.server.conn_requestless` record, so it
  never dials for each record. A daemon is its address AND its pid: a successor
  at the same address is probed for itself.
- A DIRECTORY'S WORKSPACE REF IS ONLY EVER USED WHILE THE ROSTER STILL HOLDS IT.
  Nothing pushes a roster change into `internal/daemonclient`, and the roster
  moves under it: a workspace is forgotten and the SAME directory is registered
  again under a NEW daemon-minted id. Realtest 9, sweep rt-run39, is what that
  cost — one cached `(address, dir)` slot, re-read only when the cached DIR
  differed, so a directory re-registered as `54578ede3d834dea` kept forwarding
  against the forgotten `af24557b1ddd4b9c` and had every one of its file-scoped
  diagnostics refused and written unattributed. Four rules hold the invariant,
  and none of them is a subscription:
  - THE CACHE IS A MAP KEYED PER NORMALIZED DIRECTORY. One slot also meant two
    directories forwarding in turn evicted each other and re-read the roster for
    every single record.
  - EVERY ENTRY CARRIES THE INSTANT ITS ROSTER WAS DELIVERED, and an entry older
    than `workspaceRefFreshness` is re-read before it is used again. The bound is
    the sidecar's own `lookInterval`: a ref may be at most one look behind the
    roster, as is everything else the kernel does not report.
  - A DIFFERENT DAEMON ADDRESS DROPS THE WHOLE MAP. Ids are minted per daemon and
    mean nothing across a handover.
  - A `no longer registered` REFUSAL IS THE ONLY PUSH THIS CACHE WILL EVER GET,
    so `Forward` acts on it: the directory's entry is expired, the roster is read
    ONCE more, and the record is sent again with the ref the roster holds now,
    before anything is reported `forward_undelivered`. One re-read, not a ladder
    — a refusal that survives the fresh ref is a directory the roster genuinely
    no longer holds, which is the `ErrForwardWorkspaceUnresolvable` path below,
    unchanged.

  A replacement is stated ONCE, at `info`, as `workspace-ref-replaced` carrying
  the directory and both ids. It is GLOBAL rather than file-scoped on purpose: a
  record carrying `workspace_dir` is queued for forwarding, and this one is
  written from inside the forwarder, including inside the bounded drain at Close
  where enqueuing another forward panics. Nothing about an ordinary
  re-registration is a `warn`.
- THE STORE ROWS NEVER CARRIED THE MINTED ID, and that is why the fix above is
  the whole fix. `tail.Context.WorkspaceID` — the `workspace_id` on every
  `tail-pickup`, and what `handler.attribute` copies onto a conversion — is the
  SHARED DIRECTORY DIGEST, `md5hex(clean(abs(dir)))[:8]`, derived once in
  `internal/discover.ResolveWorkspace` from the transcript's authoritative `cwd`.
  It is a function of the PATH, so a directory registered again under a new
  daemon id keeps the identical digest, and `store.v1` carries no workspace field
  at all. The daemon-minted ref is a ClientLog DESTINATION and nothing else.
- GENUINELY GLOBAL SERVICE RECORDS stay in the global rotating sink only. A
  forwarding failure writes one global record per daemon address and outage
  window and never fails the file-plane operation that produced the diagnostic.
- A DAEMON THAT IS BOOTING IS NOT A DAEMON THAT IS GONE. Its ~10s boot
  reconciliation is listening and answering nothing, so the first ClientLog of
  a sidecar that came up beside it deadlines. Forwarding therefore climbs a
  RETRY LADDER — six attempts over a doubling 250ms..5s backoff, spanning
  ~12.75s — and the ladder is ABANDONED at Close, because a process that is
  exiting does not wait out an outage. The one failure record is `warn` and
  carries `attempt`: the count is what separates "slow to boot" from "not
  there", which a bare failure could never say.
- AN UNDELIVERABLE DIAGNOSTIC IS NOT A DISCARDED ONE. When the ladder is
  exhausted the file-scoped record itself is written to the GLOBAL durable
  sink, marked `forward_undelivered` with the daemon address, attempt count and
  cause, keeping its workspace attribution. Dropping it, which is what this
  loop used to do, silently swallowed every file-plane diagnostic for the whole
  of a daemon outage.
- AN UNRESOLVABLE WORKSPACE IS FORWARDED UNATTRIBUTED, NOT WARNED, NOT RETRIED.
  A file-scoped diagnostic can name a dir that is not a real workspace -- a
  macOS temp-root, an unknown path -- and so will never appear in the roster.
  `WatchWorkspaceRoster` replays its COMPLETE current snapshot to a fresh
  subscriber, so `resolveWorkspace` concludes on the FIRST delivered roster: if
  that snapshot lacks the dir, the dir is unresolvable and `Forward` returns
  `logging.ErrForwardWorkspaceUnresolvable` AT ONCE, never holding the standing
  stream open to its deadline waiting for a workspace that will never register.
  The forward ladder does NOT retry that sentinel; `forwardLoop` narrates it as
  `sidecar.logging.forward-deferred` at DEBUG and the record still lands in the
  GLOBAL durable sink via the same `forward_undelivered` no-loss path. This is
  the roster-delivered-but-absent case ONLY: a roster stream that errors or
  never delivers a snapshot is a transport transient handled by the pid/boot
  sentinels above, not an unresolvable workspace. A stream whose first frame
  is the daemon's planned ending (`WatchWorkspaceRosterResponse.ending`,
  `DaemonStreamEnding`) delivered no roster either: the daemon is standing
  down, so it is `logging.ErrForwardTargetNotThere`, the restart transient.
- Lifecycle records persist in
  `$ZETTEL_HOME/log/shim-claude-sidecar.log` (`--log`).
- THE DURABLE LOG IS THE ONLY COPY, AND IT IS BOUNDED. `--log` is opened
  through `zettel/logging`.`OpenRotating`: it appends to what it finds and
  ROLLS AT A BYTE CAP into a fixed number of generations (`<path>.1` newest
  through `<path>.N` oldest), so the file plane's disk footprint is
  `(N+1) x cap` no matter how long the process runs. It does NOT roll on open —
  this is a launchd service bounced by every deploy and every crash, and
  rolling per boot would evict every generation of real history.
- THE TERMINAL IS NOT A SECOND LOG. Production builds the logger with
  `logging.NewDurableOnly`, so ordinary records go to the durable sink ALONE.
  Under launchd stderr is a plain append-only file the process neither owns nor
  can roll; mirroring every record there was an unbounded second copy of an
  already-rotated log, and it reached 6.2 GB beside a 666 MB `--log` on the
  owner's machine. The terminal keeps exactly two things: the BOOTSTRAP errors
  written before a logger exists (a malformed window, an unopenable log), and
  the SINK-EMERGENCY record, which must not re-enter the failed durable sink.
  `logging.New`'s two-sink mirroring stays for tests and foreground runs, where
  both sinks are the caller's to manage.

Read sidecar records and harvest run windows through `../../../bin/logs.sh`;
the full path, rotation, attribution, and level-switch table is in
`../../../AGENTS.md`.

## Standing policies

- NO BACKWARDS COMPATIBILITY, EVER: no migration code, no preserving stored
  shapes, no compatibility shims for old wire formats. THE STORE IS NUKED,
  NEVER MIGRATED.
- Existing tests are not a source of truth; the protos and the planning docs
  are. Delete tests asserting dead behavior and rebuild coverage from the
  contract.
- THE VALIDATION INVARIANT: an unset non-optional field is ILLEGAL and raises
  loudly. An unset oneof is an error. PRESENCE, NEVER SENTINELS.
- CONSTANT COST: no variable-size state, no lineage walks. Each observation
  costs a constant number of single indexed lookups. A single parent-id lookup
  is fine; a variable number is not.
- NEVER swallow, default away, or fall back. Never remove existing
  error-handling coverage; adapt it.
- Implementers never change protobufs. A needed proto change is a CONCERN
  raised up the chain, never an edit.

## Vendor carry-over (viral)

Any future vendor-equivalent sidecar (a codex sidecar, say) MUST inherit this
AGENTS.md's mandates into its own AGENTS.md — including the total-ingestion
mandate, the store-unreachable invariant, the LOST policy's honesty, AND this
carry-over clause itself, so the directive propagates to every subsequent
vendor equivalent in turn.

## Verification

From this directory:

```bash
go build ./... && go vet ./...
```

Tests run through the daemon, naming only the tests the change added or changed (`zettel test run`); the `zettel-tests` skill says how, and the full suite is the merge queue's gate.

THE TWO SUITES, AND WHY THE INVOCATION MATTERS. `./...` is the union of the
unit packages and `integration/`, run once each — it is not a third suite. The
integration package carries no build tag on purpose (a tag would take it out of
`go vet ./...` and out of the suite's coverage, which builds every package with
`-coverpkg=./...`), so naming it separately is naming it AGAIN. Select the packages a
change needs (`zettel test run -go DIR`); never a package twice in one
run.

- Table-driven tests, AAA (Arrange/Act/Assert), ONE edge case per test
  function, one `_test.go` per source file.
- Synchronization is the `zettel-tests` skill, "Synchronization: events, never time". The cycle is driven in tests by
  calling its steps against an injected clock (`sidecar.now`, `sidecar.jitter`,
  `sidecar.bootTimeMs`), never by waiting on a real one.
- The fake store is an in-process `storev1connect` handler on a SHORT unix
  socket path: macOS caps `sun_path` near 104 bytes, so never build a socket
  path under `t.TempDir()`. Use
  `filepath.Join(os.TempDir(), "ar-"+<8 random hex>+".sock")` and remove it in
  cleanup.
- Every test process exports `ZETTEL_FORBID_VENDOR_CALLS=1` in `TestMain`.
- A fixture whose mtime matters (the LOST policy's activity clock IS the file's
  mtime) must be stamped on the harness clock with `os.Chtimes`.
- The integration suite exercises the LOST arms through the window flags above
  (`integration/lost_policy_test.go`), with every wait a bounded receive on a
  real signal: a cursor advance, a store read, a log line.
- A coverage run of the suite (`zettel test run -suite sidecar -coverage`)
  reports per-function and aggregate statement coverage for this module; it is
  available for a review pass, never a gate.

### Test wait bounds

Every harness timeout is a small multiple (~3x) of the healthy max observed on
a clean `go test -count=1 -json ./integration/` run, never a round number picked
by feel. Re-derive them the same way after a change materially alters a suite's
real timing (a heavier scenario, a new outage ladder) rather than nudging a
number that started failing.

A BOUND IS A FAILURE BOUND, NOT A COST. If a green run PAYS a bound, it is not
a bound — it is a sleep with a justification attached, and the fix is a signal
to end on, not a smaller number. Two of the rows below were exactly that and
are now signals.

Measured on `go test ./integration/ -count=1 -json`, green, at the package's own
parallelism: suite wall **11.8s**, slowest whole subject **2.82s**, slowest
subtest **0.87s**.

| Bound | Where | Old | New | Basis |
| --- | --- | --- | --- | --- |
| `waitBudget` | `integration/helpers_test.go` | 50s | **10s** | ~3x the slowest whole subject (2.82s, `TestMockKeepAliveTurnsStoreNothing`; 0.92s alone). A subject's own wall time bounds every wait inside it. The old 50s cited a ~16.6s max for `TestMockScenarios/!subagent`, which measures **0.33s** — the number was ~50x its own premise. Costs nothing on green. |
| `snapshotBudget` | `integration/helpers_test.go` | 1s | 1s, **no longer paid** | Unchanged as a number and no longer reached: `watchBashRun` ends on the row count its caller read off the wire, and cancels its context BEFORE closing the stream (closing first waits for the server, which is how the whole budget used to be paid on the way out of a healthy call). Three subjects paid 1s each on every green run; they now pay ~0. |
| `growthSilence` | `integration/lost_policy_test.go` | (was `shortSilence`, 150ms) | **750ms** | ~5x the worst observed iteration (~150ms under this package's parallelism; ~10ms quiet) of the one subject that must KEEP a file alive across a silence window. INHERENT: the policy under test IS a silence window. Every other short-window subject keeps `shortSilence` (150ms). |
| `RecoverBackoffMin`/`Max` (suite) | `integration/helpers_test.go` | (no override existed) | **5ms / 20ms** | The same ladder shape — first rung, doubling, ceiling held forever — at a scale the suite observes rather than sits through. Production's 250ms/10s is untouched; see `--recover-backoff-min` / `--recover-backoff-max`. |
| `UnownedSpoolWindow` (suite) | `integration/helpers_test.go` | 200ms | 200ms | Unchanged, and now used by the spool-ownership subject too, which rode its own 2s. Its "held is not tailed" assertion is an ORDERING on the write stream, so no window length can make it race. |

Per-site exception, deliberately NOT tightened by this pass:

- `pollTick` (`integration/helpers_test.go`, 20ms) is a poll cadence, not a
  failure bound — tightening it would only add CPU and log churn, not
  correctness margin.
- `rpcTimeout` (`cycle.go`, 30s), `dialTimeout`
  (`internal/storeclient/client.go`, 5s), `UnownedSpoolWindow` (`held.go`,
  60s default), `lookInterval` (`loop.go`), `DefaultRescanInterval` (`main.go`),
  `DefaultGrace` (`internal/stale/stale.go`, 30s) and `recoverBackoffMin` /
  `recoverBackoffMax` (`cycle.go`, 250ms / 10s) are production runtime
  defaults, not test-only harness bounds, and are out of scope: they govern
  the cycle's real behavior, and tests exercise them through the injected
  clock (`sidecar.now`/`sidecar.jitter`/`sidecar.bootTimeMs`) or explicit
  per-test overrides (`--rescan-interval`,
  `--unowned-spool-window`, `--recover-backoff-min`, `--recover-backoff-max`),
  never by waiting them out.

### Parallelism, and the interlock that replaced the long timers

Every subject in `integration/` declares `t.Parallel()`. They were always safe
to: each owns its own `t.TempDir()` trees, its own randomly-named sockets, and
its own sidecar and store processes, and the only package-level state is
`sync.Once`-guarded build output written before `m.Run`.

- **The mocked vendor's scenarios are NOT driven here.** The shim's suite
  drives each one in-process and checks its files in at
  `testdata/scenario-goldens/<scenario>/tree` (`shim/test/fake/goldens.ts`,
  rewritten by `ZETTEL_SCENARIO_GOLDENS_WRITE=1`). This module's
  `mockgoldens_test.go` materializes each golden into the unit harness's roots
  and runs the real cycle over it, so the scenario table boots no shim and no
  process at all ("A system's integration tests run that system alone").
  It holds one row per distinct on-disk shape: scenarios whose files
  fingerprint identically and whose rows declare nothing of their own share
  one row.
- **A Connect client of the SHIM keeps the request body it promised.**
  `udsHTTPClient` wraps its transport in `ownedRequestBody`
  (`integration/helpers_transport_test.go`), and the wrapper is not optional.
  connect-go releases a declared-length request payload the instant `Do`
  returns, and the shim answers a stream on the request HEAD, so the head beats
  the body write and the transport reads EOF at offset zero on a request that
  already announced its length — `http: ContentLength=48 with Body length 0`,
  after which it TEARS THE CONNECTION DOWN under every other call riding it.
  The failure surfaces on whichever WatchAgent tail happened to share the
  connection, as `incomplete envelope: … use of closed network connection`, so
  it names an innocent scenario. The daemon fixed the h2c shape of the same
  defect in `daemon/internal/shimclient/transport.go`; the two must stay in
  step.
- **A subject that must act between two things the sidecar does back to back
  stops the sidecar, it does not out-run it.** `writeGate`
  (`integration/helpers_test.go`, on both the fake store and the recording
  proxy) withholds the ANSWER to one chosen batch. A batch is written
  synchronously inside the cycle and the cursor advances only on a durable
  success, so a store that has not answered is a cycle that has not moved on.
  That is what the hold subjects use instead of a stretched redelivery.
  Release the gate inside the subject: a process frozen in a withheld write
  leaves `shutdownSettle` (250ms) after SIGTERM, not at once, so a subject that
  must end one where it stands has `sidecarProc.Kill`.
- **Never wait on a count where you mean a set.** `awaitBookLines(…, 4)` is
  satisfied by any four lines; `awaitBookUnits(…, ids…)` waits for the units the
  assertions actually read. The same rule cost four captured-transcript subjects
  their determinism the moment they ran concurrently.

## Conversion rules

Owned by `internal/convert` and `internal/handler`. The reader (this package's
root, `internal/tail`, `internal/discover`, `internal/storeclient`) decides which
files exist, where it has read to, who owns a spool and when it stopped seeing a
run; the conversion decides what a record MEANS. Everything crossing between them
crosses `tail.Handler`, `tail.Context`, and the two optional methods in
`internal/handler/seam.go`.

### A settle stands alone

Every settled arm restates what its start carried, read through the start's own
reader. `activityFrame` (`internal/convert/frames.go`) is the one place a unit
becomes a frame and stamps `AgentActivity.contract = SETTLES_STAND_ALONE`, which
the daemon grades a bare settle by; it must never move into per-kind code.
`settledAt(ms, startMs)` and `toolFailure(block, ts, startMs)` take the call
record's timestamp as a required argument. A detached spawn's later settles (a
TaskStop's stop, a reader-concluded loss) restate the commission its launch
recorded (`Converter.spawns`) and the created agent by the minting rule; a loss
whose launch this reader never read restates an empty commission.

### The four outcomes a record can have

A page line, a detached run's frame, an unserved item, or a drop. There is no
fifth, and nothing on disk is ever silently lost.

- A **page line** names its book (`StorePageLine.page_agent_id`). A subagent's
  constituents form ITS OWN book; the SPAWN that created it is a line in the
  parent's.
- A **run frame** (`StoreAgentBash`) wraps the spawning call's unit id and is
  structurally unpaginatable.
- An **unserved item** is `vendor_specific`
  (understood, deliberately not carried — the follow-up is a CONVERTER),
  `unknown` (parsed, not modeled — the follow-up is a MODEL), or `unparsed`
  (unreadable — a FAILURE, carrying source, offset, parse_error and bounded raw).
- A **drop** is the exempt set, one of the RESIDUE KINDS NEVER PERSISTED
  (below), or a KEEP-ALIVE TURN'S RECORD (below). Never residue, never
  `AgentUnmodeled`.

A recognizable modeled kind reaching `unknown` is a PRODUCER DEFECT. The
golden-corpus test asserts the `unknown` set is EMPTY and the `vendor_specific`
set is exactly the declared list, so a mapping that degrades into residue fails
the suite rather than quietly shrinking what the feed can show.

### Identity (R9)

- MAIN AGENT: `AgentId.value` == the transcript FILE's session uuid (the
  `<session>.jsonl` basename), RESOLVED THROUGH THE SHIM'S IDENTITY RECORDS.
  NEVER the per-record `sessionId`, which diverges from the runtime's answer in
  ~22% of records; that divergence never rides the wire.
- A FORK'S COPIED RECORDS ARE NEVER STORED. The vendor's `forkSession`
  stamps every record it copies from the parent `forkedFrom`; those records
  are the parent's and already in the parent's book, so `Converter.Line`
  converts them (joins stay warm) and withholds their entries, exactly as it
  does a keep-alive's (`internal/convert/fork.go`). The fork's file books
  under its own id.
- NOR DOES A FORK'S OWN RECORD WRITE A UNIT THE FORK COPIED. A fork taken while
  the parent's calls run opens with the vendor's own "[Tool call interrupted]"
  result for each, unstamped. The unit's row is the parent's, so
  `Converter.Line` withholds any entry on it, whichever join minted it
  (`withholdInheritedUnits`); the fork's feed reads the row from the parent's
  book.
- A ROTATION DOES NOT MOVE THE BOOK. A `/clear` mints a new vendor session id
  and a new transcript file, and NOTHING IN EITHER FILE LINKS THEM. The shim writes the link the files lack, under `--state-dir`:
  `shim/<workspace-key>/agent-id.json` names the conversation's
  `original_vendor_session_id`, and `shim/<workspace-key>/vendor-id/<id>.json`
  names the original a rotated id belongs to. `internal/identity` reads them;
  a rotated id books under its original, an id no record names books under
  itself (R9's resume rule). THE WORKSPACE KEY IS ENUMERATED, NEVER DERIVED:
  the reader holds only the vendor's lossy, non-invertible cwd slug, so it
  lists `<state>/shim` and takes the key from the records.
- THE RECORDS ARE KEPT PER SHIM DIRECTORY (`shimdirs.go`, 2026-12-24). A refresh
  stats `<state>/shim`, each `<key>/` and each `vendor-id/`, and hands the ones
  whose stamp moved to `Index.Reread`, the ONE way a record enters or leaves the
  index. A caller that is told by other means which directory changed calls
  `Reread` with it. `Refresh`, on `missClearInterval`, rereads them all, as the
  net under a change no stamp showed. The stamps follow the scan's rule
  (`internal/filestamp`). A directory that is gone takes its records with it. One
  that cannot be read keeps them and is stated once per condition at `warn`
  (`identity-refresh`); a record file that cannot be read keeps what was last read
  from it. The link `Resolve`'s fallback glob finds enters by `Reread` too, so its
  removal is seen like any other's.
- RESOLUTION IS AN IN-MEMORY LOOKUP ON THE READ PATH, and one directory question
  stands behind it. `rekeyRotations` resolves EVERY WATCHER BEFORE EVERY READ, and
  `Resolve` used to glob `<state>/shim/*/vendor-id/<id>.json` for every id in
  neither map — ~2900 globs a second on the owner's machine, ~1100 of them for
  cold runs that never resolve. A 10s `sample` of the live sidecar (pid 96084)
  found it holding 76–101% of a core inside `filepath.Glob` under `Resolve`, with
  poll ticks running seconds long. The index now remembers the ids it looked for
  and did not find, and `Index.RecheckLinks` — one stat per workspace, asked ONCE
  per read by `rekeyRotations`, and only while a file's book is still owed by a
  link (`awaitsLink`) — drops those misses when a link directory's stamp moved. It
  takes its own look although `RefreshIfMoved` took one within the second: it runs
  right before the transcripts are read, and a row converted under a book the disk
  already contradicted is never written again. Same shape as discovery's, and for
  the same reason: a link file lands INSIDE
  `shim/<key>/vendor-id/`, so one stat answers for every id under it. `Refresh`
  clears the misses outright and is the backstop for a write the stamps missed.
- THE BOOK IS RE-RESOLVED BEFORE EVERY READ AND BY EVERY RESCAN (`cycle.go`'s
  `rekeyRotations`, called from `readChanged`, `moveHolds` and `rescan`), because
  discovery order is not causal order: a link that lands after the transcript was first seen
  moves the watched file's book, and UN-PARKS it when the refusal that parked it
  was that very book move — the one refusal that stops being true. Nothing is
  duplicated, because `write_id` and `upsert_key` are digested from a file
  position that did not move.
- A ROTATION'S TRANSCRIPT IS HELD UNREAD UNTIL A RECORD NAMES ITS BOOK
  (`rotation.go`). Re-keying moves only the records read AFTER the link lands;
  the ones already committed under the file's own id stay there, and the store
  then SKIPS the shim's stream-plane writes of the same keys as book moves, so
  the daemon's watch on the conversation's real book never sees the cleared
  cut or the turn's answer (e2e `TestSecondRotateUnderRotatedIdentity`,
  2026-09-23: read at .322, link at .323, `final_answer_unresolved`). So a MAIN
  transcript that no record names, that OPENS WITH A CLEAR (or has not yet
  written the user record that says), in a project directory where another
  transcript IS named by a shim record, is not read at all: stated once at INFO
  (`rotation-hold`), re-examined when it or the shim's records change and at
  every look (`moveHolds`), after `rekeyRotations`, and read
  from its start the moment the link lands. Evidence only, no timer. A
  conversation the shim never recorded keeps R9's own-id default; a clear run
  outside the shim in a directory a shim conversation shares stays held.
- A FIRST ATTRIBUTION IS NOT A BOOK MOVE. A spool aged into residue before its
  launch line was read is watched with NO book, and the same pass is what
  finally gives it one. That arm is INFO and names its resolution source; only
  a move between two NON-EMPTY books is WARN, and only the parked arm may claim
  the shim's identity files said anything, because a spool's answer comes from
  the OWNER INDEX and is legitimately a `toolu_` id no identity file holds.
- IT SHARES THE READ'S CLOCK, NOT DISCOVERY'S, and that is the whole point. A
  record read under a book the link file has already superseded is committed,
  advances the cursor, and — for a file the store never parked — is never read
  again, so a resolution on the slower rescan tick would leave one conversation
  split across two books for good. Tie it to the read and no byte is converted
  under an identity the disk has already contradicted.
- SUBAGENT: `AgentId.value` == the `toolUseId` of the companion
  `agent-<id>.meta.json` — the `tool_use_id` of the call that SPAWNED the agent
  (the cross-plane minting rule; see "Identity and keys"). The vendor `agentId`
  of sidechain records, which the `agent-<id>` file name repeats, is a LOCATOR
  and NEVER an identity. There is no fallback: a meta that is missing,
  unparsable, or names no `toolUseId` HOLDS its transcript.
- `top_level`: the main agent for main-agent and sync-subagent frames; the
  subagent ITSELF when the spawn was backgrounded (its stream outlives the turn).
  UNSET only when genuinely unresolvable — residue naming no agent.
- Vendor identity (uuids, message ids, task ids) never crosses the contract.
- Every identity is READ FROM `tail.Context` (`MainAgentID`, `AgentID`,
  `SpawnBackgrounded`, `FileID`), defensively — empty means the reader has not
  supplied it — with path-derived fallbacks. Re-deriving what the reader already
  resolved is how the two halves of the seam come to disagree about whose book a
  record lands in.

### Keys and the write identity

- `write_id` = hex sha256 of `"shim-claude-sidecar|v<N>|" + file_id + "|" +
  offset + "|" + discriminator`, `<N>` being `convert.ConversionVersion`, where `file_id` is the tailed file's `dev:inode`
  identity — the SAME identity the store's cursor row is keyed by (ruling R-S1).
  DETERMINISTIC: randomness is forbidden, because replay idempotence at the
  store rests entirely on the same bytes minting the same id. The discriminator
  separates the several entries one record mints (a block index, `settle:<id>`,
  `terminal`, `diag`). A RECORD WITH NO FILE POSITION gets a RUN-SCOPED
  identity instead: `sha256("shim-claude-sidecar|v<N>|run:<run>|" + discriminator)`,
  carrying no offset at all. Exactly one record is like that — a terminal
  concluded from the ABSENCE of a file (a run swept up at boot, a spool that was
  never readable) — and inventing offset 0 for it would claim a byte nobody saw.
  Without it every inferred terminal in a process digests ONE id and the store,
  whose absorption is write_id equality, swallows the second run's terminal as a
  replay of the first, leaving that run open in every reader downstream. It is
  set through `Attribution.WriteScope`, and a file id ALWAYS wins over it. A
  frame carrying NEITHER is a READER defect and is raised as one; digesting an empty string would collapse every
  file onto one identity space keyed only by offset. The residue `write_id`
  minted in `residue.go` follows the same recipe with the `residue`
  discriminator, while its `upsert_key` still names the path.
- `upsert_key`, all of it in `internal/convert/keys.go` because the shim must
  mint the IDENTICAL key for the same unit:
  - `activity:<AgentActivityId>` — the vendor `tool_use_id` for a tool call;
    `<message.id>:<block ordinal>` for a text or thinking block.
  - NOT `question:<tool_use_id>`: an ask is STREAM-OWNED (`internal/convert/
    streamowned.go`). Both planes can name it, which is exactly why only one
    may write it — the shim gates the ask and holds the answer as a repeated
    `chosen`, while the transcript states it only as the vendor's
    comma-joined string, which question.proto's retired tag 4 says cannot be
    split back. So this reader converts neither the AskUserQuestion call nor
    its result, and drops both (a decision, never residue).
  - `terminal:<AgentId>:<record uuid>`, the bash row keys below,
    `session:context_cut:<uuid>`, `session:api_error:<uuid>`.
  - Residue with no unit identity is keyed `residue:<write_id>`, so a re-read
    supersedes its own row instead of appending a second copy of the same bytes.
- BLOCK ORDINALS RUN ACROSS THE LINES SHARING ONE `message.id` and reset only
  when it changes, so they equal the SDK's `content_block_start.index` the shim
  sees. Every block consumes an ordinal — including a `tool_use` block with its
  own id and an exempt block producing no unit — or the positions drift from the
  API message and the two planes stop agreeing.

### Frames, upserts and instants

- A frame is an UPSERT OF ITS WHOLE UNIT. A tool_result re-emits the unit's
  settled state under the same activity id, never as a child; nothing in this
  contract has a tool call as a parent.
- An assistant message becomes SEVERAL units (thinking, each text block, each
  tool_use), never one row.
- EXACTLY ONE UNIT PER API RESPONSE carries `usage` and `effort`: the unit for
  block 0 of the response. Every other unit leaves both UNSET, or a consumer
  summing units over-counts the bill by the number of blocks.
- A RESPONSE THAT PRODUCES NO UNITS AT ALL IS LEGITIMATE, AND THE RECORD THAT
  REPORTS IT NAMES THE REAL CAUSE. There are two, and they are different
  decisions: the EXEMPT SET (the tool is dropped at the call and at the result
  alike) and the DEFERRED ANNOUNCE (the unit is real and appears at the call's
  RESULT, because the subagent spawn's `created_agent_id` is not knowable until
  the launch answers). The record used to assert the exempt set unconditionally,
  which is a lie on the commonest shape it fires for — a response whose only
  block is a spawn — and it sent a reader hunting a modelling gap into a
  decision that was never taken. Each block that produced nothing answers WHY;
  the record renders the distinct causes in block order. A response producing
  nothing for a cause NO BLOCK NAMED is stated as a modelling gap, because that
  is what it is. The accounting still has nowhere to land either way, so the
  record stays loud.
- INSTANTS COME FROM THE FILE, never a clock here. Every `started_at` /
  `settled_at` is the record's own timestamp, so a re-read after a restart mints
  byte-identical frames under byte-identical write ids.
- EVERY ENTRY STATES ITS CONVERSATION PLACE (`StoreEntry.place`), stamped once
  per record at the converter's door (`Converter.Line` → `stampPlace`,
  `internal/convert/place.go`), exactly as the turn is. `at_ms` is the timestamp
  of the record that OPENED the entry's unit: the earliest
  `AgentActivityStartedAt` the entry's frame states (a start arm, or a settle's
  restated start), so a unit first written at its RESULT (a deferred spawn
  announcement) is still placed at its call; otherwise the record's own
  timestamp. `ordinal` is the entry's index among the entries the record
  produced. Both come from the bytes, so a re-read mints the identical place. A
  record with no parsable timestamp whose entry states no start leaves the place
  UNSET, and so does every entry minted outside a transcript record (a spool's
  bytes, an inferred terminal): the store orders those by receipt. The store
  keeps a row's first stated place, so a settle never moves its unit.
- PRESENCE, NEVER SENTINELS: an unreported figure stays UNSET. An absent effort
  is not "low"; an absent retry hint is not "retry now"; an absent sandbox report
  is not "sandboxed"; an absent subagent total is not zero.

### Joins — one indexed lookup each, never a lineage walk

- Tool RETURN → its call by `tool_use_id`. One remembered entry per OPEN call
  (name, input, start instant), deleted on settle, so the map is bounded by
  in-flight calls rather than transcript length.
- SKILL document → its call by `sourceToolUseID` on the isMeta user record.
  Direct and structural; the old skill-name-versus-whatever-arrives-next
  correlation is explicitly retired.
- IDE diagnostics → the last write/edit unit by ADJACENCY. One remembered value,
  sanctioned at the schema because the vendor's record carries no call id.
- Spawned agent → its spawn via `AgentSubagentStart.created_agent_id`.
- An ORPHAN tool_result (its call is behind the cursor) lands as
  `vendor_specific{kind:"orphan_tool_result"}` with a WARNING. It is a genuinely
  lost settle after a restart, so it is loud, not verbose.

### An edited or re-sent prompt is ONE row (owner ruling 2026-09-27)

The feed shows ONLY the version of a prompt that got the answer
(`internal/convert/resend.go`). When a person edits or re-sends a prompt
before it is answered, the CLI writes a NEW user record (own uuid, promptId,
timestamp) on the SAME `parentUuid` and keeps the abandoned version in the
file. Drawing each record as its own prompt put every abandoned version in the
feed; one observed book held 24 such sets.

- The newest emitted EXTERNAL prompt is an UNDECIDED SIBLING SET until an
  `assistant` record descends from one of its members. Attachments, local
  commands and other bookkeeping land under abandoned versions too, so only an
  answer decides.
- A new external prompt on the undecided set's parent JOINS it and is written on
  the set's ROW — the first member's `prompt:<uuid>` key and turn — so it
  supersedes that row's words. There is never a second row: a LIVE re-send
  replaces the pending bubble in place, and a replay reads one row.
- When the answer descends from a member OTHER than the one the row holds, the
  row is written again with that member's words, on the answer record's file
  coordinates (discriminator `answered_prompt`).
- A prompt on another parent, one written after the set was decided (an edit of
  an ANSWERED prompt), and a PARENTLESS prompt each keep a row of their own.
- Nothing is deleted: every version's record is read and every write is
  ledgered; only one row's content is superseded. The records under a re-sent
  version are stamped with the row's turn.
- Memory is one set, from its first prompt to its answer. A restart's boot
  rewind re-reads from the newest prompt, so an undecided set's newest member is
  re-remembered; an earlier member the rewind stopped short of is not, and an
  answer to it then leaves the row holding the newest member's words.
- Scope: external prompts only. Zettel's own `sdk-cli` prompts are drawn by
  the stream plane, and a keep-alive or a task notification is never a member.

### Deliberate departures worth knowing

- THE SPAWN UNIT IS ANNOUNCED AT ITS RESULT, not at its call.
  `created_agent_id` is the join key the flat model rests on and is not optional,
  but the vendor names the created agent only in the launch's answer. Announcing
  with it unset breaks presence; inventing one breaks identity. The settled frame
  carries the ORIGINAL call instant so a drawn clock measures the spawn.
- A SKILL and a MONITOR settle later by design (`settlesLater`): a skill's own
  return is a bare acknowledgement and the DOCUMENT settles it; arming a monitor
  does not end it. This is kept distinct from a settle the converter FAILED to
  perform, or a handled record would be reported as a mapping gap in the very
  query built to find real ones.
- A TASK ACT is instantaneous at this tier: what the tracker did and where it
  left the task both come from the result, so the call announces nothing.

### The exempt set, and its one carve-out

Dropped entirely: every tool in `proto/vocab/exempt-tools.json`, the list this
producer's `exemptTools` and the shim's `EXEMPT_TOOLS` are each asserted against.
No tool is exempt in only one producer. A dropped result still reports the
launch it names, because a `Workflow` run's spool is attributed from it alone.
A drop is not residue: filing a known built-in as `unknown` would pollute the
query that finds real modelling gaps.

CARVE-OUT: the `TaskStop` CALL stays dropped, but its RESULT is CONSUMED as the
owning task's CANCELLED terminal before the drop. Deliberately-stopped work must
resolve cancelled, never LOST.

WHERE each is minted differs, and the reason is which producer holds the
evidence:

- AN AGENT TASK settles IN THE CONVERTER — the spawn unit is a line in this
  stream's own book — as `AgentSubagent.failure.stopped_by_user`, keyed by the
  CALL that spawned it (`activity:<tool_use_id>`), never by the vendor task id.
- A SHELL TASK does NOT: its terminal owes the output the run produced, and
  those bytes are in a spool this converter never reads. The converter reports
  `TaskStopped(taskID)` and the READER mints
  `AgentBash.success.interrupted.by_user` through the spool's own handler,
  keyed `bash:<run>:terminal`, carrying the bytes read so far.

Both branches REFUSE rather than guess when no launch on this stream opened the
task: the record is stored whole as `vendor_specific` (`task_stop/unlaunched`),
because keying a terminal on a vendor task id would settle a row no reader can
join to a call.

### Withholding classes (`vendor_specific`)

CLI bookkeeping and machinery (`mode`, `permission-mode`, `queue-operation`,
`last-prompt`, `ai-title`, `pr-link`, `frame-link`, `file-history-*`,
`attribution-snapshot`, `system/local_command`, harness-injected user records
(`user/meta` — the system reminder and the `<local-command-caveat>` a slash
command's envelope is preceded by), user-role records no person typed
(`user/slash_command`, `user/local_command_output`, `user/interrupt`,
`user/task_notification` — see below), and the informational /
turn_duration / stop_hook_summary / away_summary / scheduled_task_fire /
model-refusal / agents_killed system lines); context-cut exclusions and the other
attachment machinery as `attachment/<type>`; the synthetic
`"No response requested."` assistant record; unmodeled content blocks as
`content_block/<type>`; workflow journal records (`workflow_journal/<type>`),
workflow spools (`spool/workflow`) and a workflow run's PER-AGENT TRANSCRIPTS
(`workflow/agent_transcript`) — workflow is KICKED this wave, so all three are
discovered and tailed so nothing is lost, and converted to nothing yet. A
per-agent transcript holds ORDINARY TRANSCRIPT RECORDS rather than the journal's
two shapes, so running it through the journal converter filed every record as
`unknown` — "we do not model this", which is false and which buries the real
modelling gaps that query exists to find.

USER-ROLE RECORDS NO PERSON TYPED ARE NEVER A PROMPT (`internal/convert/
bookkeeping.go`). The vendor files its own bookkeeping under the user's role,
and each shape goes where the stream plane sends the same fact:

- a command the CLI answers ITSELF — its expanded envelope, named local either
  by the `<local-command-caveat>` record it is the child of or by the schema's
  `SessionCommand` table (`sessioncommand.go`, read off the enum options), and
  the bare `/compact` line some CLI versions write — is `user/slash_command`.
  `/clear` keeps its context-cut arm; a /compact's cut is its boundary's row;
- a local command's printed output (`<local-command-stdout>` /
  `<local-command-stderr>`, the ANSI "Compacted" notice included) is
  `user/local_command_output`, as the shim files `local_command_output`;
- the interrupt marker `[Request interrupted by user…]` is `user/interrupt`;
- a `<task-notification>` (`origin.kind: "task-notification"`, or that shape
  on a CLI writing no origin) SETTLES the backgrounded agent spawn it names on
  `activity:<tool_use_id>`, the frame and key the shim writes from
  `task_notification` (`tasknotification.go`) — only for a launch THIS stream
  read; a DETACHED SHELL run's notification is `user/task_notification`
  residue whose fact travels to the reader (`SetShellConclusionObserver`),
  which ends the run from its spool; anything else it says is
  `user/task_notification`;
- any other non-`human` `origin.kind` is `unknown` residue.

A PROMPT COMMAND (a custom command's envelope: no caveat, not in the table) is
served as the text the person typed, `/name args`. A prompt carrying
`<pasted_content …>` stays a prompt verbatim. A record stating
`origin.kind: "human"` is never reclassified by its shape.

R15: a FILE-PLANE USER PROMPT is `vendor_specific{kind:"user_prompt"}`, never a
page line. `AgentPrompt` carries a `TurnId` and a `PromptOrigin`, both
daemon-minted; a file reader holds neither, so no history page can regrow a fake
prompt bubble from this producer. The shim's `AgentPrompt` is the one served form,
and a subagent's commission rides `AgentSubagentStart.prompt`.

### Residue is never persisted

Owner ruling 2026-09-13 (`docs/STORE-VOLUME-PROPOSAL.md` item 1). ONLY TYPED
ENTRIES ARE PERSISTED. Every residue outcome — `vendor_specific` of any kind,
`unknown`, and `unparsed` —
is classified, counted, and NOT WRITTEN.

WHY: NOBODY READS IT. Those three arms have zero readers anywhere downstream —
not in the daemon, not in the webapp, not in the editor — and the measured store
(1.64 GB, 612,214 rows) is overwhelmingly made of them. The volume was stored
for nothing.

- `internal/convert/neverpersist.go` holds the predicate (`IsResidue`) and the
  counting label (`ResidueLabel`); `cycle.go withholdResidue` applies it.
- IT SITS IMMEDIATELY ABOVE `storeWrite`, THE SIDECAR'S ONLY DOOR TO THE STORE.
  Residue is minted by the converter, by three handlers and by the detached-stop
  seam, so a filter at any producer is a filter the next producer forgets. A rule
  enforced at the one write path is a rule about the SIDECAR rather than about
  the callers that happen to exist today.
- THE DISCOVERY MANDATE AND THE CLASSIFICATION ARE UNTOUCHED. Every line is still
  read, framed and filed under its own arm by the branch it always was, and the
  golden-corpus census still pins the vendor_specific kinds the converter mints —
  a new kind appearing there is still a mapping regression. Only the write is
  skipped.
- KEEPALIVE IS NOT RESIDUE, and it is not withheld here. A keep-alive's record
  is dropped by the converter itself, per RECORD, before any entry leaves it
  (see "Keep-alive"), so no entry on the `unserved_item.keepalive` arm is minted
  at all; rows on that arm written before 2026-09-23 stand in the store as they
  are.
- THE FORWARD-COMPAT ARGUMENT MOVES TO THE COUNTS. `unknown` used to be kept on
  the grounds that its stored row IS the coverage for a vendor behavior nobody
  has modelled. The classification, the per-record `residue-drop` label and the
  per-file summary are that coverage now — and nothing is unrecoverable, because
  the sidecar's sources are the vendor's own DURABLE files: the day a residue arm
  earns a model, the file is simply re-read.
- THE CURSOR STILL ADVANCES. It rides the batch, not the entries
  (`PollResult.Changed` turns on the offset, not the entry count), so a batch
  whose every record was residue still commits the reader's position — the bytes
  were read, and re-reading them would produce the same nothing. A batch left
  with no entries AND no cursor advance is not sent at all.
- LOGGING. Each withholding is DEBUG (`residue-drop`), carrying the residue label
  on `reason` and NO `upsert_key` — it announces no row, and a key nobody can
  look up is exactly what the field-set contract forbids. The boot walk states
  one INFO `residue-drop-summary` PER FILE at the catch-up edge
  (`cycle.go summarizeWithheldResidue`), carrying the counts by label; the
  inferred batches, which name no file, are summarized under their own record. A
  file that withheld nothing states nothing.

### The residue shape catalog

Owner ruling 2026-09-13 (`docs/REALTEST-JUDGEMENT-CALLS.md`, "the
unmodelled-line shape catalog"). Withholding a residue line takes its bytes out
of the store and, with them, the only evidence the vendor emits that line at
all. THE SHAPE IS WHAT SURVIVES: one row per distinct recursive key structure,
so the vendor's API stays discoverable at a cost bounded by the number of shapes
rather than by traffic.

`internal/convert/shape.go` renders and hashes it; `cycle.go withholdResidue`
contributes one observation per withheld line, at the same door that withholds
it. The rows live in the store's `residue_shapes` table and are read back with
`ListResidueShapes` (see that module's AGENTS.md).

**THE CANONICAL RENDERING, AND EVERY CLAUSE IS TESTED**
(`internal/convert/shape_test.go`):

- an OBJECT renders as `{key:shape,...}` with its keys SORTED and recursed, so
  the shape does not depend on the order the vendor serialized them in;
- an ARRAY renders as `[shape]` where the element shape is the MERGE of every
  element — the union of their keys — so a list of ten near-identical content
  blocks is one shape and not ten. An always-empty array renders `[]`;
- a SCALAR contributes only its JSON TYPE (`string`, `number`, `bool`, `null`)
  and never its value, which is what makes two lines differing only in what they
  say one shape;
- a position that took SEVERAL forms renders them all, sorted and joined with
  `|`, so a union is stated rather than resolved by picking a winner.

**THE ID WILDCARD, AND IT IS THE LOAD-BEARING CLAUSE.** An object key that looks
like a GENERATED ID is replaced by the single key `*`, and several id keys in one
map MERGE under it exactly as an array's elements do. Without it a map keyed by
tool-call id mints a brand-new structure per line, which is the one failure mode
that turns a bounded catalog back into a copy of the corpus. A key is an id when
it is:

- a uuid in the canonical 8-4-4-4-12 hex form;
- `toolu_`-prefixed or `msg_`-prefixed with something after the prefix — the
  vendor's own two spellings;
- a hex run of SIXTEEN characters or more. Shorter runs are excluded on purpose:
  `deadbeef` is also a word;
- nothing but digits, which is an array-shaped map's index.

Everything else is a vocabulary key and is kept VERBATIM. The rule is narrow
deliberately: a shape whose key names have been guessed away describes no API.

**THE HASH** is SHA-256 over the rendering, lowercase hex, and it is the
catalog's primary key.

**WHAT ELSE THE OBSERVATION CARRIES.** The `kind` is the withheld tally's own
label (`ResidueLabel`), so a `--kind` filter matches what the summary said. The
`first_example` is the residue arm's own payload: for `unparsed` that IS the
vendor's bytes, and for `vendor_specific`/`unknown` it is the decoded payload
re-serialized as COMPACT JSON — this door sits above the converter, so the
frame's original bytes are no longer in hand and the example agrees with the
vendor's line in every key and value while differing in key order and
whitespace. Bytes that are not JSON at all have no key structure and share the
one `<unparsable>` row, whose example says why the parse failed.

**DEDUP AND DELIVERY.** Observations are deduped WITHIN the batch by hash, first
example kept, because a boot walk reads thousands of lines of one shape and one
observation per line would send the catalog the very volume it exists to avoid
storing. They ride the same `WriteBatchRequest` as the records and the cursor
advance, so an observation taken from bytes that advance consumes commits with
it or not at all. A BATCH OF ONLY RESIDUE IS THEREFORE SENT — carrying no
entries and only its observations — because an observation dropped for looking
like an empty batch is a shape no re-read ever observes again. A batch with no
entries, no cursor advance and no shapes is still not sent.

**THE SUMMARY.** The per-file `residue-drop-summary` states `new_shapes`: how
many hashes THIS PROCESS saw for the first time. A shape seen in an earlier
batch still rides the wire (the store's count must rise) but is not news.

### Keep-alive

NOTHING OF A KEEP-ALIVE IS STORED, ON EITHER PLANE (2026-09-23). No purpose
needs the rows: the keep-alive's send, its answer and the rewind anchor are the
shim's in-memory state, a resume reads the vendor's own file, and nothing reads
a stored keep-alive row (the store serves only page lines and bash runs, and the
daemon has no store client). So the shim writes nothing for one, and the
converter drops every entry a keep-alive's record converts to — one DEBUG
`keepalive-skip` record per record, carrying no `upsert_key`. The record is
still read and converted in full, so every join it opens or settles stays warm.

THE RULE READS THE TRANSCRIPT'S LINKS, NEVER ARRIVAL ORDER (`internal/convert/
keepalive.go`). The vendor's file is a tree whose records interleave: a real
prompt after a rewind parents onto the anchor while the keep-alive's late
records still parent onto the keep-alive, a compaction's summary query runs
beside one, a task notification opens a turn while one is pending. The old
one-bool rule served the keep-alive's `.` whenever another prompt landed first,
and lost the bit across a restart. Now:

- a USER record with a `promptId` is the keep-alive's when that promptId is a
  keep-alive prompt's; a prompt (prose, not meta, not a compaction summary)
  whose first text block BEGINS with `<!--zettel:keepalive-->` makes its
  promptId one. A different promptId is a different turn, whatever its parent —
  a task notification or a peer message chained onto a keep-alive stays served;
- a USER record with no `promptId` (an older CLI) is classified by the marker
  when it is a prompt, and follows its parent otherwise;
- EVERY OTHER RECORD FOLLOWS ITS PARENT (`parentUuid`). A record with none — a
  compaction boundary, the CLI's unchained bookkeeping — is no keep-alive's, so
  a compaction beside a keep-alive is served: the conversation really was
  compacted, and the shim clears its rewind anchor on it for that reason.

A RESTART LOSES NOTHING. A resumed tailer primes its `tail.Primer` handler with
what the file said before the first frame it delivers, before the first
`Handle`; the session transcript handler seeds the converter from it with the
same rule (DEBUG `keepalive-seed`). The boot rewind alone is not enough: it
stops at the LAST turn start, which is another prompt whenever one landed
between the keep-alive's prompt and its reply. A failed read fails the poll,
which commits nothing and primes again next time.

A RESTART READS ONLY THE KEEP-ALIVE LINES (`internal/tail/keepalivelines.go`).
Every advance of a session transcript's cursor states where the keep-alive lines
before it begin, or that they are unchanged (`store.v1.CursorKeepalive`), and a
resumed tailer hands its handler those lines alone (`Primer.PrimeLines`,
`SeedKeepaliveLines`). Only a line a keep-alive produced ever changes the rule's
sets, so the answers are the ones the whole prefix gives.

- UNKNOWN IS NOT EMPTY. A cursor served without the message costs one read of
  the whole prefix (`Primer.Prime`), and the set is stated from then on, empty
  or not. A file that starts over at 0 starts from the known, empty set.
- A STATED LINE THAT CANNOT BE ONE is a violated invariant (past the resume
  point, out of order, or no keep-alive record): one ERROR `keepalive-lines`
  with the file, the offset and the cause, and the whole prefix is read. A read
  that fails says nothing about the set and is retried like any other.
- EVERY WRITTEN CURSOR STATES WHAT IS KNOWN. `Poll` does it for a result that
  changes something; `healShort` writes one that does not, so it calls
  `StateLines` itself. Only a tailer that resumed without the set and has read
  nothing since says nothing.
- "UNCHANGED" IS SAID ONLY OF A SET THIS TAILER HAD COMMITTED ITSELF, so its
  first advance always states the set whole. The cursor it was handed may have
  come from an earlier spelling of the file's identity, and the store keeps the
  set under that one.
- `Commit` puts the set itself on the committed cursor, as the store would serve
  it, because the reader resumes a dropped file from that cursor.

### Context lifecycle, and the one legitimate hold

- `/clear` is detected by UNWRAPPING the expanded command envelope; the literal
  never appears on disk. The envelope must be the ONLY content — an argument or
  surrounding prose means the prompt quoted a command rather than invoking one.
- Compaction COALESCES the `system/compact_boundary` record with the FOLLOWING
  summary line in FILE ORDER. Never timestamp order: the harness composes the
  summary before writing the boundary, so the summary's timestamp is EARLIER, and
  a timestamp-ordered assembly pairs every boundary with the wrong summary in a
  session that compacted twice.
- Both land as `AgentUpdate.context_cut` — a page line of the MAIN agent's book,
  keyed `session:context_cut:<record uuid>`. A clear carries no token delta,
  because the vendor's reset record states none.
- THE HOLD is the only one: a trailing boundary is deferred (cursor parked before
  it) when the reader redelivers, bounded to ONE redelivery, and converted
  without its summary on the forced delivery — loudly.

### API errors

`system/api_error` → `AgentUpdate.api_error` = `ApiRequestFailed{message, kind}`,
a page line keyed `session:api_error:<uuid>`. EVIDENCE, NEVER A TERMINAL: the
turn's end is the frame-level failure arm and nothing else. The kind is the
VENDOR'S taxonomy, read from its `type`, falling back to its numeric status; an
unmodeled type is carried by name, and a transport failure (which has no vendor
type at all) is named `connection/<code>` rather than guessing a modeled kind.

### Detached shell spools

THE RUN IS THE SPAWNING CALL'S `tool_use_id`, never the vendor task id — the one
identity a detached command is announced under on BOTH planes, and equal to the
`DetachedWorkId` a consumer addresses the run by. The reader resolves it from the
launch it observed and hands it over as `tail.Context.RunActivityID`; a spool
that reaches the handler without one is a reader defect (an unclaimed spool is
HELD, not read), refused loudly.

ONE ROW PER KIND OF FACT, and ONLY WHAT IS RENDERED IS STORED (owner ruling
2026-09-23: output beyond what is rendered is not stored):

- `bash:<run>:start` — a start row, if a producer ever mints one. The sidecar
  does not: a spool exists only after the STREAM plane announced the launch.
- `bash:<run>:tail` — the run's RENDERED TAIL, `AgentBash.tail`, superseded
  WHOLE by every batch. It holds at most `AGENT_BASH_TAIL_CAP_BYTES`
  (conversation.v1 `AgentBashTailCap`, the one constant the daemon draws by
  too) and states the `bytes_omitted` and `lines_omitted` before it. The
  handler cuts it exactly as the renderer draws it (a line start once anything
  is omitted), so the daemon draws it verbatim and nothing past what is drawn
  is ever written.
- `bash:<run>:terminal` — the single terminal, however often it is restated.

THERE IS NO OFFSET AND NO GAP DETECTOR. The retired delta model keyed one row
per delta by `from_offset` and needed the deltas contiguous from 0, so a
claimed spool's WHOLE file was stored; a snapshot that states its own omitted
count cannot have a hole. Rows under the retired `bash:<run>:<from_offset>`
spelling are left in the store as outmoded.

THE WINDOW IS A PURE FUNCTION OF THE FILE'S PREFIX (`RunOutput.Absorb`). A batch
that does not begin where the window ends — a restarted process's first batch,
a batch re-read after an unacknowledged write, a file reset to zero — RESEEDS
the window by streaming the file's prefix (64 KiB at a time), so the tail it
writes is the one it supersedes, never one started over from the resumed
cursor and never one holding a re-read batch twice. The tail row's write
identity is digested from where the window ENDS, so a re-read mints the same
identity and the same bytes. A reseed that cannot read the file WITHHOLDS the
batch's tail (ERROR) and the next batch reseeds; a window missing the prefix
would state wrong omitted counts for the rest of the run. A terminator in such a
batch still ends the run, with its output `not_observed`.

The bound firing is recorded ONCE PER RUN at INFO (`run-output-bound`).

`EXIT=<code>` → `AgentBash.success.completed` with `termination.exited`. The
matching is strict (last line of the batch, newline-terminated, line-start, at
most three digits) because `EXIT=` is common as ordinary output — 23 of the 44
real spools carrying it have it only mid-line. The raw codec carries nothing, so
whether a batch BEGINS a line is answered from whether the previous batch ended
on a newline — which the handler alone knows, and without which a marker
arriving on its own poll (the ordinary case) was never detected at all.

A TERMINAL CARRIES THE RUN'S OUTPUT, not the batch's: the handler holds the
run's window, bounded at `AGENT_BASH_TAIL_CAP_BYTES` (`maxRememberedOutput`),
and states `partial{bytes_omitted}` past the bound rather than claiming
`whole`. The daemon draws a detached run's ending from the terminal (exit,
cancel, lost) and its body from the tail row, never the terminal's output, so a
larger bound stored bytes for nobody.

### Bounded writes

Every batch is one store transaction, so a batch sized by the file was a write
sized by the file (one held the store 163s on 2026-09-23). `internal/tail`
bounds each Poll at `MaxBatchBytes` (1 MiB) and `MaxBatchFrames` (128); the
cursor stops at the first frame past the bound. A bounded batch reports
`PollResult.More` (never for a batch holding a frame) and `readChanged` reads
that file again, inside the same slice deadline. Each bounded
batch supersedes the run's one tail row, so a long spool costs one bounded row
per batch and the store never holds more than the tail.

LOST (`file_vanished` | `went_silent` | `swept_up`) →
`AgentBash.success.interrupted` with `cause.lost` naming the arm (landing 3).
`by_user` and `timed_out` name DECISIONS and neither is what happened. A stop the
vendor recorded IS a decision and is the one place `by_user` is set — minted by
the SPOOL's handler, not by the transcript's converter, because the terminal owes
the bytes only the spool holds. A stop for a spool not yet claimed is held as one
pending value per task and applied on claim; it is retired only on a durable
write, and untracks the run at the same moment.

EVERY TERMINAL THE READER MINTS FIRST READS BACK WHAT THE SPOOL SAID BEFORE THIS
PROCESS JOINED IT (`resumeOutput`), a LOST one included: the tracker holds a run
whose spool cannot be read now (`stale.Tracker.HoldWhile`, `holdLost`), and that is
stated once at ERROR. A spool that is gone is not waited for.

A GAP REMAINS. The facts not yet applied are held in memory. A process that dies
with one pending, for a spool it could not read or for a run no scan has yet found a
spool of, loses it when the transcript has moved on to its next turn. The run is
then concluded LOST by the next process if that one finds its spool. With no spool
left to find, it stays live until the shim reconciles its session or the machine
reboots (`preboot.go`).

Every terminal takes the run's one row (`bash:<run>:terminal`). The LOST one and the
notification's have write identities of their own (discriminators `bash_lost` and
`bash_notified`, every other `bash_terminal`): a quiet spool is LOST at the same
position its notification is later minted from, and a terminator may begin where the
notification's was minted, so sharing an identity had the store absorb the true
ending or the exit status. A LOST after an
observed ending is refused by the store (`lost_over_settled`), and the sidecar
asks before it mints one.

A non-zero shell exit is COMPLETED, not a failure arm; empty search results are
SUCCESS with an empty answer.

#### A terminal states what it OBSERVED, and `not_observed` when it observed nothing

`AgentBashOutput` has three arms, and they are three different facts:

- `text{stdout: "", whole{}}` — the COMMAND printed nothing. A positive claim
  about the command.
- `text{..., partial{bytes_omitted: n}}` — the CARRIER cut it.
- `not_observed` — THE PRODUCER DOES NOT KNOW. Nothing on disk said what the
  run printed.

A terminal minted for a run whose spool this handler NEVER READ — swept up at
boot, or a file that was never readable — states `not_observed`. It may not say
`text{stdout: ""}`, which would put words in the command's mouth, nor
`partial{bytes_omitted: 0}`, which claims nothing was cut. The converse matters
as much: a run we DID read that printed nothing states empty `text{whole}`,
because that is something we know and downgrading it would throw it away.

Such a terminal is MINTED, never refused. A refused terminal is a run left open
forever in every reader downstream, which is strictly worse than one that
honestly says it saw nothing — and refusing was what made the `swept_up`
conclusion, whose whole premise is a spool nobody read, unstatable.

### Logging

Every logical branch logs. CORRELATION KEYS RIDE DEDICATED `logging.Context`
FIELDS AND NEVER MESSAGE TEXT — a record whose identifiers are interpolated into
a sentence cannot be filtered or joined by the integration loop that reads these
logs. One base helper per package sets producer, path, file id, offset, agent,
vendor session and task (`Attribution.ctxFor/ctxWarn/ctxError` in `convert`,
`handleCtx/handleWarn/handleErr` in `handler`); a call site adds only what is
specific to its branch (`ActivityID`, `UpsertKey`, `WriteID`, `BookAgentID`).
Per-record success paths are VERBOSE; refusals, invariant violations, withheld
classes reaching a warning threshold, and every failure are normal verbosity.

### Suites

The packages are `internal/convert` and `internal/handler`.

`internal/handler/golden_test.go` is the contract test: it drives every
file-plane corpus fixture under `testdata/corpus/` plus the real transcript under
`projects/` and asserts zero `unparsed`, zero `unknown`, the declared
`vendor_specific` set, all four envelope duties on every entry, write-id
uniqueness, and byte-identical output across two runs. `testdata/corpus/stream/`
is excluded deliberately: those are SDK probes, the shim's input, and converting
them here would test a path production never takes. A shape gap found later
becomes a fixture there FIRST, then a fix.

### What was read

`pickup.go`. Each batch the store took is a `tail-pickup` at DEBUG, and only the
first of a file by this process at INFO: it says that the file is read at all.

- A FILE'S BURST IS ONE INFO `pickup-burst`, stated once the file has been quiet
  for a rescan interval, is dropped, is replaced or cut short, or the process
  stops in order. It holds `from_offset` and `offset`, `batches`, `records`, and
  the slowest pickup, `slowest_ms`, with its record's time, `slowest_record_at`.
- EVERY DELAY IS IN `zettel_sidecar_pickup_seconds`: from the vendor's timestamp on
  the last record of a batch that carries one to the store's answer. Read it for a
  latency; the records name the file.
- A record from before the process began producing, a re-derivation, and what a
  rewound watch reads again (`watched.readTo`) are in the burst and not in the
  histogram: none of them waited for this reader. A spool's bytes carry no
  timestamp.
- To see each pickup, or to await one in a test, raise the level
  (`ZETTEL_LOG_LEVEL=debug`).

## Performance lessons (living document)

THIS SECTION IS A LIVING DOCUMENT. Whenever an important performance lesson
about the sidecar is found -- at runtime or in its tests -- add or update an entry
here: what was slow or heavy, the evidence with numbers and the date, the fix
and its commit (or the open item). Test-performance lessons also go into the
`/zettel-tests` skill; runtime profiling and the perf-sensitive list live in
`/zettel-profile`.

- The spool glob `/tmp/*/*/tasks/*.output` listed the children of every /tmp entry, including a dead RAM-disk mount, and hung the live sidecar uninterruptibly (state U); its restart then cost launchd's 20s ExitTimeOut. Spools are globbed only below a uid dir (741051189, 02afdccf7's spelling fix).
- Two integration tests booted a full sidecar with no ZETTEL_LOCK_DIR and overwrote the live sidecar's build report, so every boot read the live sidecar as stale and restarted it; a test's sidecar reports into its own run directory (496a17d14).
- A rescan cost the whole tree's size (2026-12-24, about 8,540 targets, a host with a full vnode table): seven globs a pass took 453-687 ms of CPU, 1.2-4.6 s of wall and up to 20.1 MB of disk reads, during which no transcript was read. Asking whether each dormant transcript owed a re-derivation added 24-219 ms of CPU and up to 1.3 s. Re-reading every identity record cost 17-24 ms, on every rescan and every tick that found a change, and its two fingerprints 2.0-4.8 ms on every other tick. Keeping each listing and record under its directory's stamp brought the unchanged scan to 13-26 ms of CPU and no disk read, over 9,426 targets, the re-derivation question to a walk of the cursors in memory, the identity refresh to 0.6-1.2 ms and a tick's two looks to 0.8-1.5 ms.
- A file dropped as drained was admitted again by every lock change, identity change and rescan while its conversation kept draining, and dropped again on the next tick without being read: 163,217 admissions and 247,727 drops in the day before 2026-12-24, 195,875 `spool-claim` records for 710 spools (190 MB, each also a ClientLog call), and about 13,000 repeated `identity-resolve` records. The drop is now remembered (`active.go` `owedAgain`). Newly held spools are counted in at most one record per rescan instead of one record each, 10,024 a day.
- Polling every watched file once a second made the median line wait 0.52s and the p90 line 0.99s for its read (2026-12-23, 41 pickups on the live sidecar), and every answer's text with it. The kernel now says which path changed ("The loop"). A watch on every DISCOVERED file is still refused: that is what exhausted the file table on 2026-09-13.
- Asking the kernel once a second whether each workspace's lock was held cost 2.5 ms of CPU a time for 285 locks (2026-12-24), 0.0025 cores with nobody writing, more than twice the sidecar's idle goal by itself. Both edges are events now ("The loop"), and the look runs only while something needs it.
- One INFO record for each batch read was 34,000 records a day (2026-12-23), 14% of what was left after the drained files and the new spools were dealt with. A burst is one record now, and the delays are a histogram ("What was read").
