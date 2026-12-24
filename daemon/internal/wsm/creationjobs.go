package wsm

import (
	"context"
	"database/sql"
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

// PutCreationJob records a workspace's merge geometry, deploy hooks and
// materialization state. It replaces the workspace's job wholesale: the record
// is current state, never an append-only history.
func (s *store) PutCreationJob(ctx context.Context, job CreationJob) error {
	const op = "daemon.wsm.put_creation_job"
	fields := dlog.Context{dlog.KeyWorkspaceID: string(job.Workspace), "materialized": job.Materialized, "one_shot": job.OneShot, "finish_placement": string(job.FinishPlacement)}
	if !job.FinishPlacement.valid() || (job.FinishPlacement != FinishPlacementAsked && !job.OneShot) {
		err := fmt.Errorf("wsm: a creation job fixes a finish placement of front or back on a one-shot only, not %q (one-shot %v)", job.FinishPlacement, job.OneShot)
		s.log.Error(op, "refused a creation job's finish placement", withError(fields, err))
		return err
	}
	before, err := encodeHooks(job.Hooks.PreDeploy)
	if err != nil {
		s.log.Error(op, "refused unencodable pre-deploy hooks", withError(fields, err))
		return err
	}
	after, err := encodeHooks(job.Hooks.PostDeploy)
	if err != nil {
		s.log.Error(op, "refused unencodable post-deploy hooks", withError(fields, err))
		return err
	}
	return s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		if err := refuseMainWorkspaceOneShot(ctx, tx, job.Workspace, job.OneShot); err != nil {
			return err
		}
		return writeCreationJob(ctx, tx, job, before, after)
	})
}

// writeCreationJob is THE ONE WRITE of a creation_jobs row, inside the
// caller's transaction: it replaces the workspace's job wholesale. Every
// writer (PutCreationJob, a restated landing) goes through it, so the row's
// columns are spelled once. BEFORE and AFTER are the job's hooks, encoded
// (encodeHooks) by the caller, which records an unencodable one.
func writeCreationJob(ctx context.Context, tx *sql.Tx, job CreationJob, before, after string) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO creation_jobs (workspace_id, source_branch, source_dir, target_dir, layout_origin, pre_deploy_hooks, post_deploy_hooks,
		   base_ref, materialized, one_shot, initial_prompt, consented_ungated_mode, created_at, finish_placement)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(workspace_id) DO UPDATE SET
		   source_branch = excluded.source_branch, source_dir = excluded.source_dir, target_dir = excluded.target_dir,
		   layout_origin = excluded.layout_origin, pre_deploy_hooks = excluded.pre_deploy_hooks, post_deploy_hooks = excluded.post_deploy_hooks,
		   base_ref = excluded.base_ref, materialized = excluded.materialized, one_shot = excluded.one_shot,
		   initial_prompt = excluded.initial_prompt, consented_ungated_mode = excluded.consented_ungated_mode,
		   created_at = excluded.created_at, finish_placement = excluded.finish_placement`,
		job.Workspace, job.Layout.SourceBranch, job.Layout.SourceDir, job.Layout.TargetDir, job.Layout.Origin,
		before, after, job.BaseRef, job.Materialized, job.OneShot, job.InitialPrompt, job.ConsentedUngatedMode,
		sqlrows.Nanos(job.CreatedAt), string(job.FinishPlacement))
	return err
}

// DeleteCreationJob removes the creation job a create recorded under ID before
// it failed without registering a workspace there, so the failed create leaves
// nothing behind. A registered workspace's job is never deleted here: it goes
// with the workspace (Forget), and deleting it alone would strand the
// workspace without its merge geometry, so that is refused. A job already
// gone is no error.
func (s *store) DeleteCreationJob(ctx context.Context, id WorkspaceID) error {
	const op = "daemon.wsm.delete_creation_job"
	return s.write(ctx, op, dlog.Context{dlog.KeyWorkspaceID: string(id)}, func(ctx context.Context, tx *sql.Tx) error {
		var registered bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM workspaces WHERE id = ?)`, id).Scan(&registered); err != nil {
			return err
		}
		if registered {
			return fmt.Errorf("wsm: delete the creation job of %s: the workspace is registered, and its job goes only with it", id)
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM creation_jobs WHERE workspace_id = ?`, id)
		return err
	})
}

// creationJobColumns is every column a CreationJob is read from, in
// scanCreationJob's order.
const creationJobColumns = `workspace_id, source_branch, source_dir, target_dir, layout_origin, pre_deploy_hooks, post_deploy_hooks,
	base_ref, materialized, one_shot, initial_prompt, consented_ungated_mode, created_at, finish_placement`

// scanCreationJob reads one CreationJob from a row of creationJobColumns: THE
// ONE DECODING every read of a job shares. A row that will not decode is the
// *DecodeError naming it.
func scanCreationJob(row interface{ Scan(...any) error }) (CreationJob, error) {
	var (
		job           CreationJob
		before, after string
		created       int64
	)
	err := row.Scan(&job.Workspace, &job.Layout.SourceBranch, &job.Layout.SourceDir, &job.Layout.TargetDir, &job.Layout.Origin,
		&before, &after, &job.BaseRef, &job.Materialized, &job.OneShot, &job.InitialPrompt, &job.ConsentedUngatedMode, &created, &job.FinishPlacement)
	if err != nil {
		return CreationJob{}, err
	}
	id := string(job.Workspace)
	if job.Hooks.PreDeploy, err = decodeHooks("creation_jobs", id, "pre_deploy_hooks", before); err != nil {
		return CreationJob{}, err
	}
	if job.Hooks.PostDeploy, err = decodeHooks("creation_jobs", id, "post_deploy_hooks", after); err != nil {
		return CreationJob{}, err
	}
	job.CreatedAt = sqlrows.FromNanos(created)
	if !job.FinishPlacement.valid() {
		return CreationJob{}, &DecodeError{Table: "creation_jobs", Row: id, Field: "finish_placement", Err: fmt.Errorf("unknown placement %q", job.FinishPlacement)}
	}
	return job, nil
}

// CreationJob loads one workspace's creation job; the bool reports existence.
// Merge REFUSES rather than guessing when it is absent, so absence is reported
// and never filled in with a default geometry.
func (s *store) CreationJob(ctx context.Context, id WorkspaceID) (CreationJob, bool, error) {
	jobs, err := s.creationJobs(ctx, "daemon.wsm.creation_job", dlog.Context{dlog.KeyWorkspaceID: string(id)}, []WorkspaceID{id})
	if err != nil {
		return CreationJob{}, false, err
	}
	job, found := jobs[id]
	return job, found, nil
}

// CreationJobsOf loads the creation jobs of IDS, by workspace, in ONE read,
// all-or-nothing: a row that will not decode refuses the read, as it refuses
// CreationJob. A workspace with no job is absent, reported and never filled in.
func (s *store) CreationJobsOf(ctx context.Context, ids []WorkspaceID) (map[WorkspaceID]CreationJob, error) {
	return s.creationJobs(ctx, "daemon.wsm.creation_jobs_of", dlog.Context{"workspaces": len(ids)}, ids)
}

// creationJobs is CreationJob and CreationJobsOf's one read.
func (s *store) creationJobs(ctx context.Context, op string, fields dlog.Context, ids []WorkspaceID) (map[WorkspaceID]CreationJob, error) {
	out := make(map[WorkspaceID]CreationJob, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	err := s.read(ctx, op, fields, func(ctx context.Context) error {
		list, args := inList(ids)
		jobs, err := sqlrows.ListRows(ctx, s.q(ctx), `SELECT `+creationJobColumns+` FROM creation_jobs WHERE workspace_id IN `+list, scanCreationJob, args...)
		for _, job := range jobs {
			out[job.Workspace] = job
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// finishPlacementsDDL is the layout-202 addition: where each one-shot's
// finish joins the merge queue when its creator fixed it
// (CreationJob.FinishPlacement). IT IS ADDITIVE: a defaulted column the
// previous build never names, and every earlier job names none.
const finishPlacementsDDL = `
ALTER TABLE creation_jobs ADD COLUMN finish_placement TEXT NOT NULL DEFAULT '';
`
