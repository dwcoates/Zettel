package viewapi

import (
	"fmt"
)

// NeighborWay is which neighbor of an entry's node EntryNeighbor finds.
type NeighborWay int

const (
	// NeighborNext is the node a line opened below the entry answers: the
	// node's next sibling, else its parent's next sibling, and so on up.
	NeighborNext NeighborWay = iota
	// NeighborPrevious is the node a line opened above the entry answers:
	// the node's previous sibling, else its parent. The first root has none.
	NeighborPrevious
	// NeighborFollowing is the node the entry answers once it steps on (C-i):
	// the node read after it, its first child, else what NeighborNext names.
	NeighborFollowing
	// NeighborEnclosing is the node the entry answers once it steps out (C-o):
	// the node's parent, else its previous sibling. The first root has none.
	NeighborEnclosing
)

func (w NeighborWay) String() string {
	switch w {
	case NeighborNext:
		return "next"
	case NeighborPrevious:
		return "previous"
	case NeighborFollowing:
		return "following"
	case NeighborEnclosing:
		return "enclosing"
	}
	panic(fmt.Sprintf("feed: NeighborWay %d names no way", int(w)))
}
