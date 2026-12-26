package merge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"zettel/daemon/internal/dirpath"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/mergestate"

	"zettel/logging"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/refusalarm"
)

// testLog is one tests round's log: its token and its path, and the path the
// round's runner writes its typed events to (bin/test-all.sh --events-file),
// which the queue reads its race findings from (racefindings.go).
type testLog struct {
	token  string
	path   string
	events string
}

// testLog names one tests round's log.
func (o *orchestrator) testLog(lease ids.LeaseID, round int) testLog {
	return o.testsLogOf(string(lease), round)
}

// testsLogOf names round ROUND's tests log of KEY (a merge's lease, a deploy
// lead's workspace): THE ONE SHAPE of a tests log's token and path, so
// every gate's log is resolved and pruned alike (TestLogPath, IsLog).
func (o *orchestrator) testsLogOf(key string, round int) testLog {
	path := filepath.Join(LogsDir(o.deps.StateDir), fmt.Sprintf("%s-tests-%d.log", key, round))
	return testLog{token: fmt.Sprintf("%s/%d", key, round), path: path, events: eventsOf(path)}
}

// checkLogPath is the file of a KIND of check on repository REPO at AT, in the
// queue's logs directory DIR: one of the queue's logs (IsLog), so the
// retention pass prunes it with the rest. IT NAMES THE REPOSITORY: two
// repositories' checks at one second wrote one file, the later brief naming
// the other's contents (2026-12-23).
func checkLogPath(dir, kind string, repo mergestate.RepoKey, at time.Time) string {
	sum := sha256.Sum256([]byte(repo))
	return filepath.Join(dir, fmt.Sprintf("%s-%x-%d.log", kind, sum[:4], at.Unix()))
}

// logSize is how many bytes the log at PATH holds, zero when there is none.
func logSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("merge: reading the size of the log %s: %w", path, err)
	}
	return info.Size(), nil
}

// readLogFrom is what the log at PATH holds from offset FROM up to TO; a TO
// below zero reads to its end.
func readLogFrom(path string, from, to int64) (string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("merge: reading the log %s: %w", path, err)
	}
	if to < 0 {
		to = int64(len(body))
	}
	if from > to || to > int64(len(body)) {
		return "", fmt.Errorf("merge: the log %s holds %d bytes, not the %d to %d asked for", path, len(body), from, to)
	}
	return string(body[from:to]), nil
}

// testLogLink is the tests tab's link to one log: the token, and the path with
// the home directory shortened to ~.
func (o *orchestrator) testLogLink(log testLog) *frontendv1.FeedMergeTestLog {
	return &frontendv1.FeedMergeTestLog{
		Token: &frontendv1.FeedMergeTestLogToken{Value: log.token},
		Label: &frontendv1.FeedMergeTestLogLabel{Text: dirpath.Tilde(log.path, o.deps.Home)},
	}
}

// The reasons a test log token is refused, spelled as the
// zettel.v1.OpenInEditorUnknownMergeTestLog.reason arms.
const (
	reasonTestLogMalformed    = refusalarm.Nested("malformed")
	reasonTestLogNotDrawnHere = refusalarm.Nested("not_drawn_here")
	reasonTestLogAgedOut      = refusalarm.Nested("aged_out")
)

// TestLogPath resolves a token the tests tab served to the log's path, for
// the workspace whose feed the link was clicked in. A token that is malformed,
// names a merge whose bubble that feed does not draw, or names a log that is no
// longer there is REFUSED (unknown_merge_test_log), its `reason` naming which.
// The first two are recorded at WARN. A log of a merge the feed draws that is
// gone is recorded at INFO: the log retention pass removes every test log
// three days after its last write, so a link the feed drew before then
// outliving its file is the ordinary course.
func (o *orchestrator) TestLogPath(ctx context.Context, ws ids.WorkspaceID, token string) (string, error) {
	const op = "daemon.merge.test_log"
	log := o.log(ctx, ws)
	refusal := func(why string, reason refusalarm.Nested, fields dlog.Context) error {
		record := dlog.Context{dlog.KeyWorkspaceID: string(ws), "token": token, "why": why}
		for name, value := range fields {
			record[name] = value
		}
		log.Warn(op, "refused a test log token", record)
		return &RefusalError{Arm: ArmUnknownMergeTestLog, Workspace: ws, Reason: why, Fields: map[string]any{"reason": reason}}
	}
	lease, n, found := strings.Cut(token, "/")
	round, err := strconv.Atoi(n)
	if !found || lease == "" || err != nil || round < 1 {
		return "", refusal("the token is not one this daemon mints", reasonTestLogMalformed, nil)
	}
	// A DEPLOY MEDIATOR'S OWN GATE LOG, clicked in its own feed (fixgate.go):
	// the token names the lead itself.
	if lease == string(ws) {
		path, isLead, err := o.fixGateLogPath(ctx, ws, round)
		if err != nil {
			log.Error(op, "could not read whether the workspace is a merge queue lead to resolve a test log token",
				dlog.Context{dlog.KeyWorkspaceID: string(ws), "token": token, "error": err.Error()})
			return "", err
		}
		if isLead {
			return o.existingTestLog(ctx, ws, token, path)
		}
	}
	ran, err := o.deps.DB.MergeLedgerWorkspace(ctx, ids.LeaseID(lease))
	if errors.Is(err, state.ErrNotFound) {
		return "", refusal("the token names no merge this daemon's ledger holds", reasonTestLogNotDrawnHere, nil)
	}
	if err != nil {
		log.Error(op, "could not read the merge ledger to resolve a test log token",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "token": token, "error": err.Error()})
		return "", err
	}
	if ran != ws {
		return "", refusal("the token names a merge whose bubble another workspace's feed draws", reasonTestLogNotDrawnHere,
			dlog.Context{"merge_workspace": string(ran)})
	}
	return o.existingTestLog(ctx, ws, token, o.testLog(ids.LeaseID(lease), round).path)
}

// existingTestLog answers PATH, the log TOKEN names for workspace WS's feed,
// once it is still on disk; a log the retention pass removed is refused
// (aged_out), recorded at INFO.
func (o *orchestrator) existingTestLog(ctx context.Context, ws ids.WorkspaceID, token, path string) (string, error) {
	const op = "daemon.merge.test_log"
	log := o.log(ctx, ws)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			why := fmt.Sprintf("the log %s is no longer there", path)
			log.Info(op, "refused a test log token whose log aged out of the log retention", dlog.Context{
				dlog.KeyWorkspaceID: string(ws), "token": token, "why": why, "retention": logging.DefaultRetention.String()})
			return "", &RefusalError{Arm: ArmUnknownMergeTestLog, Workspace: ws, Reason: why,
				Fields: map[string]any{"reason": reasonTestLogAgedOut}}
		}
		log.Error(op, "could not read a test log's file", dlog.Context{dlog.KeyWorkspaceID: string(ws), "path": path, "error": err.Error()})
		return "", err
	}
	log.Debug(op, "resolved a test log token", dlog.Context{dlog.KeyWorkspaceID: string(ws), "token": token, "path": path})
	return path, nil
}
