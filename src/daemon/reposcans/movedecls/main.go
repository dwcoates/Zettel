// Command movedecls moves top-level declarations between the packages of the
// daemon module, so a split of a large package is made again from the latest
// master rather than rebased.
//
// Usage, from src/daemon/reposcans:
//
//	go run ./movedecls -module .. -spec SPEC [-moves MOVES]
//	go run ./movedecls -module .. -repoint internal/wsm -in internal/drain,internal/rollout
//
// The first makes SPEC's moves. Only the old and new packages change: the old
// one keeps an alias in moved.go for each name others may use, so no other
// package, and no open branch, has to change with it.
//
// SPEC holds one `old package<TAB>declaration<TAB>new package` line per
// declaration, the packages by their path inside the module. A type takes its
// methods with it, and a declaration of a package's own _test.go file moves
// like any other. A fourth field gives the declaration a new name as it moves.
// A line `package<TAB>Type.member<TAB>-<TAB>NewName` renames an unexported field
// or method, for one that must be reached from both sides of a move. MOVES is
// the file the moves are added to for
// docs/optimization/decomposition/blast_radius.py.
//
// The second has the packages after -in name the originals of -repoint's
// aliases, tests and comments included, so they no longer import it for them.
//
// Either writes nothing when it cannot be done, and says every reason at once:
// a declaration that needs something left behind, one that is unexported and
// still used where it was, or a member of an iota group moved without the
// others. Before it writes, it builds the tree it is about to leave and holds
// every declaration to the one it was (verify.go), so what it writes builds and
// means what it did. It refuses to write over a file that changed as it ran, and
// leaves every file as it was when it cannot finish; a run that is killed may
// leave .movedecls files behind, and git holds the rest.
//
// What it cannot hold: the order in which the variables of different packages
// are initialized; a type's package where something prints it (%T); the site key
// of a log record, which is made from the function's package (docs/developer/logging-contract.md,
// "Log sites"); and two values of a struct type without a name compared through
// interfaces.
package main

import (
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"os"
	"path"
	"slices"
	"strings"
)

func main() {
	module := flag.String("module", "..", "the module's root")
	spec := flag.String("spec", "", "the file naming what moves where")
	moves := flag.String("moves", "", "the file the moved declarations are added to")
	old := flag.String("repoint", "", "the package whose aliases are followed to their originals")
	in := flag.String("in", "", "the packages that follow them, separated by commas")
	flag.Parse()
	var err error
	switch {
	case (*spec == "") == (*old == ""):
		err = errors.New("give either -spec or -repoint")
	case *old != "":
		err = runRepoint(*module, *old, strings.Split(*in, ","))
	default:
		err = runMoves(*module, *spec, *moves)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "movedecls:", err)
		os.Exit(1)
	}
}

// runMoves makes SPEC's moves in the module at MODULE, all or none.
func runMoves(module, spec, moves string) error {
	body, err := os.ReadFile(spec)
	if err != nil {
		return err
	}
	wanted, err := parseSpec(string(body))
	if err != nil {
		return err
	}
	touched := map[string]bool{}
	for from, target := range wanted.moves {
		touched[from.pkg], touched[target] = true, true
	}
	loaded, err := load(module, func(path string) bool { return touched[path] }, nil, "")
	if err != nil {
		return err
	}
	p := newPlanner(loaded, wanted)
	result, err := p.plan()
	if err != nil {
		return err
	}
	if err := p.verify(result); err != nil {
		return err
	}
	if moves != "" {
		if err := result.record(moves, wanted.moves); err != nil {
			return err
		}
	}
	if err := result.write(); err != nil {
		return err
	}
	fmt.Printf("moved %d declarations; ", len(wanted.moves))
	result.report()
	return nil
}

// runRepoint has PACKAGES name the originals of OLD's aliases.
func runRepoint(module, old string, packages []string) error {
	loaded, err := load(module, func(path string) bool { return path == old || slices.Contains(packages, path) }, nil, "")
	if err != nil {
		return err
	}
	for _, name := range packages {
		if !slices.ContainsFunc(loaded.pkgs, func(c *checked) bool { return c.path == name }) {
			return fmt.Errorf("the module has no package %q", name)
		}
	}
	p, err := newRepointer(loaded, old)
	if err != nil {
		return err
	}
	result, err := p.repoint(packages)
	if err != nil {
		return err
	}
	if err := p.verify(result); err != nil {
		return err
	}
	if err := result.write(); err != nil {
		return err
	}
	fmt.Print("repointed; ")
	result.report()
	return nil
}

// parseSpec reads the moves a spec names. A blank line and one starting with #
// say nothing.
func parseSpec(body string) (spec, error) {
	wanted := spec{moves: moveSet{}, names: map[declaration]string{}}
	for i, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		refuse := func(format string, args ...any) (spec, error) {
			return spec{}, fmt.Errorf("line %d "+format, append([]any{i + 1}, args...)...)
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 3 || len(fields) > 4 || slices.Contains(fields, "") {
			return refuse("is not `old package<TAB>declaration<TAB>new package`, with a new name behind it or not: %q", line)
		}
		from := declaration{pkg: fields[0], name: fields[1]}
		if _, twice := wanted.moves[from]; twice || wanted.names[from] != "" {
			return refuse("names %s a second time", from)
		}
		_, member, isMember := strings.Cut(from.name, ".")
		switch {
		case from.name == "init" || from.name == "main" || from.name == "_":
			return refuse("names %s, which a package cannot give another", from)
		case !clean(fields[0]) || fields[2] != "-" && !clean(fields[2]):
			return refuse("names a package by something other than its path inside the module: %q", line)
		case isMember && (fields[2] != "-" || len(fields) != 4):
			return refuse("names the member %s, which moves with its type and can only be renamed", from)
		case isMember && ast.IsExported(member):
			return refuse("renames %s, which is exported", from)
		case !isMember && fields[2] == "-":
			return refuse("renames %s without moving it", from)
		case fields[0] == fields[2]:
			return refuse("moves %s to the package it is in", from)
		}
		if !isMember {
			wanted.moves[from] = fields[2]
		}
		if len(fields) == 4 {
			wanted.names[from] = fields[3]
		}
	}
	if len(wanted.moves) == 0 {
		return spec{}, errors.New("the spec names nothing to move")
	}
	return wanted, nil
}

// clean reports whether PATH is a package's path inside the module.
func clean(name string) bool {
	return path.Clean(name) == name && !path.IsAbs(name) && name != "." && !strings.HasPrefix(name, "../")
}
