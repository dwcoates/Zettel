-- GENERATED from schemaDDL (schemareplay_test.go). DO NOT EDIT, and never
-- resolve a merge conflict here by hand: take either side, then regenerate with
--
--   go -C "$(git rev-parse --show-toplevel)/daemon" test ./internal/wsm -run '^TestTheFreshSchemaIsWhatTheReplayProduces$' -update
--
-- Every object of a fresh wsm.db as its final CREATE statement, in the order
-- the file holds them.

-- table layout
CREATE TABLE layout (
  id      INTEGER PRIMARY KEY CHECK (id = 1),
  version INTEGER NOT NULL,
  additive_through INTEGER
, alone_through INTEGER);

-- table repositories
CREATE TABLE repositories (
  id             TEXT PRIMARY KEY,
  dir            TEXT NOT NULL UNIQUE,
  name           TEXT NOT NULL,
  default_branch TEXT NOT NULL,
  -- Whether the repository's roster section is collapsed. See
  -- repositoriesFoldedDDL and SetRepositoryFolded.
  place INTEGER NOT NULL DEFAULT 0, kind TEXT NOT NULL DEFAULT 'git' CHECK (kind IN ('git', 'zettel')));

-- table tasks
CREATE TABLE tasks (
  id         TEXT PRIMARY KEY,
  title      TEXT NOT NULL,
  done       INTEGER NOT NULL,
  created_at INTEGER NOT NULL
, folded INTEGER NOT NULL DEFAULT 0);

-- table workspaces
CREATE TABLE workspaces (
  id               TEXT PRIMARY KEY,
  -- A WORKSPACE WHOSE REPOSITORY IS UNREGISTERED IS AN INVARIANT VIOLATION and
  -- must be impossible (owner ruling, 2026-09-13). This reference is where
  -- SQLite holds it; the layout-3 fixture carries the same declaration, so no
  -- migration adds it and no migration may rebuild the table without it. See
  -- repoinvariant.go for the other three layers and the boot-time report.
  repo_id          TEXT NOT NULL REFERENCES repositories(id),
  dir              TEXT NOT NULL UNIQUE,
  name             TEXT NOT NULL,
  branch           TEXT NOT NULL,
  parent_branch    TEXT NOT NULL,
  parent_id        TEXT REFERENCES workspaces(id) ON DELETE SET NULL,
  closed           INTEGER NOT NULL,
  attention        INTEGER NOT NULL,
  priority         INTEGER,
  task_id          TEXT REFERENCES tasks(id) ON DELETE SET NULL,
  is_current       INTEGER NOT NULL,
  last_selected_at INTEGER,
  -- When the workspace LAST DID REAL WORK: the most recent turn start or turn
  -- close, stamped inside the turn writes (PutTurn/CloseTurn) at the genuine
  -- activity edge. NULL until the workspace takes its first turn. It is NOT
  -- the roster when-column's source: that column counts from the last turn
  -- END, which every workspace read derives from turns.closed_at (see
  -- workspaceColumns and resolve/sidebar's when()).
  last_activity_at INTEGER,
  merged_at        INTEGER,
  serving_instance TEXT,
  -- The pid of a shim a daemon SPAWNED for this workspace, written at the
  -- instant the fork returned and cleared when that spawn is stood down. It
  -- is NOT sessions.shim_pid: that one names the shim SERVING A SESSION and
  -- exists only once a session row does, so it says nothing at all about the
  -- window between the fork and the shim's first bound socket -- the window
  -- in which a successor daemon reads "lock free, socket absent" and spawns a
  -- SECOND shim onto one session socket. See spawnedShimPidDDL and
  -- boot.sequence's starting-survivor wait.
  spawned_shim_pid INTEGER,
  created_at       INTEGER NOT NULL,
  -- The roster's last turn result: the turn-end arm the last turn resolved
  -- to (NULL when none stands) and whether the user has seen it. See
  -- turnResultDDL.
  result_end       TEXT,
  place            INTEGER NOT NULL DEFAULT 0
, commit_count INTEGER, result_read_at INTEGER, dwelt_at INTEGER, cache_lapses_at INTEGER, cache_lapse_gated_tokens INTEGER, closure_at INTEGER, closure_by TEXT, status_changed_at INTEGER, owner_lands INTEGER NOT NULL DEFAULT 0, context_from TEXT REFERENCES workspaces(id) ON DELETE SET NULL, requested_by TEXT REFERENCES workspaces(id) ON DELETE SET NULL, awaiting_correspondence TEXT REFERENCES workspaces(id) ON DELETE SET NULL, kind TEXT NOT NULL DEFAULT 'repository' CHECK (kind IN ('repository', 'thread')), last_keepalive_at INTEGER, cache_cold_turn_at INTEGER, walk_landed_at INTEGER, children_folded INTEGER NOT NULL DEFAULT 0, conversation_bound_at INTEGER, parent_updated_at INTEGER, nuke_owed_at INTEGER, keepalive_run_turn_at INTEGER, keepalive_run_beats INTEGER NOT NULL DEFAULT 0, surfaced INTEGER NOT NULL DEFAULT 0, keepalive_owed_none_at INTEGER, keepalive_owed_from INTEGER, settings_visit_at INTEGER, spawned_shim_start INTEGER, keepalive_run_uncached INTEGER NOT NULL DEFAULT 0, keepalive_run_cache_read INTEGER NOT NULL DEFAULT 0, keepalive_run_write_5m INTEGER NOT NULL DEFAULT 0, keepalive_run_write_1h INTEGER NOT NULL DEFAULT 0, keepalive_run_output INTEGER NOT NULL DEFAULT 0, keepalive_run_ended INTEGER NOT NULL DEFAULT 0, visibility TEXT NOT NULL DEFAULT 'not_visible'
  CHECK (visibility IN ('not_visible', 'unselected_visible', 'selected')), last_work_at INTEGER, viewed_status TEXT, last_interacted_at INTEGER, backlogged INTEGER NOT NULL DEFAULT 0, backlogged_at INTEGER, backlogged_with TEXT, close_requested_at INTEGER, close_requested_by TEXT, closure_how TEXT, landing_close_after TEXT, landing_cleanup_dir TEXT, landing_compact_requester INTEGER NOT NULL DEFAULT 0, landing_profile_gate INTEGER NOT NULL DEFAULT 0, merge_restore_model TEXT, tree_wrap_columns INTEGER, life INTEGER NOT NULL DEFAULT 0, parent_follows INTEGER NOT NULL DEFAULT 0, leads TEXT NOT NULL DEFAULT '' CHECK (leads IN ('', 'repository', 'subsection', 'merge_queue', 'one_shots')), worktree_owed_at INTEGER, worktree_owed_failure TEXT, lead_briefed INTEGER NOT NULL DEFAULT 0, auto_compaction_off INTEGER NOT NULL DEFAULT 0, queue_joined INTEGER NOT NULL DEFAULT 0, queue_parent_id TEXT REFERENCES workspaces(id) ON DELETE SET NULL, queue_parent_follows INTEGER NOT NULL DEFAULT 0, finish_outcome TEXT, finish_requested_outcome TEXT, finish_requested_deparent_at INTEGER, disabled_at INTEGER, queue_label TEXT, queue_label_since INTEGER, footer_panel TEXT, footer_turn TEXT);

-- index workspaces_one_current
CREATE UNIQUE INDEX workspaces_one_current ON workspaces(is_current) WHERE is_current = 1;

-- index workspaces_by_place
CREATE UNIQUE INDEX workspaces_by_place ON workspaces(place);

-- trigger workspaces_land_unplaced
CREATE TRIGGER workspaces_land_unplaced AFTER INSERT ON workspaces WHEN NEW.place = 0
BEGIN
  UPDATE workspaces SET place = (SELECT MAX(place) FROM workspaces) + 1 WHERE id = NEW.id;
END;

-- table creation_jobs
CREATE TABLE creation_jobs (
  workspace_id           TEXT PRIMARY KEY,
  source_branch          TEXT NOT NULL,
  source_dir             TEXT NOT NULL,
  target_dir             TEXT NOT NULL,
  layout_origin          TEXT NOT NULL,
  pre_deploy_hooks         TEXT NOT NULL,
  post_deploy_hooks          TEXT NOT NULL,
  base_ref               TEXT NOT NULL,
  materialized           INTEGER NOT NULL,
  one_shot               INTEGER NOT NULL,
  initial_prompt         TEXT NOT NULL,
  consented_ungated_mode TEXT NOT NULL,
  created_at             INTEGER NOT NULL
, finish_placement TEXT NOT NULL DEFAULT '');

-- table sessions
CREATE TABLE sessions (
  workspace_id       TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  -- The DAEMON-minted session identity the host stream echoes. It is not the
  -- vendor's: sessions rotate under one workspace and Emacs correlates
  -- transcripts, health probes and fault windows against this one.
  host_session_id    TEXT NOT NULL,
  vendor_session_id  TEXT NOT NULL,
  config_dir         TEXT NOT NULL,
  -- The root the USER CHOSE (SelectAccount), '' when nobody chose one and the
  -- path routing decides. Distinct from config_dir, which records where the
  -- session actually came up.
  selected_config_dir TEXT NOT NULL DEFAULT '',
  model              TEXT NOT NULL,
  permission_mode    TEXT NOT NULL,
  started_at         INTEGER NOT NULL,
  last_engagement_at INTEGER NOT NULL,
  shim_pid           INTEGER,
  -- When a keep-alive's restore last brought the session up, NULL when the
  -- bring-up that last recorded it had another cause. See
  -- sessionsKeepaliveRestoredAtDDL.
  keepalive_restored_at INTEGER,
  -- When a bring-up for work last brought the session up, NULL when the
  -- bring-up that last recorded it was not for work. See
  -- sessionsBroughtUpAtDDL.
  work_brought_up_at INTEGER,
  -- When a bring-up the user asked for that runs no turn of its own last
  -- brought the session up. See sessionsBroughtUpAtDDL.
  user_brought_up_at INTEGER,
  terminal_kind      TEXT,
  terminal_detail    TEXT,
  terminal_at        INTEGER
);

-- table leases
CREATE TABLE leases (
  id           TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL UNIQUE REFERENCES workspaces(id) ON DELETE CASCADE,
  holder       INTEGER NOT NULL,
  policy       INTEGER NOT NULL,
  acquired_at  INTEGER NOT NULL
);

-- table held_prompts
CREATE TABLE held_prompts (
  turn_id                  TEXT PRIMARY KEY,
  workspace_id             TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  said                     BLOB NOT NULL,
  origin                   TEXT NOT NULL,
  target                   TEXT,
  hold_kind                INTEGER,
  hold_schedule_id         TEXT,
  classification_arm       INTEGER,
  classification_reason    TEXT,
  classification_command   INTEGER,
  classification_at        INTEGER,
  -- RETIRED: held prompts no longer carry an acceptance. Every write stores 0
  -- and nothing reads it; it stays only so the build before this one keeps
  -- working across a hand-over, and a later breaking step drops it.
  accepted                 INTEGER NOT NULL,
  tombstone_kind           TEXT,
  tombstone_at             INTEGER,
  queued_at                INTEGER NOT NULL,
  delivery                 INTEGER NOT NULL DEFAULT 0,
  act_kind                 TEXT,
  act_value                TEXT,
  coalesced                INTEGER NOT NULL DEFAULT 0
, sent_by TEXT, thread_parent BLOB, classification_turn TEXT, sent_now_at INTEGER, sent_now_waits_for TEXT, gate_pass_spent INTEGER NOT NULL DEFAULT 0);

-- index held_prompts_by_workspace
CREATE INDEX held_prompts_by_workspace ON held_prompts(workspace_id);

-- table turns
CREATE TABLE turns (
  id             TEXT PRIMARY KEY,
  workspace_id   TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  text           TEXT NOT NULL,
  origin         TEXT NOT NULL,
  address        TEXT,
  displaced      INTEGER NOT NULL,
  started_at     INTEGER NOT NULL,
  closed_at      INTEGER,
  close_kind     INTEGER
, sent_by TEXT, thread_question TEXT, thread_parent BLOB);

-- index turns_by_workspace
CREATE INDEX turns_by_workspace ON turns(workspace_id);

-- table ported_prompts
CREATE TABLE ported_prompts (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  turn_id      TEXT NOT NULL,
  ordinal      INTEGER NOT NULL,
  text         TEXT NOT NULL,
  origin       TEXT NOT NULL,
  started_at   INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, turn_id)
);

-- index ported_prompts_by_workspace
CREATE INDEX ported_prompts_by_workspace ON ported_prompts(workspace_id, ordinal);

-- table pending_forks
CREATE TABLE pending_forks (
  workspace_id        TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  parent_workspace_id TEXT NOT NULL
, parent_vendor_session_id TEXT, parent_dir TEXT, parent_account_root TEXT);

-- table idempotency_keys
CREATE TABLE idempotency_keys (
  workspace_id    TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  idempotency_key TEXT NOT NULL,
  turn_id         TEXT NOT NULL,
  claimed_at      INTEGER NOT NULL,
  -- When the prompt queue ACCEPTED the bound turn's submission (delivered it
  -- or durably held it); NULL while it has not. Only an accepted claim refuses
  -- a retry as a duplicate. See acceptedAtDDL and ClaimIdempotencyKey.
  accepted_at     INTEGER,
  PRIMARY KEY (workspace_id, idempotency_key)
);

-- table merge_ledger
CREATE TABLE merge_ledger (
  lease_id     TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  opened_at    INTEGER NOT NULL
);

-- index merge_ledger_by_workspace
CREATE INDEX merge_ledger_by_workspace ON merge_ledger(workspace_id);

-- table merge_tab_intervals
CREATE TABLE merge_tab_intervals (
  lease_id   TEXT NOT NULL REFERENCES merge_ledger(lease_id) ON DELETE CASCADE,
  round      INTEGER NOT NULL,
  kind       TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  ended_at   INTEGER,
  outcome    TEXT NOT NULL, held_since INTEGER,
  PRIMARY KEY (lease_id, round, kind)
);

-- table faults
CREATE TABLE faults (
  id           TEXT PRIMARY KEY,
  workspace_id TEXT REFERENCES workspaces(id) ON DELETE CASCADE,
  kind         TEXT NOT NULL,
  detail       TEXT NOT NULL,
  evidence     TEXT NOT NULL,
  opened_at    INTEGER NOT NULL,
  resolved_at  INTEGER
);

-- table merge_queue_repos
CREATE TABLE merge_queue_repos (
  repo_key TEXT PRIMARY KEY,
  paused   INTEGER NOT NULL
, deploy_held_at INTEGER, deploy_skipped INTEGER NOT NULL DEFAULT 0, paused_at INTEGER, paused_by TEXT, paused_by_name TEXT, paused_hard INTEGER NOT NULL DEFAULT 0, drain_owed INTEGER NOT NULL DEFAULT 0, paused_by_workspace TEXT, mediation_owed_at INTEGER, mediation_prompted_at INTEGER, mediation_version TEXT NOT NULL DEFAULT '', mediation_turn TEXT NOT NULL DEFAULT '', mediation_chain_started_at INTEGER, mediation_chain_redeploys INTEGER NOT NULL DEFAULT 0, paused_to_land INTEGER NOT NULL DEFAULT 0, paused_cause TEXT, mediation_dispatched INTEGER NOT NULL DEFAULT 0, mediation_dispatched_at INTEGER, checked_through INTEGER, mediation_window TEXT NOT NULL DEFAULT '', mediation_window_start INTEGER, mediation_resumed_owed_at INTEGER, mediation_escalation_brief TEXT NOT NULL DEFAULT '', mediation_deploy_ending TEXT NOT NULL DEFAULT '', mediation_fixer_turn TEXT NOT NULL DEFAULT '', mediation_fixer_brief TEXT NOT NULL DEFAULT '', mediation_fixer_origin INTEGER NOT NULL DEFAULT 0, mediation_escalation_told INTEGER NOT NULL DEFAULT 0, mediation_landing_started_at INTEGER, enqueue_compaction_off INTEGER NOT NULL DEFAULT 0, enqueue_model_switch_off INTEGER NOT NULL DEFAULT 0);

-- table merge_queue
CREATE TABLE merge_queue (
  repo_key         TEXT NOT NULL,
  workspace_id     TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  seq              INTEGER NOT NULL,
  state            INTEGER NOT NULL,
  enqueued_at      INTEGER NOT NULL,
  source_kind      INTEGER NOT NULL DEFAULT 0,
  source_keep_open INTEGER NOT NULL DEFAULT 0,
  source_workspace TEXT,
  source_branch    TEXT, ledger_id TEXT, source_front INTEGER NOT NULL DEFAULT 0, source_version_part INTEGER, source_changelog_line TEXT, source_behind TEXT, slot INTEGER NOT NULL DEFAULT 0, slot_since INTEGER NOT NULL DEFAULT 0, aside INTEGER NOT NULL DEFAULT 0, waits_on TEXT, waits_on_name TEXT, waits_on_left TEXT, return_rank INTEGER NOT NULL DEFAULT 0, cold_gated INTEGER NOT NULL DEFAULT 0, resolved_tip TEXT, resolved_branch_head TEXT, resolved_turn TEXT, clock_phase INTEGER NOT NULL DEFAULT 0, clock_since INTEGER NOT NULL DEFAULT 0, clock_waited INTEGER NOT NULL DEFAULT 0, clock_held INTEGER NOT NULL DEFAULT 0, source_profile_gate INTEGER NOT NULL DEFAULT 0, resolved_already_landed TEXT, resolved_dropped_commits TEXT,
  PRIMARY KEY (repo_key, workspace_id)
);

-- index merge_queue_seq
CREATE UNIQUE INDEX merge_queue_seq ON merge_queue(repo_key, seq);

-- table drain_schedule
CREATE TABLE drain_schedule (
  id       INTEGER PRIMARY KEY CHECK (id = 1),
  reason   TEXT NOT NULL,
  deadline INTEGER NOT NULL,
  set_at   INTEGER NOT NULL
);

-- table feed_text_scale
CREATE TABLE feed_text_scale (
  id    INTEGER PRIMARY KEY CHECK (id = 1),
  scale REAL NOT NULL
);

-- table durable_feed_rows
CREATE TABLE durable_feed_rows (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  row_id       TEXT NOT NULL,
  plane        INTEGER NOT NULL,
  order_key    TEXT NOT NULL,
  row          BLOB NOT NULL,
  PRIMARY KEY (workspace_id, row_id)
);

-- table rolled_back_turns
CREATE TABLE rolled_back_turns (
  workspace_id   TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  turn_id        TEXT NOT NULL,
  rolled_back_at INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, turn_id)
);

-- table news_digest
CREATE TABLE news_digest (
  id               INTEGER PRIMARY KEY CHECK (id = 1),
  last_run_end     INTEGER NOT NULL,
  baseline         INTEGER,
  latest_digest_id TEXT,
  standing         BLOB
, latest_overlay BLOB, latest_made_at INTEGER, history_since INTEGER);

-- table news_digest_sources
CREATE TABLE news_digest_sources (
  source_key TEXT PRIMARY KEY,
  snapshot   TEXT NOT NULL
);

-- table editor_instance
CREATE TABLE editor_instance (
  id      INTEGER PRIMARY KEY CHECK (id = 1),
  value   TEXT NOT NULL,
  seen_at INTEGER NOT NULL
);

-- table zettel_session
CREATE TABLE zettel_session (
  id             INTEGER PRIMARY KEY CHECK (id = 1),
  started_at     INTEGER NOT NULL,
  began          TEXT NOT NULL CHECK (began IN ('login', 'editor_start'))
);

-- table news_digest_items
CREATE TABLE news_digest_items (
  run_end  INTEGER NOT NULL,
  position INTEGER NOT NULL,
  item     BLOB NOT NULL,
  risk     TEXT,
  PRIMARY KEY (run_end, position)
);

-- table sidebar_view
CREATE TABLE sidebar_view (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  merged_folded INTEGER NOT NULL,
  open_folded INTEGER NOT NULL DEFAULT 0, merge_queue_folded INTEGER NOT NULL DEFAULT 0, merge_queue_lines INTEGER, merged_lines INTEGER, backlog_section_folded INTEGER NOT NULL DEFAULT 0, backlog_section_lines INTEGER, keys_narrowed_to TEXT, shown_section TEXT NOT NULL DEFAULT 'open' CHECK (shown_section IN ('open', 'recently_merged', 'backlog')));

-- table account_usage
CREATE TABLE account_usage (
  config_dir    TEXT PRIMARY KEY,
  observed_at   INTEGER NOT NULL,
  weekly_utilization   REAL,
  weekly_resets_at_s   INTEGER,
  weekly_verdict       TEXT,
  overage_utilization  REAL,
  overage_resets_at_s  INTEGER,
  overage_verdict      TEXT,
  weekly_opus_utilization REAL,
  weekly_opus_resets_at_s INTEGER,
  weekly_opus_verdict TEXT,
  weekly_sonnet_utilization REAL,
  weekly_sonnet_resets_at_s INTEGER,
  weekly_sonnet_verdict TEXT,
  weekly_verdict_resets_at_s INTEGER,
  weekly_opus_verdict_resets_at_s INTEGER,
  weekly_sonnet_verdict_resets_at_s INTEGER,
  overage_verdict_resets_at_s INTEGER,
  monthly_spent_minor INTEGER,
  monthly_limit_minor INTEGER,
  monthly_currency TEXT
);

-- table reveal_gaps
CREATE TABLE reveal_gaps (
  model    TEXT NOT NULL,
  kind     TEXT NOT NULL,
  position INTEGER NOT NULL,
  gap_ms   INTEGER NOT NULL,
  PRIMARY KEY (model, kind, position)
);

-- table merge_progress
CREATE TABLE merge_progress (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  lease_id     TEXT NOT NULL,
  updated_at   INTEGER NOT NULL,
  document     TEXT NOT NULL
);

-- table reveal_burst_gaps
CREATE TABLE reveal_burst_gaps (
  model    TEXT NOT NULL,
  kind     TEXT NOT NULL,
  position INTEGER NOT NULL,
  gap_ms   INTEGER NOT NULL,
  PRIMARY KEY (model, kind, position)
);

-- table reveal_block_speeds
CREATE TABLE reveal_block_speeds (
  model            TEXT NOT NULL,
  kind             TEXT NOT NULL,
  position         INTEGER NOT NULL,
  chars_per_second REAL NOT NULL,
  PRIMARY KEY (model, kind, position)
);

-- table merge_rollout_hold
CREATE TABLE merge_rollout_hold (
  id      INTEGER PRIMARY KEY CHECK (id = 1),
  held_at INTEGER NOT NULL
);

-- table owed_resumptions
CREATE TABLE owed_resumptions (
  turn_id        TEXT PRIMARY KEY,
  workspace_id   TEXT NOT NULL,
  interrupted_at INTEGER NOT NULL
);

-- index owed_resumptions_by_workspace
CREATE INDEX owed_resumptions_by_workspace ON owed_resumptions (workspace_id);

-- table signed_in_turns
CREATE TABLE signed_in_turns (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  turn_id      TEXT NOT NULL,
  signed_in_at INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, turn_id)
);

-- table merge_queue_subscriptions
CREATE TABLE merge_queue_subscriptions (
  subscriber    TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  repo_key      TEXT NOT NULL,
  detail        INTEGER NOT NULL,
  subscribed_at INTEGER NOT NULL,
  PRIMARY KEY (subscriber, repo_key)
);

-- table workspace_summaries
CREATE TABLE workspace_summaries (
  workspace_id    TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  title           TEXT NOT NULL
, long_summary TEXT CHECK (long_summary IS NULL OR long_summary <> ''));

-- table cold_read_payments
CREATE TABLE cold_read_payments (
  workspace_id       TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  vendor_session_id  TEXT NOT NULL,
  last_request_at_ms INTEGER NOT NULL,
  model              TEXT NOT NULL,
  paid_at            INTEGER NOT NULL
);

-- index repositories_by_place
CREATE UNIQUE INDEX repositories_by_place ON repositories(place);

-- trigger repositories_land_unplaced
CREATE TRIGGER repositories_land_unplaced AFTER INSERT ON repositories WHEN NEW.place = 0
BEGIN
  UPDATE repositories SET place = (SELECT MAX(place) FROM repositories) + 1 WHERE id = NEW.id;
END;

-- table workspace_subscriptions
CREATE TABLE workspace_subscriptions (
  subscriber    TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  followed      TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  events        INTEGER NOT NULL,
  subscribed_at INTEGER NOT NULL,
  PRIMARY KEY (subscriber, followed)
);

-- index workspace_subscriptions_followed
CREATE INDEX workspace_subscriptions_followed ON workspace_subscriptions(followed);

-- table merge_queue_untold_notices
CREATE TABLE merge_queue_untold_notices (
  subscriber TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  repo_key   TEXT NOT NULL,
  turn_id    TEXT NOT NULL,
  sentences  TEXT NOT NULL,
  PRIMARY KEY (subscriber, repo_key)
);

-- table workspace_untold_notices
CREATE TABLE workspace_untold_notices (
  subscriber TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  followed   TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  turn_id    TEXT NOT NULL,
  sentences  TEXT NOT NULL,
  PRIMARY KEY (subscriber, followed)
);

-- index merge_queue_by_workspace
CREATE INDEX merge_queue_by_workspace ON merge_queue(workspace_id);

-- trigger workspaces_thread_lives_in_the_zettel_home_insert
CREATE TRIGGER workspaces_thread_lives_in_the_zettel_home_insert
BEFORE INSERT ON workspaces
WHEN (NEW.kind = 'thread') != (COALESCE((SELECT kind FROM repositories WHERE id = NEW.repo_id), 'git') = 'zettel')
BEGIN
  SELECT RAISE(ABORT, 'wsm: a thread lives in the zettel home, and nothing else does');
END;

-- trigger workspaces_thread_lives_in_the_zettel_home_update
CREATE TRIGGER workspaces_thread_lives_in_the_zettel_home_update
BEFORE UPDATE OF kind, repo_id ON workspaces
WHEN (NEW.kind = 'thread') != (COALESCE((SELECT kind FROM repositories WHERE id = NEW.repo_id), 'git') = 'zettel')
BEGIN
  SELECT RAISE(ABORT, 'wsm: a thread lives in the zettel home, and nothing else does');
END;

-- table reconnected_turns
CREATE TABLE reconnected_turns (
  workspace_id    TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  turn_id         TEXT NOT NULL,
  reconnected_at  INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, turn_id)
);

-- table account_default_models
CREATE TABLE account_default_models (
  config_dir TEXT PRIMARY KEY,
  model      TEXT NOT NULL
);

-- table workspace_links
CREATE TABLE workspace_links (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  url          TEXT NOT NULL,
  label        TEXT NOT NULL,
  set_seq      INTEGER NOT NULL,
  shown        INTEGER NOT NULL, owned INTEGER NOT NULL DEFAULT 0, pr_owner TEXT, pr_repo TEXT, pr_number INTEGER, announces TEXT,
  PRIMARY KEY (workspace_id, url)
);

-- table queued_creates
CREATE TABLE queued_creates (
  request_key TEXT PRIMARY KEY,
  create_id   TEXT NOT NULL UNIQUE,
  spec        TEXT NOT NULL,
  op_ids      TEXT NOT NULL,
  queued_at   INTEGER NOT NULL
);

-- table workspace_book
CREATE TABLE workspace_book (
  workspace_id  TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  book_agent_id TEXT NOT NULL
);

-- table cold_gate
CREATE TABLE cold_gate (
  workspace_id      TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  vendor_session_id TEXT NOT NULL,
  cold              BLOB NOT NULL,
  config_dir        TEXT NOT NULL
);

-- table workspace_selections
CREATE TABLE workspace_selections (
  workspace_id    TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  model           TEXT,
  permission_mode TEXT,
  effort          INTEGER
);

-- table account_model_catalogs
CREATE TABLE account_model_catalogs (
  config_dir TEXT PRIMARY KEY,
  catalog    BLOB NOT NULL
);

-- table workspace_slack_origins
CREATE TABLE workspace_slack_origins (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  thread_url   TEXT NOT NULL
);

-- table workspace_remote_control
CREATE TABLE workspace_remote_control (
  workspace_id      TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  enabled           INTEGER,
  bridge_session_id TEXT
);

-- table pull_request_subscriptions
CREATE TABLE pull_request_subscriptions (
  subscriber        TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  owner             TEXT NOT NULL,
  repo              TEXT NOT NULL,
  number            INTEGER NOT NULL,
  events            INTEGER NOT NULL,
  origin            TEXT NOT NULL,
  subscribed_at     INTEGER NOT NULL,
  told              TEXT NOT NULL,
  ended             TEXT,
  ended_merge_sha   TEXT,
  last_read         INTEGER,
  failing_since     INTEGER,
  failure_kind      TEXT,
  failure_detail    TEXT,
  failure_resets_at INTEGER,
  PRIMARY KEY (subscriber, owner, repo, number)
);

-- table pull_request_untold_notices
CREATE TABLE pull_request_untold_notices (
  subscriber   TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  pull_request TEXT NOT NULL,
  turn_id      TEXT NOT NULL,
  sentences    TEXT NOT NULL,
  pending      TEXT NOT NULL DEFAULT '[]',
  status       TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (subscriber, pull_request)
);

-- table main_sync_notices
CREATE TABLE main_sync_notices (
  repo_id      TEXT PRIMARY KEY REFERENCES repositories(id) ON DELETE CASCADE,
  upstream_sha TEXT NOT NULL,
  cause        TEXT NOT NULL,
  told_at      INTEGER NOT NULL
);

-- table persistent_wifi_lid_dim
CREATE TABLE persistent_wifi_lid_dim (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  restore_level REAL NOT NULL
);

-- table workspace_originators
CREATE TABLE workspace_originators (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  originator   TEXT NOT NULL
);

-- table merge_finish_progress
CREATE TABLE merge_finish_progress (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  hook_index   INTEGER NOT NULL,
  turn         TEXT NOT NULL
);

-- table github_merge_queue_subscriptions
CREATE TABLE github_merge_queue_subscriptions (
  subscriber        TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  owner             TEXT NOT NULL,
  repo              TEXT NOT NULL,
  branch            TEXT NOT NULL,
  subscribed_at     INTEGER NOT NULL,
  told              TEXT NOT NULL,
  last_read         INTEGER,
  failing_since     INTEGER,
  failure_kind      TEXT,
  failure_detail    TEXT,
  failure_resets_at INTEGER,
  PRIMARY KEY (subscriber, owner, repo, branch)
);

-- table github_merge_queue_untold_notices
CREATE TABLE github_merge_queue_untold_notices (
  subscriber   TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  merge_queue  TEXT NOT NULL,
  turn_id      TEXT NOT NULL,
  sentences    TEXT NOT NULL,
  pending      TEXT NOT NULL DEFAULT '[]',
  status       TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (subscriber, merge_queue)
);

-- table workspace_context_usage
CREATE TABLE workspace_context_usage (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  usage        BLOB,
  cut          INTEGER NOT NULL CHECK (cut IN (0, 1)), banked_tokens INTEGER NOT NULL DEFAULT 0 CHECK (banked_tokens >= 0),
  CHECK ((usage IS NULL) = (cut = 1))
);

-- index pull_request_subscriptions_one_owner
CREATE UNIQUE INDEX pull_request_subscriptions_one_owner ON pull_request_subscriptions(owner, repo, number) WHERE origin = 'owned_link';

-- table queue_bypass_holders
CREATE TABLE queue_bypass_holders (
  repo_id      TEXT PRIMARY KEY REFERENCES repositories(id) ON DELETE CASCADE,
  workspace_id TEXT NOT NULL UNIQUE REFERENCES workspaces(id) ON DELETE CASCADE,
  held_since   INTEGER NOT NULL
, lifted_remote_control INTEGER NOT NULL DEFAULT 0);

-- table workspace_parked_conversations
CREATE TABLE workspace_parked_conversations (
  workspace_id      TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  vendor_session_id TEXT NOT NULL
, clock_at INTEGER, cold INTEGER NOT NULL DEFAULT 0);

-- table intake_workspaces
CREATE TABLE intake_workspaces (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  marked_at    INTEGER NOT NULL
);

-- table workspace_page_residency
CREATE TABLE workspace_page_residency (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  loaded       INTEGER NOT NULL CHECK (loaded IN (0, 1)),
  reported_at  INTEGER NOT NULL
);

-- table turn_successions
CREATE TABLE turn_successions (
  turn_id      TEXT NOT NULL,
  kind         TEXT NOT NULL CHECK (kind IN ('folded', 'reheld', 'resubmitted', 'resumed')),
  successor_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  at           INTEGER NOT NULL,
  PRIMARY KEY (turn_id, kind)
);

-- table gathers
CREATE TABLE gathers (
  id              TEXT PRIMARY KEY,
  caller_id       TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  caller_name     TEXT NOT NULL,
  caller_dir      TEXT NOT NULL,
  idempotency_key TEXT NOT NULL UNIQUE,
  prompt_text     TEXT NOT NULL,
  created_at      INTEGER NOT NULL,
  deadline_at     INTEGER NOT NULL,
  first_told_at   INTEGER,
  first_trigger   TEXT CHECK (first_trigger IN ('all_resolved', 'timed_out')),
  CHECK ((first_told_at IS NULL) = (first_trigger IS NULL))
);

-- table gather_targets
CREATE TABLE gather_targets (
  gather_id    TEXT NOT NULL REFERENCES gathers(id) ON DELETE CASCADE,
  position     INTEGER NOT NULL,
  workspace_id TEXT NOT NULL,
  name         TEXT NOT NULL,
  dir          TEXT NOT NULL,
  turn_id      TEXT NOT NULL,
  resolved_at  INTEGER,
  resolution   TEXT CHECK (resolution IN ('answered', 'closed')),
  answer_text  TEXT,
  told_at      INTEGER,
  PRIMARY KEY (gather_id, workspace_id),
  CHECK ((resolved_at IS NULL) = (resolution IS NULL)),
  CHECK ((resolution = 'answered') = (answer_text IS NOT NULL)),
  CHECK (told_at IS NULL OR resolved_at IS NOT NULL)
);

-- index gather_targets_outstanding
CREATE INDEX gather_targets_outstanding ON gather_targets(workspace_id) WHERE resolved_at IS NULL;

-- table owed_start_work
CREATE TABLE owed_start_work (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  compact      INTEGER NOT NULL DEFAULT 0,
  summary_of   TEXT,
  CHECK ((compact = 1) <> (summary_of IS NOT NULL))
);

-- table owed_context_summaries
CREATE TABLE owed_context_summaries (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  summary      TEXT NOT NULL
);

-- table repository_blocks
CREATE TABLE repository_blocks (
  parent_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  repo_id   TEXT NOT NULL REFERENCES repositories(id) ON DELETE CASCADE,
  place     INTEGER NOT NULL CHECK (place >= 1),
  PRIMARY KEY (parent_id, repo_id),
  UNIQUE (parent_id, place)
);

-- trigger repository_blocks_other_repository
CREATE TRIGGER repository_blocks_other_repository BEFORE INSERT ON repository_blocks
WHEN NEW.repo_id IS (SELECT repo_id FROM workspaces WHERE id = NEW.parent_id)
BEGIN
  SELECT RAISE(ABORT, 'wsm: a repository block is of another repository than its parent''s');
END;

-- table off_queue_merges
CREATE TABLE off_queue_merges (
  workspace_id               TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  cause                      TEXT NOT NULL,
  left_at                    INTEGER NOT NULL,
  enqueued_at                INTEGER NOT NULL,
  source_kind                INTEGER NOT NULL,
  source_keep_open           INTEGER NOT NULL,
  source_workspace           TEXT,
  source_branch              TEXT,
  source_version_part        INTEGER,
  source_changelog_line      TEXT,
  source_profile_gate INTEGER NOT NULL DEFAULT 0);

-- index merge_queue_one_slot_holder
CREATE UNIQUE INDEX merge_queue_one_slot_holder ON merge_queue (repo_key, slot) WHERE slot IN (2, 4);

-- trigger merge_queue_mediation_chained_on_insert
CREATE TRIGGER merge_queue_mediation_chained_on_insert AFTER INSERT ON merge_queue_repos
WHEN NEW.mediation_owed_at IS NOT NULL AND NEW.mediation_chain_started_at IS NULL
BEGIN
  UPDATE merge_queue_repos SET mediation_chain_started_at = NEW.mediation_owed_at WHERE repo_key = NEW.repo_key;
END;

-- trigger merge_queue_mediation_chained_on_update
CREATE TRIGGER merge_queue_mediation_chained_on_update AFTER UPDATE OF mediation_owed_at ON merge_queue_repos
WHEN NEW.mediation_owed_at IS NOT NULL AND NEW.mediation_chain_started_at IS NULL
BEGIN
  UPDATE merge_queue_repos SET mediation_chain_started_at = NEW.mediation_owed_at WHERE repo_key = NEW.repo_key;
END;

-- table pull_references
CREATE TABLE pull_references (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  owner        TEXT NOT NULL CHECK (owner <> ''),
  repo         TEXT NOT NULL CHECK (repo <> ''),
  number       TEXT NOT NULL CHECK (number GLOB '[1-9]*' AND number NOT GLOB '*[^0-9]*'),
  learned_at   INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, owner, repo, number)
);

-- table deploy_remediation_finishes
CREATE TABLE deploy_remediation_finishes (
  workspace_id   TEXT PRIMARY KEY,
  repo_key       TEXT NOT NULL,
  step           TEXT NOT NULL,
  step_at        INTEGER NOT NULL,
  gate_rounds    INTEGER NOT NULL DEFAULT 0,
  version_part   TEXT NOT NULL DEFAULT '',
  changelog_line TEXT NOT NULL DEFAULT '',
  started_at     INTEGER NOT NULL,
  landed_head    TEXT NOT NULL DEFAULT '',
  landed_paths   TEXT NOT NULL DEFAULT ''
, gated_head TEXT NOT NULL DEFAULT '', serves_escalation INTEGER NOT NULL DEFAULT 0, covered INTEGER NOT NULL DEFAULT 0, sent_back_turn TEXT, sent_back_brief TEXT, sent_back_origin INTEGER, landing_started_at INTEGER NOT NULL DEFAULT 0);

-- table fork_lineage
CREATE TABLE "fork_lineage" (
  workspace_id             TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  vendor_session_id        TEXT NOT NULL,
  parent_workspace_id      TEXT NOT NULL,
  parent_vendor_session_id TEXT,
  parent_book              TEXT NOT NULL,
  through_ms               INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, vendor_session_id)
);

-- table fork_uninherited_turns
CREATE TABLE "fork_uninherited_turns" (
  workspace_id      TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  vendor_session_id TEXT NOT NULL,
  turn_id           TEXT NOT NULL,
  PRIMARY KEY (workspace_id, vendor_session_id, turn_id)
);

-- table owed_placement_notes
CREATE TABLE owed_placement_notes (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  owed_at      INTEGER NOT NULL
);

-- table undeployed_landings
CREATE TABLE undeployed_landings (
  merge_workspace TEXT PRIMARY KEY,
  merge_name      TEXT NOT NULL,
  landed_at       INTEGER NOT NULL,
  covered         INTEGER NOT NULL DEFAULT 0
);

-- table owed_response_revisions
CREATE TABLE owed_response_revisions (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  unit         TEXT NOT NULL,
  original     TEXT NOT NULL,
  revised      TEXT NOT NULL,
  owed_at      INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, unit)
);

-- table owed_renames
CREATE TABLE owed_renames (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  name         TEXT NOT NULL
);

-- table composer_mentions
CREATE TABLE composer_mentions (
  workspace_id    TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  kind            TEXT NOT NULL CHECK (kind IN ('command', 'workspace')),
  name            TEXT NOT NULL CHECK (name <> ''),
  mentioned_at_ms INTEGER NOT NULL CHECK (mentioned_at_ms > 0),
  PRIMARY KEY (workspace_id, kind, name)
);

-- table intake_cards
CREATE TABLE intake_cards (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  asker_id     TEXT NOT NULL,
  row_value    TEXT NOT NULL
);

-- index intake_cards_by_card
CREATE INDEX intake_cards_by_card ON intake_cards(asker_id, row_value);

-- table deploy_mediator_problems
CREATE TABLE deploy_mediator_problems (
  repo_key   TEXT NOT NULL CHECK (repo_key <> ''),
  operation  TEXT NOT NULL CHECK (operation <> ''),
  message    TEXT NOT NULL,
  opened_at  INTEGER NOT NULL CHECK (opened_at > 0),
  fixed_at   INTEGER,
  findings   TEXT NOT NULL DEFAULT '',
  fixes      INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo_key, operation, message)
);

-- table deploy_ignored_records
CREATE TABLE deploy_ignored_records (
  operation        TEXT NOT NULL CHECK (operation <> ''),
  message_contains TEXT NOT NULL DEFAULT '',
  why              TEXT NOT NULL CHECK (why <> ''),
  added_at         INTEGER NOT NULL CHECK (added_at > 0),
  PRIMARY KEY (operation, message_contains)
);
INSERT INTO "deploy_ignored_records" ("operation", "message_contains", "why", "added_at") VALUES ('zettel.elisp-spell-no-reply-ws-s-buffer-s-word-s-process-s-pid-s-cause-s-outcome-reset', '', 'a one-off user-driven error: the spell checker gave no reply for a word', 1795132800000000000);
INSERT INTO "deploy_ignored_records" ("operation", "message_contains", "why", "added_at") VALUES ('daemon.ghclient.post', 'Parent comment not found', 'GitHub''s own 404 for a comment whose parent is gone; it passes on its own', 1795132800000000000);
INSERT INTO "deploy_ignored_records" ("operation", "message_contains", "why", "added_at") VALUES ('shim.engine.session', 'the vendor query could not be started', 'the vendor or the network: every failure of the vendor query is one or the other', 1795132800000000000);
INSERT INTO "deploy_ignored_records" ("operation", "message_contains", "why", "added_at") VALUES ('shim.engine.session', 'the vendor query is gone', 'the vendor or the network: every failure of the vendor query is one or the other', 1795132800000000000);

-- trigger merge_tab_intervals_settled_unheld_insert
CREATE TRIGGER merge_tab_intervals_settled_unheld_insert BEFORE INSERT ON merge_tab_intervals
WHEN NEW.ended_at IS NOT NULL AND NEW.held_since IS NOT NULL
BEGIN SELECT RAISE(ABORT, 'merge_tab_intervals: a settled round is never held'); END;

-- trigger merge_tab_intervals_settled_unheld_update
CREATE TRIGGER merge_tab_intervals_settled_unheld_update BEFORE UPDATE OF ended_at, held_since ON merge_tab_intervals
WHEN NEW.ended_at IS NOT NULL AND NEW.held_since IS NOT NULL
BEGIN SELECT RAISE(ABORT, 'merge_tab_intervals: a settled round is never held'); END;

-- table pull_request_states
CREATE TABLE pull_request_states (
  owner   TEXT NOT NULL,
  repo    TEXT NOT NULL,
  number  INTEGER NOT NULL,
  state   TEXT NOT NULL CHECK (state IN ('draft', 'open', 'merged', 'closed')),
  read_at INTEGER NOT NULL,
  PRIMARY KEY (owner, repo, number)
);

-- table merge_landings
CREATE TABLE merge_landings (
  repo_key       TEXT NOT NULL,
  head           TEXT NOT NULL,
  path           TEXT NOT NULL,
  branch         TEXT NOT NULL,
  workspace_id   TEXT NOT NULL DEFAULT '',
  workspace_name TEXT NOT NULL DEFAULT '',
  landed_at      INTEGER NOT NULL, duration INTEGER, version TEXT, judged_at INTEGER,
  PRIMARY KEY (repo_key, head)
);

-- index merge_landings_by_time
CREATE INDEX merge_landings_by_time ON merge_landings(repo_key, landed_at);

-- table merge_landings_recording
CREATE TABLE merge_landings_recording (
  id       INTEGER PRIMARY KEY CHECK (id = 1),
  began_at INTEGER NOT NULL
);
INSERT INTO "merge_landings_recording" ("id", "began_at") VALUES (1, CAST((julianday('now') - 2440587.5) * 86400000000000 AS INTEGER));

-- table github_workflow_run_subscriptions
CREATE TABLE github_workflow_run_subscriptions (
  subscriber        TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  owner             TEXT NOT NULL,
  repo              TEXT NOT NULL,
  run_id            INTEGER NOT NULL,
  subscribed_at     INTEGER NOT NULL,
  last_read         INTEGER,
  failing_since     INTEGER,
  failure_kind      TEXT,
  failure_detail    TEXT,
  failure_resets_at INTEGER,
  PRIMARY KEY (subscriber, owner, repo, run_id)
);

-- table github_workflow_run_untold_notices
CREATE TABLE github_workflow_run_untold_notices (
  subscriber    TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  workflow_run  TEXT NOT NULL,
  turn_id       TEXT NOT NULL,
  sentences     TEXT NOT NULL,
  pending       TEXT NOT NULL DEFAULT '[]',
  status        TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (subscriber, workflow_run)
);

-- table workspace_vendor_titles
CREATE TABLE workspace_vendor_titles (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  title        TEXT NOT NULL
);

-- table user_attention
CREATE TABLE user_attention (
  kind   TEXT NOT NULL CHECK (kind IN ('prompt', 'opened_repository', 'opened_subsection', 'opened_children')),
  target TEXT NOT NULL,
  at     INTEGER NOT NULL,
  PRIMARY KEY (kind, target)
);

-- table arrival_waits
CREATE TABLE arrival_waits (
  turn_id      TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  said         BLOB NOT NULL,
  origin       TEXT NOT NULL,
  sent_by      TEXT,
  queued_at    INTEGER NOT NULL,
  reason       INTEGER NOT NULL,
  why          TEXT NOT NULL
, gate_pass_spent INTEGER NOT NULL DEFAULT 0);

-- index arrival_waits_by_workspace
CREATE INDEX arrival_waits_by_workspace ON arrival_waits(workspace_id);

-- table workspace_test_cases
CREATE TABLE workspace_test_cases (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  case_key     TEXT NOT NULL,
  selection    BLOB NOT NULL,
  recorded_at  INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, case_key)
);

-- table log_site_deploys
CREATE TABLE log_site_deploys (
  started_at INTEGER PRIMARY KEY CHECK (started_at >= 0)
);
INSERT INTO "log_site_deploys" ("started_at") VALUES (0);

-- table log_site_tally
CREATE TABLE log_site_tally (
  deploy_at        INTEGER NOT NULL,
  site             TEXT NOT NULL CHECK (length(site) = 12),
  level            TEXT NOT NULL CHECK (level IN ('debug', 'info', 'warn', 'error')),
  hour             INTEGER NOT NULL,
  runtime          TEXT NOT NULL CHECK (runtime <> ''),
  template         TEXT NOT NULL CHECK (template <> ''),
  operation        TEXT NOT NULL,
  count            INTEGER NOT NULL CHECK (count > 0),
  first_seen       INTEGER NOT NULL,
  last_seen        INTEGER NOT NULL,
  sample_message   TEXT NOT NULL,
  sample_workspace TEXT NOT NULL,
  sample_context   TEXT NOT NULL,
  PRIMARY KEY (deploy_at, site, level, hour)
);

-- index log_site_tally_by_hour
CREATE INDEX log_site_tally_by_hour ON log_site_tally(hour);

-- table log_site_cursors
CREATE TABLE log_site_cursors (
  file       TEXT PRIMARY KEY CHECK (file <> ''),
  path       TEXT NOT NULL,
  offset     INTEGER NOT NULL CHECK (offset >= 0),
  updated_at INTEGER NOT NULL
);

-- table projected_cold_gate
CREATE TABLE projected_cold_gate (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  due_at       INTEGER NOT NULL,
  cold         BLOB NOT NULL
);

-- table slack_thread_subscriptions
CREATE TABLE slack_thread_subscriptions (
  subscriber      TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  channel         TEXT NOT NULL,
  thread_ts       TEXT NOT NULL,
  thread_url      TEXT NOT NULL,
  mode            TEXT NOT NULL,
  origin          TEXT NOT NULL,
  subscribed_at   INTEGER NOT NULL,
  cursor_seq      INTEGER NOT NULL,
  posts_made      INTEGER NOT NULL DEFAULT 0,
  failing_since   INTEGER,
  failure_detail  TEXT,
  untold_turn     TEXT NOT NULL DEFAULT '',
  untold_messages TEXT NOT NULL DEFAULT '[]', source TEXT NOT NULL DEFAULT 'echo_pipe', cursor_ts TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (subscriber, channel, thread_ts)
);

-- table slack_thread_pending
CREATE TABLE slack_thread_pending (
  subscriber  TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  channel     TEXT NOT NULL,
  thread_ts   TEXT NOT NULL,
  ts          TEXT NOT NULL,
  author      TEXT NOT NULL,
  text        TEXT NOT NULL,
  urgent      INTEGER NOT NULL,
  received_at INTEGER NOT NULL,
  PRIMARY KEY (subscriber, channel, thread_ts, ts)
);

-- table slack_thread_posts
CREATE TABLE slack_thread_posts (
  subscriber TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  channel    TEXT NOT NULL,
  thread_ts  TEXT NOT NULL,
  nonce      TEXT NOT NULL,
  reserved_at INTEGER NOT NULL,
  posted_ts  TEXT,
  PRIMARY KEY (subscriber, channel, thread_ts, nonce)
);

-- table slack_reaction_settings
CREATE TABLE slack_reaction_settings (
  id           INTEGER PRIMARY KEY CHECK (id = 1),
  watch_user   TEXT,
  repo_id      TEXT REFERENCES repositories(id) ON DELETE SET NULL,
  baselined_at INTEGER
, searched_through INTEGER);

-- table slack_reaction_bindings
CREATE TABLE slack_reaction_bindings (
  emoji    TEXT PRIMARY KEY,
  thread   TEXT NOT NULL,
  mode     TEXT NOT NULL DEFAULT '',
  one_shot INTEGER NOT NULL,
  priority INTEGER
);

-- table slack_reaction_fired
CREATE TABLE slack_reaction_fired (
  dispatch_id TEXT PRIMARY KEY,
  channel     TEXT NOT NULL,
  ts          TEXT NOT NULL,
  emoji       TEXT NOT NULL,
  fired_at    INTEGER NOT NULL,
  baseline    INTEGER NOT NULL
);

-- table production_checks
CREATE TABLE production_checks (
  repo_key    TEXT NOT NULL CHECK (repo_key <> ''),
  span_until  INTEGER NOT NULL,
  span_since  INTEGER NOT NULL,
  deploy_at   INTEGER NOT NULL,
  version     TEXT NOT NULL DEFAULT '',
  due_at      INTEGER,
  prompted_at INTEGER,
  turn        TEXT NOT NULL DEFAULT '',
  resumed     INTEGER NOT NULL DEFAULT 0,
  decided_at  INTEGER,
  decision    TEXT NOT NULL DEFAULT '' CHECK (decision IN ('', 'nothing_to_do', 'dispatched', 'unanswered')),
  summary     TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (repo_key, span_until),
  CHECK (span_since < span_until)
);

-- table production_children
CREATE TABLE production_children (
  workspace_id  TEXT PRIMARY KEY CHECK (workspace_id <> ''),
  repo_key      TEXT NOT NULL CHECK (repo_key <> ''),
  span_until    INTEGER NOT NULL,
  kind          TEXT NOT NULL CHECK (kind IN ('remediation', 'investigation')),
  dispatched_at INTEGER NOT NULL,
  ordinal       INTEGER NOT NULL,
  ended_at      INTEGER,
  ending        TEXT NOT NULL DEFAULT '' CHECK (ending IN ('', 'landed', 'closed', 'folded'))
, folded_into TEXT);

-- index production_children_by_repo
CREATE INDEX production_children_by_repo ON production_children(repo_key);

-- table production_child_sites
CREATE TABLE production_child_sites (
  repo_key     TEXT NOT NULL,
  site         TEXT NOT NULL CHECK (length(site) = 12),
  workspace_id TEXT NOT NULL,
  PRIMARY KEY (repo_key, site)
);

-- index production_child_sites_by_workspace
CREATE INDEX production_child_sites_by_workspace ON production_child_sites(workspace_id);

-- table production_fixed_sites
CREATE TABLE production_fixed_sites (
  repo_key     TEXT NOT NULL,
  site         TEXT NOT NULL CHECK (length(site) = 12),
  workspace_id TEXT NOT NULL,
  landed_at    INTEGER NOT NULL,
  PRIMARY KEY (repo_key, site, landed_at)
);

-- table composer_selections
CREATE TABLE composer_selections (
  kind           TEXT NOT NULL CHECK (kind IN ('command', 'workspace', 'channel')),
  name           TEXT NOT NULL CHECK (name <> ''),
  selected_at_ms INTEGER NOT NULL CHECK (selected_at_ms > 0),
  PRIMARY KEY (kind, name)
);

-- table deploying_merges
CREATE TABLE deploying_merges (
  repo_key        TEXT PRIMARY KEY,
  workspace       TEXT NOT NULL CHECK (workspace <> ''),
  lease           TEXT NOT NULL CHECK (lease <> ''),
  name            TEXT NOT NULL,
  branch          TEXT NOT NULL,
  target_dir      TEXT NOT NULL CHECK (target_dir <> ''),
  active_since    INTEGER NOT NULL,
  deploying_since INTEGER NOT NULL,
  timed           INTEGER NOT NULL
, stage INTEGER NOT NULL DEFAULT 2 CHECK (stage IN (0, 1, 2)));

-- index workspaces_by_backlogged_with
CREATE INDEX workspaces_by_backlogged_with ON workspaces(backlogged_with) WHERE backlogged_with IS NOT NULL;

-- table owed_moves
CREATE TABLE owed_moves (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  from_branch  TEXT NOT NULL CHECK (from_branch <> ''),
  from_dir     TEXT NOT NULL CHECK (from_dir <> ''),
  to_branch    TEXT NOT NULL CHECK (to_branch <> ''),
  to_dir       TEXT NOT NULL UNIQUE CHECK (to_dir <> ''),
  moving       INTEGER NOT NULL DEFAULT 0
);

-- table queue_gate_failures
CREATE TABLE queue_gate_failures (
  repo_key      TEXT NOT NULL CHECK (repo_key <> ''),
  suite         TEXT NOT NULL CHECK (suite <> ''),
  test          TEXT NOT NULL CHECK (test <> ''),
  inputs_digest TEXT NOT NULL CHECK (inputs_digest <> ''),
  merge_name    TEXT NOT NULL CHECK (merge_name <> ''),
  failed_at     INTEGER NOT NULL CHECK (failed_at > 0),
  failure       TEXT NOT NULL DEFAULT '',
  artifacts     TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (repo_key, suite, test, inputs_digest, merge_name)
);

-- table queue_race_findings
CREATE TABLE queue_race_findings (
  repo_key     TEXT NOT NULL CHECK (repo_key <> ''),
  suite        TEXT NOT NULL CHECK (suite <> ''),
  test         TEXT NOT NULL CHECK (test <> ''),
  first_seen   INTEGER NOT NULL CHECK (first_seen > 0),
  last_seen    INTEGER NOT NULL CHECK (last_seen > 0),
  recurrences  INTEGER NOT NULL DEFAULT 1 CHECK (recurrences > 0),
  failure      TEXT NOT NULL DEFAULT '',
  artifacts    TEXT NOT NULL DEFAULT '',
  taken_on_at  INTEGER,
  fixed_at     INTEGER,
  fixes        INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo_key, suite, test)
);

-- table queue_race_finding_merges
CREATE TABLE queue_race_finding_merges (
  repo_key   TEXT NOT NULL,
  suite      TEXT NOT NULL,
  test       TEXT NOT NULL,
  merge_name TEXT NOT NULL CHECK (merge_name <> ''),
  failed_at  INTEGER NOT NULL CHECK (failed_at > 0),
  PRIMARY KEY (repo_key, suite, test, merge_name)
);

-- table production_pauses
CREATE TABLE production_pauses (
  repo_key        TEXT PRIMARY KEY CHECK (repo_key <> ''),
  paused_at       INTEGER,
  resumed_at      INTEGER,
  skipped_through INTEGER
);

-- table production_child_named_sites
CREATE TABLE production_child_named_sites (
  workspace_id TEXT NOT NULL,
  site         TEXT NOT NULL CHECK (length(site) = 12),
  PRIMARY KEY (workspace_id, site)
);

-- table log_site_marks
CREATE TABLE log_site_marks (
  at INTEGER PRIMARY KEY CHECK (at > 0)
);

-- table pull_request_owners
CREATE TABLE pull_request_owners (
  owner        TEXT NOT NULL,
  repo         TEXT NOT NULL,
  number       INTEGER NOT NULL,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  PRIMARY KEY (owner, repo, number)
);

-- index pull_request_owners_by_workspace
CREATE INDEX pull_request_owners_by_workspace ON pull_request_owners(workspace_id);

-- table service_requests
CREATE TABLE service_requests (
  service      TEXT NOT NULL,
  request_id   TEXT NOT NULL,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  made_at      INTEGER NOT NULL,
  PRIMARY KEY (service, request_id)
);

-- table workspace_activities
CREATE TABLE workspace_activities (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  activity     TEXT NOT NULL CHECK (activity <> '')
);

-- table configuration_notices
CREATE TABLE configuration_notices (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  feature      TEXT NOT NULL CHECK (feature <> ''),
  PRIMARY KEY (workspace_id, feature)
);

-- table fresh_conversations
CREATE TABLE fresh_conversations (
  workspace_id      TEXT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
  vendor_session_id TEXT NOT NULL CHECK (vendor_session_id <> '')
);

-- trigger workspaces_parentless_follows_nothing
CREATE TRIGGER workspaces_parentless_follows_nothing AFTER UPDATE OF parent_id ON workspaces
WHEN NEW.parent_id IS NULL AND NEW.parent_follows != 0
BEGIN
  UPDATE workspaces SET parent_follows = 0 WHERE id = NEW.id;
END;

-- index workspaces_one_lead_per_space
CREATE UNIQUE INDEX workspaces_one_lead_per_space ON workspaces(repo_id, leads) WHERE leads IN ('repository', 'merge_queue', 'one_shots');

-- trigger workspaces_sit_in_a_space_insert
CREATE TRIGGER workspaces_sit_in_a_space_insert BEFORE INSERT ON workspaces
WHEN NEW.parent_id IS NULL AND NEW.leads <> 'repository' AND NEW.kind <> 'thread'
BEGIN
  SELECT RAISE(ABORT, 'wsm: every workspace but a repository''s lead and a chat sits in a space');
END;

-- trigger workspaces_sit_in_a_space_update
CREATE TRIGGER workspaces_sit_in_a_space_update BEFORE UPDATE OF parent_id, leads, kind ON workspaces
WHEN NEW.parent_id IS NULL AND NEW.leads <> 'repository' AND NEW.kind <> 'thread'
BEGIN
  SELECT RAISE(ABORT, 'wsm: every workspace but a repository''s lead and a chat sits in a space');
END;

-- trigger workspaces_repository_lead_is_the_root_insert
CREATE TRIGGER workspaces_repository_lead_is_the_root_insert BEFORE INSERT ON workspaces
WHEN NEW.leads = 'repository' AND NEW.parent_id IS NOT NULL
BEGIN
  SELECT RAISE(ABORT, 'wsm: a repository''s lead has no parent');
END;

-- trigger workspaces_repository_lead_is_the_root_update
CREATE TRIGGER workspaces_repository_lead_is_the_root_update BEFORE UPDATE OF parent_id, leads ON workspaces
WHEN NEW.leads = 'repository' AND NEW.parent_id IS NOT NULL
BEGIN
  SELECT RAISE(ABORT, 'wsm: a repository''s lead has no parent');
END;

-- trigger workspaces_space_lead_under_its_repository_insert
CREATE TRIGGER workspaces_space_lead_under_its_repository_insert BEFORE INSERT ON workspaces
WHEN NEW.leads IN ('subsection', 'one_shots')
 AND NEW.parent_id IS NOT (SELECT lead.id FROM workspaces AS lead WHERE lead.repo_id = NEW.repo_id AND lead.leads = 'repository')
BEGIN
  SELECT RAISE(ABORT, 'wsm: a subsection''s lead is its repository lead''s child');
END;

-- trigger workspaces_space_lead_under_its_repository_update
CREATE TRIGGER workspaces_space_lead_under_its_repository_update BEFORE UPDATE OF parent_id, leads, repo_id ON workspaces
WHEN NEW.leads IN ('subsection', 'one_shots')
 AND NEW.parent_id IS NOT (SELECT lead.id FROM workspaces AS lead WHERE lead.repo_id = NEW.repo_id AND lead.leads = 'repository')
BEGIN
  SELECT RAISE(ABORT, 'wsm: a subsection''s lead is its repository lead''s child');
END;

-- trigger workspaces_member_of_its_own_repository_insert
CREATE TRIGGER workspaces_member_of_its_own_repository_insert BEFORE INSERT ON workspaces
WHEN NOT NEW.parent_follows
 AND EXISTS (SELECT 1 FROM workspaces AS space WHERE space.id = NEW.parent_id AND space.leads <> '' AND space.repo_id <> NEW.repo_id)
BEGIN
  SELECT RAISE(ABORT, 'wsm: a workspace sits only in a space of its own repository');
END;

-- trigger workspaces_member_of_its_own_repository_update
CREATE TRIGGER workspaces_member_of_its_own_repository_update BEFORE UPDATE OF parent_id, parent_follows, repo_id ON workspaces
WHEN NOT NEW.parent_follows
 AND EXISTS (SELECT 1 FROM workspaces AS space WHERE space.id = NEW.parent_id AND space.leads <> '' AND space.repo_id <> NEW.repo_id)
BEGIN
  SELECT RAISE(ABORT, 'wsm: a workspace sits only in a space of its own repository');
END;

-- trigger workspaces_repository_lead_stays_open_on_insert
CREATE TRIGGER workspaces_repository_lead_stays_open_on_insert BEFORE INSERT ON workspaces
WHEN NEW.leads = 'repository' AND (NEW.backlogged <> 0 OR NEW.closed <> 0 OR NEW.close_requested_at IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'wsm: a repository''s lead is never backlogged or closed');
END;

-- trigger workspaces_repository_lead_stays_open_on_update
CREATE TRIGGER workspaces_repository_lead_stays_open_on_update BEFORE UPDATE OF leads, backlogged, closed, close_requested_at ON workspaces
WHEN NEW.leads = 'repository' AND (NEW.backlogged <> 0 OR NEW.closed <> 0 OR NEW.close_requested_at IS NOT NULL)
BEGIN
  SELECT RAISE(ABORT, 'wsm: a repository''s lead is never backlogged or closed');
END;

-- trigger workspaces_queued_stays_in_its_space
CREATE TRIGGER workspaces_queued_stays_in_its_space BEFORE UPDATE OF parent_id ON workspaces
WHEN OLD.queue_joined AND NEW.queue_joined
 AND NEW.parent_id IS NOT (SELECT lead.id FROM workspaces AS lead WHERE lead.repo_id = NEW.repo_id AND lead.leads = 'merge_queue')
BEGIN
  SELECT RAISE(ABORT, 'wsm: a workspace whose merge stands on its queue sits in the merge queue''s space until it leaves the queue');
END;

-- trigger merge_queue_member_joins
CREATE TRIGGER merge_queue_member_joins AFTER UPDATE OF state ON merge_queue
WHEN OLD.state = 2 AND NEW.state <> 2
BEGIN
  UPDATE workspaces SET queue_joined = 1, queue_parent_id = parent_id, queue_parent_follows = parent_follows,
    parent_id = (SELECT lead.id FROM workspaces AS lead WHERE lead.repo_id = workspaces.repo_id AND lead.leads = 'merge_queue'), parent_follows = 0
  WHERE leads = '' AND NOT queue_joined
    AND (SELECT lead.id FROM workspaces AS lead WHERE lead.repo_id = workspaces.repo_id AND lead.leads = 'merge_queue') IS NOT NULL AND parent_id IS NOT (SELECT lead.id FROM workspaces AS lead WHERE lead.repo_id = workspaces.repo_id AND lead.leads = 'merge_queue') AND id = NEW.workspace_id;
END;

-- trigger merge_queue_member_leaves_the_line
CREATE TRIGGER merge_queue_member_leaves_the_line AFTER DELETE ON merge_queue
WHEN NOT EXISTS (SELECT 1 FROM merge_queue WHERE workspace_id = OLD.workspace_id)
 AND NOT EXISTS (SELECT 1 FROM off_queue_merges WHERE workspace_id = OLD.workspace_id)
 AND NOT EXISTS (SELECT 1 FROM deploying_merges WHERE workspace = OLD.workspace_id)
BEGIN
  UPDATE workspaces SET
    parent_id = COALESCE(queue_parent_id, (SELECT lead.id FROM workspaces AS lead WHERE lead.repo_id = workspaces.repo_id AND lead.leads = 'repository')),
    parent_follows = CASE WHEN queue_parent_id IS NULL THEN 0 ELSE queue_parent_follows END,
    queue_joined = 0, queue_parent_id = NULL, queue_parent_follows = 0
  WHERE queue_joined AND id = OLD.workspace_id;
END;

-- trigger merge_queue_member_leaves_off_the_queue
CREATE TRIGGER merge_queue_member_leaves_off_the_queue AFTER DELETE ON off_queue_merges
WHEN NOT EXISTS (SELECT 1 FROM merge_queue WHERE workspace_id = OLD.workspace_id)
 AND NOT EXISTS (SELECT 1 FROM off_queue_merges WHERE workspace_id = OLD.workspace_id)
 AND NOT EXISTS (SELECT 1 FROM deploying_merges WHERE workspace = OLD.workspace_id)
BEGIN
  UPDATE workspaces SET
    parent_id = COALESCE(queue_parent_id, (SELECT lead.id FROM workspaces AS lead WHERE lead.repo_id = workspaces.repo_id AND lead.leads = 'repository')),
    parent_follows = CASE WHEN queue_parent_id IS NULL THEN 0 ELSE queue_parent_follows END,
    queue_joined = 0, queue_parent_id = NULL, queue_parent_follows = 0
  WHERE queue_joined AND id = OLD.workspace_id;
END;

-- trigger merge_queue_member_leaves_deploying
CREATE TRIGGER merge_queue_member_leaves_deploying AFTER DELETE ON deploying_merges
WHEN NOT EXISTS (SELECT 1 FROM merge_queue WHERE workspace_id = OLD.workspace)
 AND NOT EXISTS (SELECT 1 FROM off_queue_merges WHERE workspace_id = OLD.workspace)
 AND NOT EXISTS (SELECT 1 FROM deploying_merges WHERE workspace = OLD.workspace)
BEGIN
  UPDATE workspaces SET
    parent_id = COALESCE(queue_parent_id, (SELECT lead.id FROM workspaces AS lead WHERE lead.repo_id = workspaces.repo_id AND lead.leads = 'repository')),
    parent_follows = CASE WHEN queue_parent_id IS NULL THEN 0 ELSE queue_parent_follows END,
    queue_joined = 0, queue_parent_id = NULL, queue_parent_follows = 0
  WHERE queue_joined AND id = OLD.workspace;
END;

-- trigger merge_queue_member_replaced_deploying
CREATE TRIGGER merge_queue_member_replaced_deploying AFTER UPDATE OF workspace ON deploying_merges
WHEN OLD.workspace <> NEW.workspace AND NOT EXISTS (SELECT 1 FROM merge_queue WHERE workspace_id = OLD.workspace)
 AND NOT EXISTS (SELECT 1 FROM off_queue_merges WHERE workspace_id = OLD.workspace)
 AND NOT EXISTS (SELECT 1 FROM deploying_merges WHERE workspace = OLD.workspace)
BEGIN
  UPDATE workspaces SET
    parent_id = COALESCE(queue_parent_id, (SELECT lead.id FROM workspaces AS lead WHERE lead.repo_id = workspaces.repo_id AND lead.leads = 'repository')),
    parent_follows = CASE WHEN queue_parent_id IS NULL THEN 0 ELSE queue_parent_follows END,
    queue_joined = 0, queue_parent_id = NULL, queue_parent_follows = 0
  WHERE queue_joined AND id = OLD.workspace;
END;

-- index workspaces_by_parent
CREATE INDEX workspaces_by_parent ON workspaces(parent_id, closed);

-- table forgotten_workspace_names
CREATE TABLE forgotten_workspace_names (
  workspace_id TEXT PRIMARY KEY,
  name         TEXT NOT NULL
);

-- trigger workspaces_keep_forgotten_name
CREATE TRIGGER workspaces_keep_forgotten_name AFTER DELETE ON workspaces
BEGIN
  INSERT INTO forgotten_workspace_names (workspace_id, name) VALUES (OLD.id, OLD.name)
    ON CONFLICT (workspace_id) DO UPDATE SET name = excluded.name;
END;

-- table sidebar_text_scale
CREATE TABLE sidebar_text_scale (
  id    INTEGER PRIMARY KEY CHECK (id = 1),
  scale REAL NOT NULL
);

-- table merge_queue_batching
CREATE TABLE merge_queue_batching (
  repo_key   TEXT PRIMARY KEY,
  enabled    INTEGER NOT NULL DEFAULT 0,
  state      TEXT NOT NULL DEFAULT '{}',
  updated_at INTEGER NOT NULL
);

-- index faults_open
CREATE INDEX faults_open ON faults(opened_at, id) WHERE resolved_at IS NULL;

-- table merge_tests_run_outputs
CREATE TABLE merge_tests_run_outputs (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  row_id       TEXT NOT NULL,
  output       BLOB NOT NULL,
  PRIMARY KEY (workspace_id, row_id)
);

-- table stored_row_moves
CREATE TABLE stored_row_moves (
  layout      INTEGER PRIMARY KEY,
  finished_at INTEGER NOT NULL
);

-- table registry_revision
CREATE TABLE registry_revision (
  id       INTEGER PRIMARY KEY CHECK (id = 1),
  revision INTEGER NOT NULL
);
INSERT INTO "registry_revision" ("id", "revision") VALUES (1, 0);

-- trigger creation_jobs_move_registry_revision_insert
CREATE TRIGGER creation_jobs_move_registry_revision_insert AFTER INSERT ON creation_jobs
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger creation_jobs_move_registry_revision_update
CREATE TRIGGER creation_jobs_move_registry_revision_update AFTER UPDATE ON creation_jobs
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger creation_jobs_move_registry_revision_delete
CREATE TRIGGER creation_jobs_move_registry_revision_delete AFTER DELETE ON creation_jobs
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger intake_workspaces_move_registry_revision_insert
CREATE TRIGGER intake_workspaces_move_registry_revision_insert AFTER INSERT ON intake_workspaces
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger intake_workspaces_move_registry_revision_update
CREATE TRIGGER intake_workspaces_move_registry_revision_update AFTER UPDATE ON intake_workspaces
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger intake_workspaces_move_registry_revision_delete
CREATE TRIGGER intake_workspaces_move_registry_revision_delete AFTER DELETE ON intake_workspaces
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger merge_queue_move_registry_revision_insert
CREATE TRIGGER merge_queue_move_registry_revision_insert AFTER INSERT ON merge_queue
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger merge_queue_move_registry_revision_update
CREATE TRIGGER merge_queue_move_registry_revision_update AFTER UPDATE ON merge_queue
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger merge_queue_move_registry_revision_delete
CREATE TRIGGER merge_queue_move_registry_revision_delete AFTER DELETE ON merge_queue
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger queue_bypass_holders_move_registry_revision_insert
CREATE TRIGGER queue_bypass_holders_move_registry_revision_insert AFTER INSERT ON queue_bypass_holders
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger queue_bypass_holders_move_registry_revision_update
CREATE TRIGGER queue_bypass_holders_move_registry_revision_update AFTER UPDATE ON queue_bypass_holders
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger queue_bypass_holders_move_registry_revision_delete
CREATE TRIGGER queue_bypass_holders_move_registry_revision_delete AFTER DELETE ON queue_bypass_holders
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger repositories_move_registry_revision_insert
CREATE TRIGGER repositories_move_registry_revision_insert AFTER INSERT ON repositories
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger repositories_move_registry_revision_update
CREATE TRIGGER repositories_move_registry_revision_update AFTER UPDATE ON repositories
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger repositories_move_registry_revision_delete
CREATE TRIGGER repositories_move_registry_revision_delete AFTER DELETE ON repositories
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger repository_blocks_move_registry_revision_insert
CREATE TRIGGER repository_blocks_move_registry_revision_insert AFTER INSERT ON repository_blocks
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger repository_blocks_move_registry_revision_update
CREATE TRIGGER repository_blocks_move_registry_revision_update AFTER UPDATE ON repository_blocks
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger repository_blocks_move_registry_revision_delete
CREATE TRIGGER repository_blocks_move_registry_revision_delete AFTER DELETE ON repository_blocks
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger sessions_move_registry_revision_insert
CREATE TRIGGER sessions_move_registry_revision_insert AFTER INSERT ON sessions
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger sessions_move_registry_revision_update
CREATE TRIGGER sessions_move_registry_revision_update AFTER UPDATE ON sessions
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger sessions_move_registry_revision_delete
CREATE TRIGGER sessions_move_registry_revision_delete AFTER DELETE ON sessions
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger sidebar_view_move_registry_revision_insert
CREATE TRIGGER sidebar_view_move_registry_revision_insert AFTER INSERT ON sidebar_view
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger sidebar_view_move_registry_revision_update
CREATE TRIGGER sidebar_view_move_registry_revision_update AFTER UPDATE ON sidebar_view
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger sidebar_view_move_registry_revision_delete
CREATE TRIGGER sidebar_view_move_registry_revision_delete AFTER DELETE ON sidebar_view
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger tasks_move_registry_revision_insert
CREATE TRIGGER tasks_move_registry_revision_insert AFTER INSERT ON tasks
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger tasks_move_registry_revision_update
CREATE TRIGGER tasks_move_registry_revision_update AFTER UPDATE ON tasks
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger tasks_move_registry_revision_delete
CREATE TRIGGER tasks_move_registry_revision_delete AFTER DELETE ON tasks
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger turns_move_registry_revision_insert
CREATE TRIGGER turns_move_registry_revision_insert AFTER INSERT ON turns
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger turns_move_registry_revision_update
CREATE TRIGGER turns_move_registry_revision_update AFTER UPDATE ON turns
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger turns_move_registry_revision_delete
CREATE TRIGGER turns_move_registry_revision_delete AFTER DELETE ON turns
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger workspace_originators_move_registry_revision_insert
CREATE TRIGGER workspace_originators_move_registry_revision_insert AFTER INSERT ON workspace_originators
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger workspace_originators_move_registry_revision_update
CREATE TRIGGER workspace_originators_move_registry_revision_update AFTER UPDATE ON workspace_originators
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger workspace_originators_move_registry_revision_delete
CREATE TRIGGER workspace_originators_move_registry_revision_delete AFTER DELETE ON workspace_originators
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger workspaces_move_registry_revision_insert
CREATE TRIGGER workspaces_move_registry_revision_insert AFTER INSERT ON workspaces
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger workspaces_move_registry_revision_update
CREATE TRIGGER workspaces_move_registry_revision_update AFTER UPDATE ON workspaces
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger workspaces_move_registry_revision_delete
CREATE TRIGGER workspaces_move_registry_revision_delete AFTER DELETE ON workspaces
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger merge_queue_batching_move_registry_revision_insert
CREATE TRIGGER merge_queue_batching_move_registry_revision_insert AFTER INSERT ON merge_queue_batching
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger merge_queue_batching_move_registry_revision_update
CREATE TRIGGER merge_queue_batching_move_registry_revision_update AFTER UPDATE ON merge_queue_batching
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- trigger merge_queue_batching_move_registry_revision_delete
CREATE TRIGGER merge_queue_batching_move_registry_revision_delete AFTER DELETE ON merge_queue_batching
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;

-- table merge_record_events
CREATE TABLE merge_record_events (
  record_id TEXT NOT NULL,
  seq       INTEGER NOT NULL,
  ended     INTEGER NOT NULL,
  event     TEXT NOT NULL,
  PRIMARY KEY (record_id, seq)
);
