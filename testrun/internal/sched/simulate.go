package sched

import (
	"container/heap"
	"fmt"
)

// Simulate runs the Queue's policy on capacity with every unit taking exactly
// its estimate and using exactly its expected cores, and returns the predicted
// makespan. It assumes every unit succeeds.
func Simulate(units []Unit, capacity Capacity) (float64, error) {
	if capacity.Size <= 0 {
		return 0, fmt.Errorf("sched: simulate needs some capacity, got %v", capacity.Size)
	}
	if capacity.Seats {
		if err := CheckWidths(units, int(capacity.Size)); err != nil {
			return 0, err
		}
	}
	q, err := NewQueue(units, capacity)
	if err != nil {
		return 0, err
	}
	running := &endHeap{}
	now := 0.0
	seated := 0
	// Every pick reads what runs now, from the one slice: a run asks for one a
	// unit started and one a unit ended.
	var held []Holding
	next := func() (Unit, bool) {
		if capacity.Seats {
			return q.Next(int(capacity.Size) - seated)
		}
		held = held[:0]
		for _, e := range *running {
			held = append(held, Holding{Cores: e.cores, Ends: e.at})
		}
		u, _, ok := q.Pick(Room{Budget: capacity.Size, Held: held}, now)
		return u, ok
	}
	for {
		for {
			u, ok := next()
			if !ok {
				break
			}
			seated += u.Width()
			heap.Push(running, ending{at: now + u.Est, id: u.ID, width: u.Width(), cores: u.Cost()})
		}
		if running.Len() == 0 {
			break
		}
		e := heap.Pop(running).(ending)
		now = e.at
		seated -= e.width
		q.Done(e.id, true)
	}
	if p := q.Pending(); p != 0 {
		return 0, fmt.Errorf("sched: simulation stalled with %d units never ready", p)
	}
	return now, nil
}

type ending struct {
	at    float64
	id    string
	width int
	cores float64
}

type endHeap []ending

func (h endHeap) Len() int { return len(h) }
func (h endHeap) Less(i, j int) bool {
	if h[i].at != h[j].at {
		return h[i].at < h[j].at
	}
	return h[i].id < h[j].id
}
func (h endHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *endHeap) Push(x any)   { *h = append(*h, x.(ending)) }
func (h *endHeap) Pop() any {
	old := *h
	e := old[len(old)-1]
	*h = old[:len(old)-1]
	return e
}
