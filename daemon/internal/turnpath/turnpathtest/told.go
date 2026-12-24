package turnpathtest

import (
	"sync"

	"zettel/daemon/internal/ids"
)

// Told is every edge the turn path told a component outside it, in the order
// it was told, by the component and its method ("CacheKeeper.SessionUp",
// "Deps.TurnEnded"). It is safe for concurrent use.
type Told struct {
	mu    sync.Mutex
	edges []telling
}

// telling is one edge told: to whom, about which workspace ("" for none), and
// what the edge carried.
type telling struct {
	edge string
	ws   ids.WorkspaceID
	said any
}

// note records one edge.
func (t *Told) note(edge string, ws ids.WorkspaceID, said any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.edges = append(t.edges, telling{edge: edge, ws: ws, said: said})
}

// Of answers what each telling of EDGE about WS carried, oldest first. An edge
// about no workspace is asked for with "".
func (t *Told) Of(edge string, ws ids.WorkspaceID) []any {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []any
	for _, e := range t.edges {
		if e.edge == edge && e.ws == ws {
			out = append(out, e.said)
		}
	}
	return out
}

// Count is how many times EDGE was told about WS.
func (t *Told) Count(edge string, ws ids.WorkspaceID) int { return len(t.Of(edge, ws)) }
