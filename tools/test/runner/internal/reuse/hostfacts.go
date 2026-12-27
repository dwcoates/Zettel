package reuse

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"slices"
	"strings"

	"zettel/testrun/internal/command"
	"zettel/testrun/internal/confine"
	"zettel/testrun/roster"
)

// hostEntryPrefix is how a manifest names a key's host fact.
const hostEntryPrefix = "@host "

// HostFactError is a host fact a unit declares that could not be read. It is
// that suite's defect, or the host's for it alone, so a run fails the suite and
// goes on, as it does for a MissingInputError.
type HostFactError struct {
	Suite, Fact string
	Err         error
}

func (e *HostFactError) Error() string {
	return fmt.Sprintf("reuse: %s's host fact %q: %v", e.Suite, e.Fact, e.Err)
}

func (e *HostFactError) Unwrap() error { return e.Err }

func (e *HostFactError) suiteDefect() {}

// hostFacts answers every host fact unit of s declares, by name. A unit that
// declares none asks nothing.
func hostFacts(d Deps, s roster.Suite, unit string) (map[string]string, error) {
	declared := s.Reuse.HostFacts[unit]
	if len(declared) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(declared))
	for _, f := range declared {
		v, err := d.HostFact(f)
		if err != nil {
			return nil, &HostFactError{Suite: s.Name, Fact: f.Name, Err: err}
		}
		out[f.Name] = v
	}
	return out, nil
}

// hostFactsDesc spells what the host facts of unit of s ask, by name: each
// fact's command, and the variables it reads, which the unit is given too. A
// key holds a fact's answer (Facts.Host), and an answer stands only for the
// question it was given to: another command may print the same text, and a
// unit no longer given a variable may end otherwise. "" for a unit that
// declares none.
func hostFactsDesc(s roster.Suite, unit string) string {
	facts := slices.Clone(s.Reuse.HostFacts[unit])
	slices.SortFunc(facts, func(a, b roster.HostFact) int { return strings.Compare(a.Name, b.Name) })
	var out strings.Builder
	for _, f := range facts {
		fmt.Fprintf(&out, " fact=%q asks=%q env=%q", f.Name, f.Command, slices.Sorted(slices.Values(f.Env)))
	}
	return out.String()
}

// hostFactEnv spells the variables the host facts of unit of s read as
// environment entries, for the confine line to keep (ConfineCommand reads
// their names alone).
func hostFactEnv(s roster.Suite, unit string) []string {
	if s.Reuse == nil {
		return nil
	}
	var out []string
	for _, f := range s.Reuse.HostFacts[unit] {
		for _, name := range f.Env {
			out = append(out, name+"=")
		}
	}
	return out
}

// execHostFact answers a host fact by running its command at repo's root: the
// SHA-256 of what it prints, never the text itself, which may name a person
// and would otherwise reach the pass store. A command that prints nothing
// answers nothing, so it is an error. The command runs in the environment the
// unit gets, with the variables the fact declares, as a tool's version is asked
// (execTool).
func execHostFact(repo string) func(roster.HostFact) (string, error) {
	return func(f roster.HostFact) (string, error) {
		declared := make(map[string]bool, len(f.Env))
		for _, name := range f.Env {
			declared[name] = true
		}
		out, err := command.Output(command.Call{
			What: "read the host fact " + f.Name, Limit: hostFactLimit, Dir: repo, Env: confine.ConfinedEnv(os.Environ(), declared), Name: f.Command[0], Args: f.Command[1:],
		})
		if err != nil {
			return "", err
		}
		if len(bytes.TrimSpace(out)) == 0 {
			return "", fmt.Errorf("%s printed nothing", command.Line(f.Command[0], f.Command[1:]))
		}
		sum := sha256.Sum256(out)
		return hex.EncodeToString(sum[:]), nil
	}
}
