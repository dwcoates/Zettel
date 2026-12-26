package sessionapi

// Pointers is how far each of a watcher's watches brought the daemon: what a
// successor watcher's opens state, so its opening pages carry only what was
// first written since, and its watches also what was updated since (Held).
type Pointers struct {
	// Main is what is held of the MAIN agent's watch, empty when that watch was
	// never served anything.
	Main Held
	// Agents is what is held of every other watched agent, keyed by
	// AgentId.value. An agent with no key was never served anything.
	Agents map[string]Held
}

// Clone copies the pointer map so a caller's later writes never reach a
// watcher's own state, and so a watcher's snapshot never aliases its map.
func (p Pointers) Clone() Pointers {
	out := Pointers{Main: p.Main, Agents: make(map[string]Held, len(p.Agents))}
	for id, held := range p.Agents {
		if !held.Empty() {
			out.Agents[id] = held
		}
	}
	return out
}
