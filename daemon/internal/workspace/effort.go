package workspace

import (
	"context"
	"errors"
	"fmt"
	"time"
	"zettel/daemon/internal/standdown"

	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/claudesettings"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/effortlevel"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/shimclient"
)

// THE EFFORT SELECTOR'S VERB AND ITS STARTING LEVEL (design record
// 2026-10-02 decision 2).
//
// THE SWITCH IS NOT A QUEUED ACT. A model or permission-mode change waiting on
// a turn is a held entry on the tray, shown as its slash command; an effort
// change must never put a row in front of the reader (owner ruling,
// 2026-10-01), so it goes straight to the shim, whose SetSessionEffort itself
// waits for the running turn to end. A prompt held behind that turn runs at
// the new level, which is what "from the next turn on" means.

const (
	opSetEffort      = "daemon.workspace.set_effort"
	opEffortSettings = "daemon.workspace.effort_settings"
)

// The arms SetEffort is refused with (zettel.v1.SetEffortError).
const (
	// ArmEffortNotSupported is a level the model is KNOWN not to accept, and
	// the shim's own SetSessionEffortFailure.not_supported: the SAME spelling
	// on both sides, so the shim's arm relays by name.
	ArmEffortNotSupported = "not_supported"
	// ArmEffortCapabilitiesUnknown is a level nothing known can check: no
	// session on the login has stated what the model accepts. It carries
	// `model` when one is recorded.
	ArmEffortCapabilitiesUnknown = "capabilities_unknown"
	// ArmEffortColdGate is a workspace parked at its cold gate, which is
	// answered before any setting of its session changes.
	ArmEffortColdGate = "cold_gate"
)

// SetEffort switches the session's reasoning effort to LEVEL, validated
// against the levels the session's model accepts: the ones the topbar's
// selector served, else the ones the login's catalog states for the model the
// workspace is recorded under.
//
// NOT KNOWN IS NEVER ANSWERED AS NOT SUPPORTED. A workspace that has never had
// a session has no model on its topbar, and reading that as "takes no level"
// refused a level the model does accept, for as long as the session took to
// start (2026-12-23).
func (v *verbs) SetEffort(ctx context.Context, ws ids.WorkspaceID, level conversationv1.AgentEffortLevel) error {
	record, log, err := v.owned(ctx, "SetEffort", ws)
	if err != nil {
		return err
	}
	if _, standing := v.deps.Cards.ColdGate(ws); standing {
		return refuse(log, "SetEffort", ArmEffortColdGate,
			fmt.Sprintf("workspace %q is parked at its cold gate, which is answered before its effort is set", ws), false)
	}
	if err := v.checkEffort(ctx, log, record, level); err != nil {
		return err
	}
	// THE PICK IS RECORDED BEFORE THE SHIM IS ASKED. The shim holds a switch
	// asked mid-turn until the turn ends, and a daemon that hands the workspace
	// over or exits meanwhile never hears it land; recorded only then, the pick
	// was lost to the session's next start. The vendor's refusal takes it back.
	recorded, _, err := v.deps.DB.WorkspaceSelections(ctx, ws)
	if err != nil {
		log.Error(opSetEffort, "the effort picked before could not be read; the switch was not asked", dlog.Context{
			"effort": level.String(), "cause": err.Error(),
		})
		return fmt.Errorf("set effort on %q: read the effort picked before: %w", ws, err)
	}
	if err := v.pickEffort(ws, level); err != nil {
		return fmt.Errorf("set effort on %q: %w", ws, err)
	}
	// A refusal may come long after this call is answered, so the taking back is
	// handed to whoever hears it.
	landed, err := v.deps.Sessions.PickEffort(ctx, log, ws, level, func() error {
		return v.deps.Topbar.RetractPickedEffort(ws, level, recorded.Effort)
	})
	if switchFoundNoSession(err) {
		// A PICK WITH NO SHIM STARTS ONE (owner request, 2026-10-29), and the
		// start states the recorded pick. A shim stood down, dead or unreachable
		// is no shim either: the pick stands for the one that replaces it.
		//
		// NO START CAN MISS THE PICK. A start holds its shim before it reads the
		// recorded pick, so one this ask found no shim of reads it after it was
		// recorded, and one it did find has the shim put the newer ask first.
		if err := v.deps.Queue.ReviveForSettings(ctx, ws); err != nil {
			log.Error(opSetEffort, "the effort pick could not start the workspace's shim", dlog.Context{
				"effort": level.String(), "cause": err.Error(),
			})
			return fmt.Errorf("set effort on %q: start the shim: %w", ws, err)
		}
		log.Info(opSetEffort, "the workspace has no shim; the pick is kept and the shim started for it", dlog.Context{"effort": level.String()})
		return nil
	}
	if refusalArm(err) == ArmShimEffortNotLanded {
		// A later pick took this one's place, or the session ended first. The
		// record says which level the next start states; nothing failed.
		return nil
	}
	if err != nil {
		return err
	}
	if landed {
		log.Info(opSetEffort, "the effort change landed", dlog.Context{"effort": level.String()})
	}
	return nil
}

// pickEffort records LEVEL as WS's pick. With no session running, or one whose
// shim is gone, it is STAGED, so the level the last shim pushed no longer reads
// as the one in force; a live session's own stands until its switch lands.
func (v *verbs) pickEffort(ws ids.WorkspaceID, level conversationv1.AgentEffortLevel) error {
	if v.deps.Sessions.Live(ws) && v.deps.Sessions.Held(ws) {
		return v.deps.Topbar.SetPickedEffort(ws, level)
	}
	return v.deps.Topbar.StageEffort(ws, level)
}

// checkEffort refuses LEVEL for RECORD's workspace unless the model it runs
// under, or starts under next, is known to accept it.
func (v *verbs) checkEffort(ctx context.Context, log dlog.Logger, record workspacestate.Workspace, level conversationv1.AgentEffortLevel) error {
	support := v.deps.Cards.EffortSupport(record.ID)
	if !support.Known() {
		model, configDir, err := v.recordedModelOf(ctx, record)
		if err != nil {
			log.Error(opSetEffort, "the workspace's model could not be read to check the effort", dlog.Context{"effort": level.String(), "cause": err.Error()})
			return fmt.Errorf("check the effort of %q: %w", record.ID, err)
		}
		catalog, _, err := v.deps.DB.AccountModelCatalog(ctx, configDir)
		if err != nil {
			log.Error(opSetEffort, "the login's model catalog could not be read to check the effort", dlog.Context{"config_dir": configDir, "effort": level.String(), "cause": err.Error()})
			return fmt.Errorf("read the model catalog of login %q: %w", configDir, err)
		}
		support = effortlevel.SupportOf(catalog.GetOptions(), model)
		if !support.Known() {
			return refuseWith(log, "SetEffort", ArmEffortCapabilitiesUnknown,
				uncheckedEffort(level, configDir, model), false, modelField(map[string]any{}, model))
		}
	}
	if !support.Accepts(level) {
		return refuse(log, "SetEffort", ArmEffortNotSupported,
			fmt.Sprintf("the model accepts %v and never %v", support.Accepted(), level), false)
	}
	return nil
}

// recordedModelOf is the model RECORD's workspace runs under, and the login
// root it spends as: the model its session row records, a choice or what its
// session started under, else, for one no session ever ran in, the login's
// default. The model is empty for a session that recorded none, and for a fork
// not made yet, which continues its source under a model nobody recorded.
func (v *verbs) recordedModelOf(ctx context.Context, record workspacestate.Workspace) (model, configDir string, err error) {
	session, _, err := v.deps.DB.Session(ctx, record.ID)
	if err != nil {
		return "", "", fmt.Errorf("read the session record of %q: %w", record.ID, err)
	}
	configDir = spawnRootFor(v.deps.Accounts, record.Dir, session)
	if session.Model != "" || session.VendorSessionID != "" {
		return session.Model, configDir, nil
	}
	_, owed, err := v.deps.DB.PendingFork(ctx, record.ID)
	if err != nil {
		return "", "", fmt.Errorf("read the pending fork of %q: %w", record.ID, err)
	}
	if owed {
		return "", configDir, nil
	}
	model, err = loginDefaultModel(ctx, v.deps.DB, v.deps.Accounts, configDir)
	return model, configDir, err
}

// uncheckedEffort says why LEVEL cannot be checked on the login at CONFIGDIR:
// nothing states what MODEL accepts, or no model is recorded to look up.
func uncheckedEffort(level conversationv1.AgentEffortLevel, configDir, model string) string {
	if model == "" {
		return fmt.Sprintf("the effort %q cannot be checked: the model it would run on is not recorded", effortlevel.Word(level))
	}
	return fmt.Sprintf("the effort %q cannot be checked: no session on login %q has stated what the model %q accepts", effortlevel.Word(level), configDir, model)
}

// modelField adds MODEL to a refusal's FIELDS, left out while none is known:
// the arm's field is optional, and absence is the field's.
func modelField(fields map[string]any, model string) map[string]any {
	if model != "" {
		fields["model"] = model
	}
	return fields
}

// PickEffort asks the workspace's shim for LEVEL, which the caller has recorded
// as the pick, off the caller's goroutine, and answers the outcome: LANDED once
// the shim confirmed the level. TAKEBACK undoes the record; it runs whenever
// the session itself refuses the level, answered call or not.
//
// THE CALLER NEVER WAITS ON A TURN. The shim holds a switch asked mid-turn
// until that turn ends, which has no bound, so a call held for it was given up
// on, asked again, and cut by whichever daemon exited meanwhile (2026-12-24
// 08:33:50Z, one-go-listing). With a turn running, or one that opens while the
// shim is asked, the call is answered at once and the switch goes on under the
// fleet's lifetime, landing when the turn ends. A refusal that arrives only
// then is recorded at ERROR (SetEffort). A refusal with no turn running is the
// shim's prompt answer, and is the caller's.
func (f *Fleet) PickEffort(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID, level conversationv1.AgentEffortLevel, takeBack func() error) (landed bool, err error) {
	// NO WATCHER, NO TURN TO WAIT OUT: a nil channel leaves the outcome alone
	// to answer.
	var turnOpened <-chan struct{}
	if watcher, up := f.sessionWatcher(ws); up {
		turnOpened = watcher.TurnOpened()
	}
	outcome := make(chan error, 1)
	f.Detach(ws, func(life context.Context) {
		outcome <- takeBackRefused(f.SetEffort(life, log, ws, level), takeBack)
	})
	select {
	case err := <-outcome:
		return err == nil, err
	case <-turnOpened:
	case <-ctx.Done():
		return false, fmt.Errorf("set effort on %q: %w", ws, ctx.Err())
	}
	// AN ANSWER ALREADY IN IS THE CALLER'S, though a turn opened beside it.
	select {
	case err := <-outcome:
		return err == nil, err
	default:
	}
	log.Info(opSetEffort, "a turn is running; the pick is kept and the shim switches to it when the turn ends", dlog.Context{"effort": level.String()})
	return false, nil
}

// takeBackRefused runs TAKEBACK when ERR, an effort switch's outcome, is the
// session's own refusal of the level, and answers both failures. A switch that
// did not land was refused by nobody, so its pick stands.
func takeBackRefused(err error, takeBack func() error) error {
	if !refusedBySession(err) || refusalArm(err) == ArmShimEffortNotLanded {
		return err
	}
	return errors.Join(err, takeBack())
}

// SetEffort asks the workspace's shim for LEVEL and answers once the shim has
// confirmed it, which mid-turn is at the turn's end. The caller has recorded
// LEVEL as the pick first, and nothing is recorded here: a late answer would
// put an older pick back over a newer one. The level in effect reaches the
// strip by the shim's own effort_changed push.
func (f *Fleet) SetEffort(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID, level conversationv1.AgentEffortLevel) error {
	client, ok := f.Client(ws)
	if !ok {
		log.Info(opSetEffort, "the workspace has no session to set an effort on", dlog.Context{"effort": level.String()})
		return &ShimRefusal{Verb: "SetSessionEffort", Arm: ArmShimNoSession, Detail: "the workspace has no live session"}
	}
	_, err := applyEffort(ctx, client, level)
	if switchFoundNoShim(err) {
		// A SHIM GONE OR UNREACHABLE HOLDS NO SESSION TO SWITCH, the same
		// answer as no shim at all: one this daemon stood down or that died
		// (recorded where that is observed), or one whose socket could not be
		// dialed (recorded at ERROR by the shim client). The session that
		// replaces it comes up at the pick (recordedEffort). 2026-11-21
		// 12:56:28: a merge queue lead's shim, stood down by the rollout as
		// its effort was set, was recorded here at ERROR and the deploy's
		// check was never told.
		log.Info(opSetEffort, "the workspace's shim is gone or unreachable; it holds no session to set an effort on now", dlog.Context{
			"effort": level.String(), "cause": err.Error(),
		})
		return fmt.Errorf("set effort on %q: %w", ws, err)
	}
	if errors.Is(err, shimclient.ErrDetached) {
		// A SWITCH THE HANDOVER CUT IS NO REFUSAL: only this daemon's wait on
		// it ended. The shim, the successor's now, keeps a switch asked
		// mid-turn and applies it when the turn ends; the pick is on
		// record already (verbs.SetEffort, setLeadEffort), and the caller is
		// answered that the workspace moved (2026-12-24 05:40:58Z,
		// effort-survives-daemon-handover: recorded at ERROR, the pick lost).
		log.Info(opSetEffort, "the workspace moved to another daemon with the effort switch still waiting in its shim; the pick is kept", dlog.Context{
			"effort": level.String(), "cause": err.Error(),
		})
		return fmt.Errorf("set effort on %q: %w: %w", ws, bounce.ErrMovedAway, err)
	}
	if standdown.CutShort(ctx, err) {
		// A SWITCH ITS OWN CALLER ABANDONED IS NO REFUSAL: the shim answered
		// nothing (the daemon's exit, a cancelled request).
		log.Info(opSetEffort, "the effort switch was abandoned: its caller's context ended before the shim answered", dlog.Context{
			"effort": level.String(), "cause": err.Error(),
		})
		return fmt.Errorf("set effort on %q: %w", ws, err)
	}
	if refusedNoSession(err) {
		// A SHIM WITH NO SESSION YET (one prelaunched inert, one whose session
		// ended) is the same answer as no shim at all, which the caller turns
		// into a kept pick and a revived session (verbs.SetEffort); it is no
		// failure of the switch (2026-11-17 14:49:38, deploy-fixer: a deploy
		// check's pick met its replacement shim before its session started).
		log.Info(opSetEffort, "the workspace's shim holds no session yet to set an effort on", dlog.Context{
			"effort": level.String(), "cause": err.Error(),
		})
		return err
	}
	if refusalArm(err) == ArmEffortNotSupported {
		// THE SESSION'S MODEL TAKES NO SUCH LEVEL, which is a fact and no
		// failure: a standing check is switched to its level whatever model it
		// runs (setLeadEffort).
		log.Info(opSetEffort, "the session's model does not take the effort level", dlog.Context{
			"effort": level.String(), "cause": err.Error(),
		})
		return fmt.Errorf("set effort on %q: %w", ws, err)
	}
	if refusalArm(err) == ArmShimEffortNotLanded {
		// NOBODY REFUSED THE LEVEL: a later switch or a stand-down took its
		// place before the turn ended. The recorded pick stands.
		log.Info(opSetEffort, "the effort switch did not land on this shim; nothing refused it and the recorded pick stands", dlog.Context{
			"effort": level.String(), "cause": err.Error(),
		})
		return fmt.Errorf("set effort on %q: %w", ws, err)
	}
	if err != nil {
		log.Error(opSetEffort, "the shim did not switch the effort", dlog.Context{
			"effort": level.String(), "cause": err.Error(),
		})
		return fmt.Errorf("set effort on %q: %w", ws, err)
	}
	log.Info(opSetEffort, "the shim put the level in effect", dlog.Context{"effort": level.String()})
	return nil
}

// switchFoundNoShim reports whether ERR, an effort switch's failure, is the
// switch finding no shim to take it: the shim died or this daemon stood it
// down (shimGone), or its socket could not be dialed.
func switchFoundNoShim(err error) bool {
	return shimGone(err) || errors.Is(err, shimclient.ErrShimUnreachable)
}

// switchFoundNoSession reports whether ERR, an effort switch's failure, means
// no live session took it: none held, a shim with no session yet, or no shim
// to take it (switchFoundNoShim). A recorded pick then stands for the
// session's next start (recordedEffort).
func switchFoundNoSession(err error) bool {
	return refusedNoSession(err) || switchFoundNoShim(err)
}

// refusedBySession reports whether ERR, an effort switch's failure, is a live
// session's own refusal of the level. Every other failure leaves the pick for
// the session's next start.
func refusedBySession(err error) bool {
	arm := refusalArm(err)
	return arm != "" && !switchFoundNoSession(err)
}

// refusalArm is the arm of the shim's refusal in ERR's chain, "" for none.
func refusalArm(err error) string {
	var refusal *ShimRefusal
	if !errors.As(err, &refusal) {
		return ""
	}
	return refusal.Arm
}

// SwitchEffort switches WS's live session to LEVEL OFF THE CALLER'S
// GOROUTINE, under the fleet's lifetime (Detach), and answers at once. The
// caller has recorded LEVEL as the workspace's pick first, so every outcome
// leaves the session at it from its next start on.
//
// THE CALLER NEVER WAITS ON A TURN. The shim holds a switch asked mid-turn
// until that turn ends and answers only then (agent-shim engine/session.ts
// setSessionEffort, engine/boundary-change.ts), which has no bound: a deploy
// check's round that set its lead's effort waited on the lead's
// running turn for minutes (2026-11-21 13:55:20). The switch lands at the
// boundary, before the next turn, which is the turn a prompt queued behind
// the running one runs in.
//
// A REFUSAL IS LOUD, NEVER FATAL to the caller: it is recorded at ERROR
// (SetEffort). A switch that found no session, or that
// the daemon's exit cut, is recorded at INFO by SetEffort: the pick stands.
func (f *Fleet) SwitchEffort(log dlog.Logger, ws ids.WorkspaceID, level conversationv1.AgentEffortLevel) {
	f.Detach(ws, func(ctx context.Context) {
		err := f.SetEffort(ctx, log, ws, level)
		switch {
		case err == nil:
			log.Info(opSetEffort, "the effort switch landed", dlog.Context{"effort": level.String()})
		case switchFoundNoSession(err) || ctx.Err() != nil:
			log.Info(opSetEffort, "the effort switch found no session to take it; the pick stands for the session's next start", dlog.Context{"effort": level.String()})
		case errors.Is(err, bounce.ErrMovedAway):
			// SetEffort recorded the move and kept the pick.
		default:
			// SetEffort recorded what became of the switch, its one ownership point.
		}
	})
}

// recordedEffort is the effort the user picked for WS, which a start of its
// session states (startSessionRequest), nil when they picked none, and when the
// read of it began.
//
// IT IS READ FROM THE STORE, never from this daemon's topbar: a pick made on an
// older daemon while this one was already up is in the store alone.
//
// THE START CARRIES IT, so nothing is owed once the session is up. It used to
// be put back by a SetSessionEffort after the start answered, and a daemon that
// handed the workspace over between the two never sent it (2026-12-24 03:47:27Z,
// perf-switching: high fell to medium).
func (f *Fleet) recordedEffort(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID) (*conversationv1.AgentEffortLevel, time.Time, error) {
	began := f.now()
	recorded, _, err := f.deps.DB.WorkspaceSelections(ctx, ws)
	if err != nil {
		log.Error(opSetEffort, "the picked effort could not be read; the session was not started", dlog.Context{"cause": err.Error()})
		return nil, time.Time{}, fmt.Errorf("read the picked effort of %q: %w", ws, err)
	}
	if recorded.Effort == conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
		return nil, began, nil
	}
	return recorded.Effort.Enum(), began, nil
}

// shimclientEffort is the slice of the shim client an effort change uses.
type shimclientEffort interface {
	SetSessionEffort(ctx context.Context, req *shimv1.SetSessionEffortRequest) (*shimv1.SetSessionEffortResponse, error)
	StandingDown() bool
}

// applyEffort sends one SetSessionEffort and answers the level now in effect,
// or the shim's typed refusal.
//
// A refusal from a shim this daemon is standing down is the stand-down
// (shimRefused); the pick, recorded first, stands for the replacement
// (recordedEffort).
func applyEffort(ctx context.Context, client shimclientEffort, level conversationv1.AgentEffortLevel) (conversationv1.AgentEffortLevel, error) {
	response, err := client.SetSessionEffort(ctx, &shimv1.SetSessionEffortRequest{Effort: level})
	if err != nil {
		return conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED, err
	}
	if failure := response.GetFailure(); failure != nil {
		return conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED,
			shimRefused(client, "SetSessionEffort", setEffortArm(failure), failure.GetDetail())
	}
	effective := response.GetSuccess().GetEffortChanged().GetEffectiveEffort()
	if effective == conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
		// The contract: never UNSPECIFIED. A success that states no level is a
		// broken shim, and a level nobody confirmed is never drawn.
		return effective, fmt.Errorf("the shim answered SetSessionEffort success with no level in effect (response %v)", response)
	}
	return effective, nil
}

// setEffortArm names a SetSessionEffort refusal's arm.
func setEffortArm(failure *shimv1.SetSessionEffortFailure) string {
	switch {
	case failure.GetNotSupported() != nil:
		return ArmEffortNotSupported
	case failure.GetNoSession() != nil:
		return ArmShimNoSession
	case failure.GetVendorRefused() != nil:
		return "vendor_refused"
	case failure.GetNotLanded() != nil:
		return ArmShimEffortNotLanded
	default:
		return ArmShimUnspecified
	}
}

// publishEffortSettings reads what the session's config root persists for the
// effort level and states it to the topbar: the selector's current level
// before any pick. Run at registration and on every account switch, because
// the root decides which settings file the vendor reads.
//
// AN UNREADABLE FILE IS STATED, NOT FATAL. The vendor itself skips a settings
// file it cannot parse, so the session still runs; the daemon logs the cause
// and states the root as naming no level.
func (v *verbs) publishEffortSettings(log dlog.Logger, facts viewFacts, record workspacestate.Workspace, configDir string) {
	settings, err := facts.effortSettings(configDir)
	if err != nil {
		log.Error(opEffortSettings, "the config root's settings file could not be read for its effort level", dlog.Context{
			dlog.KeyWorkspaceID: string(record.ID), "config_dir": configDir, "cause": err.Error(),
		})
		settings = claudesettings.Effort{Path: settings.Path}
	}
	log.Info(opEffortSettings, "read the config root's persisted effort level", dlog.Context{
		dlog.KeyWorkspaceID:   string(record.ID),
		"path":                settings.Path,
		"effort_level":        effortlevel.Word(settings.Default),
		"model_settings_keys": len(settings.PerModel),
		"env_effort_level":    effortlevel.Word(settings.Env),
		"env_effort_unset":    settings.EnvUnset,
	})
	v.deps.Topbar.SetEffortSettings(record.ID, settings)
}
