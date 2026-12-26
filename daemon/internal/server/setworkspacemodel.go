package server

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"connectrpc.com/connect"

	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/workspace"
)

const opSetWorkspaceModel = "daemon.server.set_workspace_model"

// SetWorkspaceModel sets a workspace's model after compacting its
// conversation: the agent API's one way to set a model.
//
// THE ORDER IS STRUCTURAL, in four steps that each end the rpc on failure:
// the model is checked against the catalog ListCreationModels offers (so an
// unknown model compacts nothing), the compaction is submitted exactly as
// CompactWorkspace submits it, the compaction's turn ending is AWAITED (the
// session watcher's latch, bounded only by the caller's own context), and
// only a turn that COMPLETED lets the model be set. A compaction that did not
// complete leaves the model unchanged. A conversation with nothing to compact
// completes its turn (conversation.v1.ContextNothingToCompact), so its model is
// set.
//
// A HANDOVER UNDER THE WAIT IS ANSWERED `transferring_away`, and the caller
// repeats the request. The compaction runs on in the shim, and the daemon that
// serves the workspace next finds it by the request's idempotency key and
// awaits it rather than compacting a second time (submitModelCompaction). On
// 2026-12-25 a handover failed ten such calls as internal errors, and each
// conversation was compacted twice. The repeat may arrive before the adoption,
// so an unadopted workspace is waited for (Ownership.AwaitAdopted) rather than
// refused.
func (s *server) SetWorkspaceModel(
	ctx context.Context,
	req *connect.Request[zettelv1.SetWorkspaceModelRequest],
) (*connect.Response[zettelv1.SetWorkspaceModelResponse], error) {
	const rpc = "SetWorkspaceModel"
	if err := validateSetWorkspaceModelRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.SetWorkspaceModelResponse{}
	if _, err := s.deps.Ownership.AwaitAdopted(ctx, ids.WorkspaceID(req.Msg.GetWorkspace().GetId())); err != nil {
		return nil, fail(s.log, opSetWorkspaceModel, fmt.Errorf("await the workspace's adoption before setting its model: %w", err))
	}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	model := req.Msg.GetModel().GetName()
	asker, by := askerOf(req.Msg.GetRequester())
	log := subject.Log.With(dlog.Context{dlog.KeyWorkspaceID: string(subject.Record.ID), "model": model,
		"requested_by": asker.String(), "requester": string(by)})

	if subject.Record.Closed {
		return answer(resp, s.refuse(log, opSetWorkspaceModel, resp, s.fill(refusal{Arm: "finished", Reason: "a finished workspace runs no session to compact", Info: true})))
	}
	if refused, err := s.checkCatalogModel(ctx, subject.Record, model); err != nil {
		return nil, fail(log, opSetWorkspaceModel, err)
	} else if refused != nil {
		return answer(resp, s.refuse(log, opSetWorkspaceModel, resp, s.fill(*refused)))
	}

	turn, refused, err := s.submitModelCompaction(ctx, subject, req.Msg.GetIdempotencyKey())
	if err != nil {
		return nil, fail(log, opSetWorkspaceModel, err)
	}
	if refused != nil {
		return answer(resp, s.answerRefusal(log, opSetWorkspaceModel, resp, refused, nil))
	}
	log = log.With(dlog.Context{"turn": string(turn)})

	closed, err := s.compactionEnd(ctx, subject.Record.ID, turn)
	if errors.Is(err, workspace.ErrTurnMovedAway) {
		return answer(resp, s.refuse(log, opSetWorkspaceModel, resp, s.fill(refusal{
			Arm:    workspace.ArmTransferringAway,
			Reason: "the workspace was handed to a successor daemon while its compaction ran; the model is set there once it ends",
			Info:   true,
		})))
	}
	if err != nil {
		return nil, fail(log, opSetWorkspaceModel, fmt.Errorf("await the compaction's end before setting the model: %w", err))
	}
	if closed != promptstate.CloseCompleted {
		log.Error(opSetWorkspaceModel, "the compaction did not complete, so the model was left unchanged", dlog.Context{"how": closed.String()})
		return answer(resp, s.refuse(log, opSetWorkspaceModel, resp, s.fill(refusal{
			Arm:    "compaction_failed",
			Reason: fmt.Sprintf("the compaction ended %s", closed),
			Fields: map[string]any{"how": closed.String()},
		})))
	}
	if err := s.deps.Verbs.SetModel(ctx, subject.Record.ID, model); err != nil {
		log.Error(opSetWorkspaceModel, "the compaction completed and the model change was refused", dlog.WithCause(nil, err))
		return answer(resp, s.answerRefusal(log, opSetWorkspaceModel, resp, err, nil))
	}
	log.Info(opSetWorkspaceModel, "the compaction turn completed and the model was set", nil)
	resp.Result = &zettelv1.SetWorkspaceModelResponse_Success{Success: &zettelv1.SetWorkspaceModelSuccess{}}
	return connect.NewResponse(resp), nil
}

// submitModelCompaction submits the compaction a model change under KEY is made
// behind and answers its turn. A REPEATED REQUEST ANSWERS THE TURN IT ALREADY
// HAS: the key's earlier submission stands, so nothing is submitted. The
// submission is marked as a re-drive (promptqueue.WithRedrive), since a
// duplicate is what a repeat after a handover expects.
func (s *server) submitModelCompaction(ctx context.Context, subject resolved, key string) (turn ids.TurnID, refused error, err error) {
	outcome, refused, err := s.submitCompaction(promptqueue.WithRedrive(ctx), subject, nil, func(string) (string, error) { return key, nil })
	var duplicate *prompthandler.DuplicateSubmission
	if errors.As(refused, &duplicate) {
		return duplicate.Turn, nil, nil
	}
	if err != nil || refused != nil {
		return "", refused, err
	}
	if outcome.Turn == "" {
		return "", nil, fmt.Errorf("the compaction of %s was submitted with no turn to await", subject.Record.ID)
	}
	return outcome.Turn, nil, nil
}

// compactionEnd answers how compaction TURN of WS ended, waiting for it while
// it runs. THE RECORDED CLOSE IS READ FIRST: a turn that ended before this
// daemon adopted the workspace has its close on record and no watcher here to
// wait on. One that ends between the two is in the watcher's own memory.
func (s *server) compactionEnd(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (promptstate.TurnClose, error) {
	closes, err := s.deps.DB.TurnCloses(ctx, ws, []ids.TurnID{turn})
	if err != nil {
		return 0, fmt.Errorf("read whether the compaction %s ended: %w", turn, err)
	}
	if closed, ok := closes[turn]; ok {
		return closed.How, nil
	}
	return s.deps.AwaitTurnEnd(ctx, ws, turn)
}

// checkCatalogModel checks MODEL against the catalog ListCreationModels
// offers for the workspace's repository, the catalog a create's model is
// checked against. It answers the refusal for a model the catalog does not
// offer or a catalog never served, and an error when the registry or the
// catalog cannot be read.
func (s *server) checkCatalogModel(ctx context.Context, record workspacestate.WorkspaceHead, model string) (*refusal, error) {
	repositories, err := s.deps.DB.ListRepositories(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the repositories: %w", err)
	}
	repository, found := workspacestate.RepositoryWithID(repositories, record.Repo)
	if !found {
		return nil, fmt.Errorf("repository %q of workspace %q is not registered", record.Repo, record.ID)
	}
	catalog, err := s.deps.Verbs.CreationCatalog(ctx, repository.Dir)
	if err != nil {
		return nil, err
	}
	if !catalog.Known {
		return &refusal{Arm: "model_catalog_unknown", Info: true,
			Reason: fmt.Sprintf("the model %q cannot be checked: no session on login %q has served a model catalog", model, catalog.ConfigDir),
			Fields: map[string]any{"model": model, "config_dir": catalog.ConfigDir}}, nil
	}
	names := catalog.Names()
	if slices.Contains(names, model) {
		return nil, nil
	}
	return &refusal{Arm: workspace.ArmModelNotInCatalog, Info: true,
		Reason: fmt.Sprintf("the model %q is not in the catalog of login %q %v", model, catalog.ConfigDir, names),
		Fields: map[string]any{"model": model, "config_dir": catalog.ConfigDir, "options": names}}, nil
}
