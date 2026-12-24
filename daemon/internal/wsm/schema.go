package wsm

import _ "embed"

// freshSchema is the whole layout of a FRESH file, as the statements that
// create its final shape: one per object, in the order the file holds them,
// with the rows the layout seeds.
//
// IT IS GENERATED, NEVER EDITED. The text people edit is schemaDDL
// (schemareplay_test.go), the original tables and every later step's DDL,
// which only the tests replay; this is what that replay leaves in a file, and
// TestTheFreshSchemaIsWhatTheReplayProduces fails while the two differ and
// names the command that regenerates it. An EXISTING file is never created
// from it: migrate.go carries it forward.
//
//go:embed freshschema.sql
var freshSchema string

// durableFeedRowsDDL is the layout-16 addition: the daemon-synthesized feed
// rows a NEW DAEMON must draw again (a merge's bubble), each with the order key
// it was first drawn at, so a restart or a handover draws it where it stood.
// The row is the encoded frontend.v1.FeedRow as last published. Kept apart for
// the reason forkLineageDDL is: a fresh file and a migrated one share one
// text.
const durableFeedRowsDDL = `
CREATE TABLE durable_feed_rows (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  row_id       TEXT NOT NULL,
  plane        INTEGER NOT NULL,
  order_key    TEXT NOT NULL,
  row          BLOB NOT NULL,
  PRIMARY KEY (workspace_id, row_id)
);
`

// feedTextScaleDDL is the layout-10 addition — the single daemon-global feed
// text zoom (frontend.v1.FeedTextScale), persisted so the zoom survives a
// daemon restart. It is a SINGLETON like drain_schedule: the CHECK (id = 1)
// makes "one preference" structural rather than conventional. Kept apart from
// the rest of the schema for the reason forkLineageDDL is: TWO paths write it
// — a fresh file gets it as part of schemaDDL's replay, a layout-9 file gets it from the
// 9 -> 10 migration — so one text keeps a migrated file and a created one from
// drifting into two shapes. An absent row reads as the default scale (1.0).
const feedTextScaleDDL = `
CREATE TABLE feed_text_scale (
  id    INTEGER PRIMARY KEY CHECK (id = 1),
  scale REAL NOT NULL
);
`

// mergeRolloutHoldDDL is the layout-37 addition: the operator's daemon-wide
// HOLD on merge-queue rollouts (UpdateMergeQueue's hold_rollouts). A SINGLETON
// like drain_schedule, and its ROW IS THE HOLD: present means held, since
// held_at; absent means landings tell the deploy as they always did. Durable
// because a hold that a restart or a handover dropped would let the very next
// landing replace the hand-deployed build the hold exists to keep. Kept apart
// for the reason feedTextScaleDDL is: a fresh file and the 36 -> 37 migration
// write the one text.
const mergeRolloutHoldDDL = `
CREATE TABLE merge_rollout_hold (
  id      INTEGER PRIMARY KEY CHECK (id = 1),
  held_at INTEGER NOT NULL
);
`

// portedPromptsDDL is the layout-4 addition. NOTHING READS OR WRITES THE TABLE
// ANY MORE: a fork reads its inherited past from its parent's book
// (forkLineageDDL). It stays in the layout until a breaking step drops it,
// which by the migration contract (migrate.go) follows once no running build
// reads it. Two paths write it: a fresh file as part of schemaDDL's replay, and a
// layout-3 file from the 3 -> 4 migration.
const portedPromptsDDL = `
CREATE TABLE ported_prompts (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  turn_id      TEXT NOT NULL,
  ordinal      INTEGER NOT NULL,
  text         TEXT NOT NULL,
  origin       TEXT NOT NULL,
  started_at   INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, turn_id)
);

CREATE INDEX ported_prompts_by_workspace ON ported_prompts(workspace_id, ordinal);
`
