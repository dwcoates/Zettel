package reuse

import (
	"errors"
	"os/exec"
	"regexp"
)

// TreeFaultError is a listing the go command refused because of what the
// tree itself holds (a go.mod its imports outgrew, an import of a package that
// is not there): the tree's author fixes it, and nothing of the runner or its
// host failed.
type TreeFaultError struct{ Err error }

func (e *TreeFaultError) Error() string { return e.Err.Error() }
func (e *TreeFaultError) Unwrap() error { return e.Err }

// treeFaultSaid is err, which tells the go command's report why, as a
// TreeFaultError when why names the tree's own fault.
func treeFaultSaid(why string, err error) error {
	if !goTreeFaults.MatchString(why) {
		return err
	}
	return &TreeFaultError{Err: err}
}

// goTreeFaults are the go command's own words for a tree it cannot list. The
// go command exits 1 for a host's failure too (a module it could not
// download), so only a report named here is the tree's.
var goTreeFaults = regexp.MustCompile(`(?m)` +
	`updates to go\.(mod|sum) needed` +
	`|missing go\.sum entry` +
	`|errors parsing \S*go\.mod:` +
	`|no required module provides package ` +
	`|replacement directory \S+ does not exist` +
	// Zettel's own module paths have no dot, so the go command reports a
	// missing package of one as missing from the standard library.
	`|package zettel/\S+ is not in std` +
	// In the workspace the go command finds the module such a package would be
	// of, and says it is not there; a module go.work lacks matches no pattern.
	`|but does not contain package ` +
	`|does not contain modules listed in go\.work` +
	`|import cycle not allowed` +
	`|found packages \S+ \(\S+\) and \S+ \(\S+\) in `)

// asTreeFault is err, the failure of a go listing, as a TreeFaultError when
// the go command ran to its end and its report names the tree's own fault. A
// listing cut off at its bound, or never started, is never one.
func asTreeFault(err error) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !exit.Exited() {
		return err
	}
	return treeFaultSaid(err.Error(), err)
}

// OnlyTreeFaults answers whether every failure err joins is the tree's own
// (TreeFaultError). One failure of the runner's or the host's beside them
// makes the whole not the tree's, so it is never hidden behind them.
func OnlyTreeFaults(err error) bool {
	if err == nil {
		return false
	}
	// Each level is unwrapped by hand: errors.As would stop at the first match
	// and pass over a failure joined beside it.
	if _, ok := err.(*TreeFaultError); ok {
		return true
	}
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		joined := e.Unwrap()
		for _, each := range joined {
			if !OnlyTreeFaults(each) {
				return false
			}
		}
		return len(joined) > 0
	case interface{ Unwrap() error }:
		return OnlyTreeFaults(e.Unwrap())
	}
	return false
}
