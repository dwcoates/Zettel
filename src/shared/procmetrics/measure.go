package procmetrics

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// measurement is one sample's usage reads of the classified processes.
//
// A PARENT'S FIGURE AND ITS CHILDREN'S AGREE ON WHO WAS REAPED. The kernel
// adds a child's CPU to its parent the moment the parent reaps it, and the
// processes are read one by one, so a child reaped between two reads could be
// in both figures or in neither. Every parent's figure kept here was therefore
// read while every child kept beside it was still unreaped (each was found
// here after it), and after every child that left was gone (a child found
// gone has its parent read again). What a parent's reaped-children time holds
// is then exactly the children that left. It takes a pid not to be reused
// between a process's identity read and its usage read, milliseconds apart: a
// successful usage read is not checked against the process that was listed.
type measurement struct {
	reader Reader
	ids    map[int]Identity
	groups map[int]Group
	// before are the processes the last sample found unreadable.
	before map[int]bool
	// children are the classified processes below each classified one.
	children map[int][]int
	visited  map[int]bool

	// live is every process measured.
	live map[int]pidState
	// gone are the processes that left after the listing.
	gone map[int]bool
	// unreadable are the processes still here whose usage could not be read
	// because they were exiting.
	unreadable map[int]bool
	// err is a usage read that failed though its process is not exiting.
	err error
	// fdsErr is a descriptor list the kernel refused of a process still
	// running.
	fdsErr error
}

// measure reads the usage of every process in groups; ids are the identities
// they were classified by, all read before. ungrouped are processes
// only an earlier sample put in a group: they are not measured, but one that
// is reaped has its parent read again. before are the processes
// the last sample found unreadable. The end of ctx ends the reads, and what
// was measured by then is partial: the caller folds none of it in.
func measure(ctx context.Context, reader Reader, ids map[int]Identity, groups map[int]Group, ungrouped []Identity, before map[int]bool) measurement {
	m := measurement{
		reader: reader, ids: maps.Clone(ids), groups: groups, before: before,
		children: map[int][]int{}, visited: make(map[int]bool, len(groups)),
		live: make(map[int]pidState, len(groups)), gone: map[int]bool{}, unreadable: map[int]bool{},
	}
	pids := make([]int, 0, len(groups)+len(ungrouped))
	for pid := range groups {
		pids = append(pids, pid)
	}
	for _, id := range ungrouped {
		m.ids[id.PID] = id
		pids = append(pids, id.PID)
	}
	slices.Sort(pids)
	var tops []int
	for _, pid := range pids {
		parent := m.ids[pid].PPID
		if _, classified := groups[parent]; classified {
			m.children[parent] = append(m.children[parent], pid)
		} else {
			tops = append(tops, pid)
		}
	}
	// A pid reused while the table was read can close a loop of parents that
	// no top leads to; its processes are read last.
	for _, pid := range append(tops, pids...) {
		m.tree(ctx, pid)
	}
	return m
}

// tree measures pid and everything below it, and answers whether pid is still
// here. Once ctx has ended it reads nothing more.
func (m *measurement) tree(ctx context.Context, pid int) bool {
	if m.visited[pid] || ctx.Err() != nil {
		return !m.gone[pid]
	}
	m.visited[pid] = true
	here := m.read(pid)
	children, lost := m.children[pid], false
	for _, child := range children {
		lost = !m.tree(ctx, child) || lost
	}
	for here && lost && ctx.Err() == nil {
		lost = false
		here = m.read(pid)
		for _, child := range children {
			if !m.gone[child] && !m.stillHere(child) {
				m.leave(child)
				lost = true
			}
		}
	}
	if !here {
		m.leave(pid)
	}
	return here
}

// read reads pid's usage and answers whether it is still here. A failed read
// of a process that left meanwhile is no failure. The kernel need not answer
// ESRCH for one (a process mid-exit answered EPERM, 2026-10-22), so the
// process is asked for again: reaped, or replaced by another under its pid, it
// left; exiting, it is read at the next sample; still running, or exiting for
// two samples, the failure is recorded. Of a process in no group, only
// whether it left is read.
func (m *measurement) read(pid int) bool {
	was := m.ids[pid]
	if _, classified := m.groups[pid]; !classified {
		return m.stillHere(pid)
	}
	usage, err := m.reader.Usage(pid)
	if err == nil {
		state := pidState{group: m.groups[pid], start: was.StartUnixMicros, usage: usage, exited: was.Exited}
		m.readFDs(pid, &state)
		m.live[pid] = state
		return true
	}
	delete(m.live, pid)
	now, idErr := m.reader.Identity(pid)
	switch {
	case left(was, now, idErr):
		return false
	case idErr == nil && !m.before[pid] && (now.Exited || errors.Is(err, ErrGone)):
		m.unreadable[pid] = true
	default:
		m.err = fmt.Errorf("procmetrics: pid %d is still here and its usage cannot be read: %w", pid, err)
	}
	return true
}

// readFDs reads how many descriptors a measured process holds into state. An
// exited one holds none, and a list refused because the process left or is
// exiting is no failure.
func (m *measurement) readFDs(pid int, state *pidState) {
	if state.exited {
		return
	}
	fds, err := m.reader.OpenFDs(pid)
	if err == nil {
		state.fds = fds
		return
	}
	if errors.Is(err, ErrGone) {
		return
	}
	now, idErr := m.reader.Identity(pid)
	if left(m.ids[pid], now, idErr) || idErr == nil && now.Exited {
		return
	}
	state.fdsUnread = true
	m.fdsErr = fmt.Errorf("procmetrics: pid %d is still here and its descriptors cannot be listed: %w", pid, err)
}

// stillHere answers whether pid is still the process that was listed, exited
// or not. A read the kernel refuses says that it is: only a process that is
// there can be refused.
func (m *measurement) stillHere(pid int) bool {
	now, err := m.reader.Identity(pid)
	return !left(m.ids[pid], now, err)
}

// left answers whether the process listed as was has left, given what reading
// its pid's identity answers now.
func left(was, now Identity, err error) bool {
	return errors.Is(err, ErrGone) || err == nil && now.StartUnixMicros != was.StartUnixMicros
}

// leave drops pid, and every process below it that left before it or with it:
// what those used is in pid's own last figure, or its parent's.
func (m *measurement) leave(pid int) {
	m.gone[pid] = true
	delete(m.live, pid)
	for _, child := range m.children[pid] {
		if m.visited[child] && !m.gone[child] && !m.stillHere(child) {
			m.leave(child)
		}
	}
}
