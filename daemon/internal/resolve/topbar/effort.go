package topbar

import (
	"context"
	"fmt"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/claudesettings"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/effortlevel"
	"zettel/daemon/internal/ids"
)

// THE EFFORT SELECTOR (topbar.proto TopbarEffortSelector; design record
// 2026-10-02 decision 2).
//
// THE CURRENT LEVEL IS ALWAYS A KNOWN LEVEL, never a placeholder. THE VENDOR'S
// PUSH IS THE AUTHORITY (SessionUpdate.effort_changed, owner ruling
// 2026-10-02): the level its next request sends, its own defaults, clamps and
// downgrades applied. Before the session's first push the picked level
// stands, and before that the level the session's config
// root persists (claudesettings). When none states one the selector is ABSENT
// and the record says why: drawing a guess as the level in force is exactly
// what the ruling forbids.

// The sources a current level is named by in the record, beside the settings
// read's own (claudesettings.Source).
const (
	// effortSourcePushed is the vendor's own statement, pushed by the shim.
	effortSourcePushed = "vendor_push"
	// effortSourcePicked is the level the user picked.
	effortSourcePicked = "set_effort"
)

// SetEffortSettings installs what the session's config root persists for the
// effort level, read at workspace initialization and on every account switch.
func (r *resolver) SetEffortSettings(ws ids.WorkspaceID, settings claudesettings.Effort) {
	r.mutate(ws, "daemon.topbar.set_effort_settings", "the topbar took the config root's effort settings",
		dlog.Context{
			"path":                settings.Path,
			"effort_level":        settings.Default.String(),
			"model_settings_keys": len(settings.PerModel),
		},
		func(s *wsState) { s.effortSettings = settings })
}

// SetPickedEffort records LEVEL as the workspace's picked effort, which every
// later start of its session states.
func (r *resolver) SetPickedEffort(ws ids.WorkspaceID, level conversationv1.AgentEffortLevel) error {
	return r.recordPick(ws, level, func() {
		r.mutate(ws, "daemon.topbar.set_picked_effort", "the topbar took the picked effort level",
			dlog.Context{"effort": level.String()},
			func(s *wsState) { s.pickedEffort = level })
	})
}

// StageEffort records LEVEL as the pick of a workspace NO SESSION RUNS IN: its
// next session starts at it. The level the last shim pushed is dropped with the
// same change, since it is that shim's and not the next one's, so the strip and
// a status read state the level the workspace will run at.
func (r *resolver) StageEffort(ws ids.WorkspaceID, level conversationv1.AgentEffortLevel) error {
	return r.recordPick(ws, level, func() {
		r.mutate(ws, "daemon.topbar.stage_effort", "the topbar took the effort level the next session starts at",
			dlog.Context{"effort": level.String()},
			func(s *wsState) {
				s.pushedEffort = conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED
				s.pickedEffort = level
			})
	})
}

// recordPick writes LEVEL to the store as WS's pick and then has DRAW put it on
// the strip. The store is written first, under pickMu, so a seed read beside it
// (seedSelections) never puts the pick it replaced back on the strip. A pick
// the store did not take leaves the strip as it was.
func (r *resolver) recordPick(ws ids.WorkspaceID, level conversationv1.AgentEffortLevel, draw func()) error {
	r.pickMu.Lock()
	defer r.pickMu.Unlock()
	if err := r.remember(ws, "effort", func(ctx context.Context, st SelectionStore) error { return st.PutWorkspaceEffort(ctx, ws, level) }); err != nil {
		return fmt.Errorf("record the effort picked for %q: %w", ws, err)
	}
	draw()
	return nil
}

// RetractPickedEffort puts the workspace's pick back to PREVIOUS, UNSPECIFIED
// being none, when it is still REFUSED, the level the vendor refused.
func (r *resolver) RetractPickedEffort(ws ids.WorkspaceID, refused, previous conversationv1.AgentEffortLevel) error {
	r.pickMu.Lock()
	defer r.pickMu.Unlock()
	if err := r.remember(ws, "effort", func(ctx context.Context, st SelectionStore) error {
		return st.RetractWorkspaceEffort(ctx, ws, refused, previous)
	}); err != nil {
		return fmt.Errorf("take back the refused effort of %q: %w", ws, err)
	}
	r.mutate(ws, "daemon.topbar.retract_picked_effort", "the topbar put the pick before the refused one back",
		dlog.Context{"refused": refused.String(), "previous": previous.String()},
		func(s *wsState) {
			if s.pickedEffort == refused {
				s.pickedEffort = previous
			}
		})
	return nil
}

// EffortSupport answers which levels the selected model accepts, not known
// when its capabilities were never stated, no model is selected yet, or a
// standing cold gate withholds the controls. SetEffort validates against it.
func (r *resolver) EffortSupport(ws ids.WorkspaceID) effortlevel.Support {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.stateLocked(ws)
	if s.controlsWithheld() {
		return effortlevel.Support{}
	}
	return effortlevel.OptionSupport(selectedOption(s))
}

// EffortInForce answers the level the workspace runs at, or the one its next
// session starts at, false when none is known. MODEL is the model the
// workspace is recorded under, read only while no session has stated its own.
//
// THE SELECTOR'S RULE HOLDS HERE TOO: a level the model is known not to accept
// is not in force. While nothing is known of the model, only a level the
// vendor pushed or a pick put in force is answered, never the settings' one.
func (r *resolver) EffortInForce(ws ids.WorkspaceID, model string) (conversationv1.AgentEffortLevel, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.stateLocked(ws)
	if s.model != "" {
		model = s.model
	}
	level, source := effortCurrentOn(s, model)
	support := effortlevel.SupportOf(s.catalog, model)
	stated := source == effortSourcePushed || source == effortSourcePicked
	if support.Accepts(level) || (!support.Known() && stated) {
		return level, true
	}
	return conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED, false
}

// selectedOption is the catalog row the session's model is, nil when no row is.
func selectedOption(s *wsState) *conversationv1.ModelOption {
	return effortlevel.Option(s.catalog, s.model)
}

// effortCurrent is the level in force and where it was read from: the
// vendor's push, else the pick, else the config root's persisted level for the
// session's model.
func effortCurrent(s *wsState) (conversationv1.AgentEffortLevel, string) {
	return effortCurrentOn(s, s.model)
}

// effortCurrentOn is effortCurrent for a workspace running MODEL. The settings
// key a model's own level by its canonical name, so an alias ("opus") is looked
// up by the model the catalog says it resolves to as well.
func effortCurrentOn(s *wsState, model string) (conversationv1.AgentEffortLevel, string) {
	if s.pushedEffort != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
		return s.pushedEffort, effortSourcePushed
	}
	if s.pickedEffort != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
		return s.pickedEffort, effortSourcePicked
	}
	level, source := s.effortSettings.For(model)
	if resolved := effortlevel.Option(s.catalog, model).GetCapabilities().GetResolvedModel().GetName(); resolved != "" && source != claudesettings.SourceModelSettings {
		level, source = s.effortSettings.For(resolved)
	}
	return level, string(source)
}

// effortSelector renders the selector, or nil while it has nothing true to
// show: no session, a model whose capabilities were never stated, or a model
// that takes a level with no level known to be in force.
func effortSelector(s *wsState) *frontendv1.TopbarEffortSelector {
	option := selectedOption(s)
	if option.GetCapabilities().GetEffortUnsupported() != nil {
		return &frontendv1.TopbarEffortSelector{
			Support: &frontendv1.TopbarEffortSelector_Unsupported{Unsupported: &frontendv1.TopbarEffortSelectorUnsupported{}},
		}
	}
	support := effortlevel.OptionSupport(option)
	current, _ := effortCurrent(s)
	if !support.Accepts(current) {
		return nil
	}
	options := make([]*frontendv1.TopbarEffortOption, 0, len(support.Accepted()))
	for _, level := range support.Accepted() {
		options = append(options, effortOption(level))
	}
	return &frontendv1.TopbarEffortSelector{
		Support: &frontendv1.TopbarEffortSelector_Supported{Supported: &frontendv1.TopbarEffortSelectorSupported{
			Current: effortOption(current),
			Options: options,
		}},
	}
}

// effortOption is one level as the selector offers it.
func effortOption(level conversationv1.AgentEffortLevel) *frontendv1.TopbarEffortOption {
	return &frontendv1.TopbarEffortOption{Level: level, DisplayName: effortDisplayName(level)}
}

// effortDisplayName is the vendor's own spelling of a level ("medium"), the
// word its /effort command takes.
func effortDisplayName(level conversationv1.AgentEffortLevel) string {
	return effortlevel.Word(level)
}

// effortStanding is what the selector states and why, for the edge record: a
// change in it is what a reader asking "why does the selector show this" needs.
func effortStanding(s *wsState) string {
	option := selectedOption(s)
	switch {
	case option.GetCapabilities().GetEffortUnsupported() != nil:
		return "unsupported"
	case option.GetCapabilities().GetEffortSupported() == nil:
		return "capabilities_unstated"
	}
	level, source := effortCurrent(s)
	if level == conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
		return "level_unknown:" + source
	}
	if !effortlevel.OptionSupport(option).Accepts(level) {
		return "level_not_accepted:" + effortDisplayName(level) + ":" + source
	}
	return effortDisplayName(level) + ":" + source
}
