package watcherstore

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlfile"
)

// create builds a fresh file at PATH, whole (sqlfile.CreateWhole): its schema,
// its layout stamp and the rows imported from the daemon's former watcher
// tables. The daemon's attach of PATH therefore never finds a file without its
// tables. A file another Watcher made first stands as it is.
func create(ctx context.Context, path, daemonPath string, log dlog.Logger) (made bool, err error) {
	var imported dlog.Context
	made, err = sqlfile.CreateWhole(ctx, path, "_pragma=busy_timeout(5000)", func(ctx context.Context, db *sql.DB) (err error) {
		imported, err = build(ctx, db, daemonPath)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("watcherstore: create %s: %w", path, err)
	}
	if !made {
		return false, nil
	}
	log.Info("watcher.store.create", "built the Watcher's state file and imported the daemon's former watcher rows", dlog.Merge(dlog.Context{"path": path, "layout": LayoutVersion}, imported))
	return true, nil
}

// build gives DB its schema and layout stamp, and imports the daemon's rows,
// in one transaction, answering how many rows of each table it imported.
func build(ctx context.Context, db *sql.DB, daemonPath string) (dlog.Context, error) {
	daemonURI := (&url.URL{Scheme: "file", Path: daemonPath}).String() + "?mode=ro"
	if _, err := db.ExecContext(ctx, `ATTACH DATABASE ? AS daemon`, daemonURI); err != nil {
		return nil, fmt.Errorf("watcherstore: attach the daemon's state %s read-only: %w", daemonPath, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("watcherstore: begin the build: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, schemaDDL); err != nil {
		return nil, fmt.Errorf("watcherstore: create the schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO main.layout (version) VALUES (?)`, LayoutVersion); err != nil {
		return nil, fmt.Errorf("watcherstore: stamp the layout: %w", err)
	}
	imported, err := importDaemonRows(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("watcherstore: commit the build: %w", err)
	}
	return imported, nil
}
