package topbar

import (
	"zettel/shared/ids"
)

// ContextTokens implements Resolver: the figure the chip resolves from.
func (r *resolver) ContextTokens(ws ids.WorkspaceID) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return contextTokens(r.stateLocked(ws))
}

// BindContextTokens implements Resolver: it installs the sink and states every
// workspace's current figure to it, so a row drawn before the bind is caught up.
func (r *resolver) BindContextTokens(sink ContextTokensSink) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.contextSink = sink
	for ws, s := range r.states {
		sink(ws, contextTokens(s))
	}
}
