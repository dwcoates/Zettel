package wsm

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"zettel/daemon/internal/dlog"
)

// THE REGISTRY'S REVISION is one number in the state file that moves with
// every write to a table the roster's registry is read from, in the write's
// own transaction. Two daemons share the file across a handover and each
// publishes a roster, so a daemon compares the revision its roster was read at
// with the file's to learn that the other one wrote (internal/registryfollow).
//
// TRIGGERS MOVE IT, NOT THE WRITES' OWN CODE, so no write can leave it out: not
// a write added later, not a cascade, and not one made by the build this one
// takes over from, which never heard of the revision. A trigger names a whole
// table and no column, so a new column of a followed table needs nothing here.
//
// A TABLE THE REGISTRY STARTS TO READ gets a layout step of its own, whose DDL
// is registryTriggersDDL of that table; TestTheRegistryIsReadFromFollowedTablesAlone
// (internal/workspace) fails until it has one. A shipped step's list is never
// edited: a file that already ran it would lack the new table's triggers.

// registryRevisionDDL is the layout-276 addition: the revision, and the
// triggers of every table the registry was read from then.
//
// IT IS ADDITIVE: the previous build names neither, and its writes move the
// revision through the triggers.
var registryRevisionDDL = `
CREATE TABLE registry_revision (
  id       INTEGER PRIMARY KEY CHECK (id = 1),
  revision INTEGER NOT NULL
);
INSERT INTO registry_revision (id, revision) VALUES (1, 0);
` + registryTriggersDDL(
	"creation_jobs",
	"intake_workspaces",
	"merge_queue",
	"queue_bypass_holders",
	"repositories",
	"repository_blocks",
	"sessions",
	"sidebar_view",
	"tasks",
	"turns",
	"workspace_originators",
	"workspaces",
)

// registryTriggersDDL answers the triggers that move the registry's revision
// with every row inserted into, updated in or deleted from each of TABLES.
func registryTriggersDDL(tables ...string) string {
	var ddl strings.Builder
	for _, table := range tables {
		for _, event := range []string{"INSERT", "UPDATE", "DELETE"} {
			ddl.WriteString(`CREATE TRIGGER ` + registryTriggerName(table, event) + ` AFTER ` + event + ` ON ` + table + `
BEGIN
  UPDATE registry_revision SET revision = revision + 1 WHERE id = 1;
END;
`)
		}
	}
	return ddl.String()
}

// registryTriggerName names the trigger that moves the registry's revision on
// EVENT of TABLE.
func registryTriggerName(table, event string) string {
	return table + "_move_registry_revision_" + strings.ToLower(event)
}

// RegistryStamp is where the registry stands in the state file, and whether
// another connection has written the file: two stamps of one handle compare.
type RegistryStamp struct {
	// Revision is the registry's revision: it moves with every write to it.
	Revision int64
	// Others is the mark of the file's other writers. While two stamps hold
	// one mark, every commit between them was this handle's own.
	Others OthersMark
}

// OthersMark is what a handle knows of the commits it did not make. Compare two
// for equality only.
//
// SQLite's data_version moves on a connection exactly when ANOTHER connection
// commits. It counts from that connection's own start, so it says nothing
// beside one read on a different connection: a promotion swaps the handle's
// connection and the pool may replace one, and the mark names which it was
// read on.
type OthersMark struct {
	Connection  any
	DataVersion int64
}

// registryStampSQL reads a stamp's two numbers in ONE statement, so both are of
// one snapshot. Read apart, a commit landing between the two reads would pass
// for this handle's own and never be followed.
const registryStampSQL = `SELECT revision, (SELECT data_version FROM pragma_data_version) FROM registry_revision WHERE id = 1`

// RegistryStamp implements DB. IT IS READ ON THE WRITER'S CONNECTION, where every
// write of this handle's is made (readOnWriter): on one of the reads' own, each
// of them would pass for another daemon's. A background pass writes on a
// connection of its own (passStore), so its commits read as another's: beside a
// registry write of this handle's own that the roster does not hold yet, one
// costs a read more, never a wrong roster.
func (s *store) RegistryStamp(ctx context.Context) (RegistryStamp, error) {
	var out RegistryStamp
	err := s.readOnWriter(ctx, "daemon.wsm.registry_stamp", dlog.Context{}, func(ctx context.Context) error {
		var read RegistryStamp
		if err := s.q(ctx).QueryRowContext(ctx, registryStampSQL).Scan(&read.Revision, &read.Others.DataVersion); err != nil {
			return fmt.Errorf("wsm: read the registry's stamp: %w", err)
		}
		// THE STATEMENT ABOVE RAN ON THIS CONNECTION: readOnWriter holds it
		// for the whole operation (withConn).
		conn := ctx.Value(connKey{}).(*sql.Conn)
		if err := onStateConn(conn, func(c *stateConn) error {
			read.Others.Connection = c
			return nil
		}); err != nil {
			return fmt.Errorf("wsm: name the connection the registry's stamp was read on: %w", err)
		}
		out = read
		return nil
	})
	return out, err
}

// registryRevision reads the registry's revision on Q.
func registryRevision(ctx context.Context, q connQuerier) (int64, error) {
	var revision int64
	if err := q.QueryRowContext(ctx, `SELECT revision FROM registry_revision WHERE id = 1`).Scan(&revision); err != nil {
		return 0, fmt.Errorf("wsm: read the registry's revision: %w", err)
	}
	return revision, nil
}
