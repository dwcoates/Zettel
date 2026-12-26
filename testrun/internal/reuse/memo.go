package reuse

import (
	"maps"
	"sync"
)

// memo holds each key's answer from the first read of it that succeeded.
// Callers asking for one key at once share one read: the first reads while
// the others wait for its answer. A FAILED READ IS NOT KEPT: its caller gets
// the error, and the next to ask, one that waited included, reads again. A
// read may ask other memos, never its own key.
type memo[K comparable, V any] struct {
	mu    sync.Mutex
	cells map[K]*memoCell[V]
}

type memoCell[V any] struct {
	mu   sync.Mutex
	done bool
	v    V
}

func newMemo[K comparable, V any]() *memo[K, V] { return &memo[K, V]{cells: map[K]*memoCell[V]{}} }

// each calls do with every answer the memo holds, in no order.
func (m *memo[K, V]) each(do func(k K, v V)) {
	m.mu.Lock()
	cells := maps.Clone(m.cells)
	m.mu.Unlock()
	for k, c := range cells {
		c.mu.Lock()
		v, done := c.v, c.done
		c.mu.Unlock()
		if done {
			do(k, v)
		}
	}
}

// get answers k's value, from read when no read of it has succeeded yet.
func (m *memo[K, V]) get(k K, read func() (V, error)) (V, error) {
	m.mu.Lock()
	c, ok := m.cells[k]
	if !ok {
		c = &memoCell[V]{}
		m.cells[k] = c
	}
	m.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done {
		return c.v, nil
	}
	v, err := read()
	if err != nil {
		var zero V
		return zero, err
	}
	c.v, c.done = v, true
	return v, nil
}
