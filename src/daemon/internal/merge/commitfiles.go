package merge

import (
	"context"
	"errors"
	"fmt"

	"zettel/daemon/internal/mergeapi"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/shared/dlog"
	"zettel/shared/gitclient"
	"zettel/shared/ids"
)

const opCommitFiles = "daemon.merge.commit_files"

// CommitFiles answers the files commit SHA changed against its first parent,
// read in DIR, a working tree of workspace WS's repository. A commit git
// cannot resolve is refused unknown_commit.
func (o *orchestrator) CommitFiles(ctx context.Context, ws ids.WorkspaceID, dir, sha string) (*zettelv1.ReadMergeCommitFilesSuccess, error) {
	log := o.log(ctx, ws)
	paths, err := o.deps.Git.ChangedPaths(ctx, dir, sha+"^.."+sha)
	var gitErr *gitclient.Error
	if errors.As(err, &gitErr) {
		log.Warn(opCommitFiles, "refused a read of a commit git could not resolve",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "sha": sha, "dir": dir, "error": err.Error()})
		return nil, &RefusalError{Arm: mergeapi.ArmUnknownCommit, Workspace: ws,
			Reason: fmt.Sprintf("git could not read commit %s", sha)}
	}
	if err != nil {
		log.Error(opCommitFiles, "could not read a commit's files",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "sha": sha, "dir": dir, "error": err.Error()})
		return nil, err
	}
	log.Debug(opCommitFiles, "read a commit's files",
		dlog.Context{dlog.KeyWorkspaceID: string(ws), "sha": sha, "files": len(paths)})
	return &zettelv1.ReadMergeCommitFilesSuccess{Paths: paths}, nil
}
