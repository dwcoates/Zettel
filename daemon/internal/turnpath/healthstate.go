package turnpath

import (
	"context"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
)

// HealthState is the state client as the health surface asks it (health.State),
// which names no workspace row.
type HealthState struct{ wsm.DB }

// StoredDir reads the directory out of the workspace's row. It does not ask
// WorkspaceDir, which may answer from memory while the database cannot be read.
func (s HealthState) StoredDir(ctx context.Context, id ids.WorkspaceID) (string, error) {
	row, err := s.Workspace(ctx, id)
	if err != nil {
		return "", err
	}
	return row.Dir, nil
}
