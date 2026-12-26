package topbar

import (
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/ids"
)

// sharedColumns is S's shared columns, the one place each is computed.
func sharedColumns(s *wsState) SharedColumns {
	return SharedColumns{
		Title:  titleText(s),
		Tokens: contextChipText(s),
		Model:  selectedModel(s).GetDisplayName(),
	}
}

// selectedModel is the model selector's selection, nil while no model is in
// force. A model the catalog does not carry is still the selection, served as
// an option of its own (modelSelector).
func selectedModel(s *wsState) *conversationv1.ModelOption {
	if s.model == "" {
		return nil
	}
	for _, option := range s.catalog {
		if option.GetModel().GetName() == s.model {
			return option
		}
	}
	return &conversationv1.ModelOption{
		Model:       &conversationv1.AgentModel{Name: s.model},
		DisplayName: s.model,
	}
}

// SharedColumnsSink is told a workspace's shared columns after each fact the
// strip takes, in the order the facts were taken. It is called under the
// resolver's lock, and must neither block nor call back into it.
type SharedColumnsSink func(ws ids.WorkspaceID, columns SharedColumns)

// BindSharedColumns implements Resolver: it installs the sink and states
// every workspace's current columns to it, so a row drawn before the bind is
// caught up.
func (r *resolver) BindSharedColumns(sink SharedColumnsSink) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sharedColumns = sink
	for ws, s := range r.states {
		sink(ws, sharedColumns(s))
	}
}

// tellSinksLocked states S's facts to every bound sink. Called under the
// lock by every mutation, so each sink sees the facts in the order taken.
func (r *resolver) tellSinksLocked(ws ids.WorkspaceID, s *wsState) {
	if r.contextFill != nil {
		r.contextFill(ws, contextTokens(s), windowFill(s))
	}
	if r.sharedColumns != nil {
		r.sharedColumns(ws, sharedColumns(s))
	}
}
