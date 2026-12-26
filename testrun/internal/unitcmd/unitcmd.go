// Package unitcmd names every testrun subcommand that runs inside a test
// unit.
//
// ONE TABLE BOTH RUNS A COMMAND AND NAMES ITS CODE. testrun's main dispatches
// through Commands, and a unit's reuse key holds the code of each command the
// unit runs, by the package its function is declared in (Package). A command
// missing from the table runs nowhere, so none can run in a unit unkeyed.
package unitcmd

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/gobuild"
	"zettel/testrun/internal/govet"
	"zettel/testrun/internal/typecheck"
)

// Logger is where a command says what it did.
type Logger = interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

// Command runs one subcommand on the arguments after its name and answers
// its exit code.
type Command func(log Logger, argv []string) int

// Confine is the subcommand every keyed unit starts through.
const Confine = "confine"

// Commands are the subcommands by name.
var Commands = map[string]Command{
	Confine:       confine.Command,
	"build-tests": gobuild.BuildCommand,
	"stash-test":  gobuild.StashCommand,
	"exec-test":   gobuild.ExecCommand,
	"check-test":  gobuild.CheckCommand,
	"vet-module":  govet.ModuleCommand,
	"vet-check":   govet.CheckCommand,
	"typecheck":   typecheck.Command,
	"lint":        typecheck.LintCommand,
}

// Package is the import path of the package that declares the command NAME,
// whose build is all the code the command runs.
func Package(name string) (string, error) {
	c, ok := Commands[name]
	if !ok {
		return "", fmt.Errorf("unitcmd: testrun has no subcommand %q that runs in a unit", name)
	}
	fn := runtime.FuncForPC(reflect.ValueOf(c).Pointer()).Name()
	slash := strings.LastIndex(fn, "/")
	dot := strings.Index(fn[slash+1:], ".")
	if dot < 0 {
		panic(fmt.Sprintf("unitcmd: the function %q of the subcommand %q names no package", fn, name))
	}
	return fn[:slash+1+dot], nil
}
