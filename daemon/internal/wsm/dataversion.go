package wsm

import (
	"context"

	"zettel/daemon/internal/dlog"
)

// DataVersion answers `PRAGMA data_version` on the writer's connection.
//
// IT IS THE ONLY CROSS-PROCESS SIGNAL THE STATE FILE GIVES. Two daemons share
// this file across a handover and have no channel between them, so a fact one
// of them commits -- the user's selection above all -- reaches the other only
// when the other re-reads. SQLite bumps data_version on a connection whenever
// any OTHER connection commits, and every write of this daemon runs on the
// writer's, so a changed answer there means "another process wrote", and an
// unchanged one means nothing did. A background pass's commits are the one
// exception (passStore): they read as another's, and the reader looks again for
// nothing. ON ANY OF THE READS' OWN CONNECTIONS this daemon's writes would
// change the answer too (readOnWriter).
func (s *store) DataVersion(ctx context.Context) (int64, error) {
	var version int64
	err := s.readOnWriter(ctx, "daemon.wsm.data_version", dlog.Context{}, func(ctx context.Context) error {
		return s.q(ctx).QueryRowContext(ctx, `PRAGMA data_version`).Scan(&version)
	})
	return version, err
}
