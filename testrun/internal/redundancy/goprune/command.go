package goprune

import (
	"flag"
	"fmt"
	"io"

	"zettel/testrun/caselist"
)

// Logger is where the command says what went wrong.
type Logger interface{ Errorf(string, ...any) }

// Command is `testrun redundancy prune`: take the tests and rows a file lists
// out of one package, and say on out what went with them.
func Command(log Logger, argv []string, out io.Writer) int {
	fs := flag.NewFlagSet("testrun redundancy prune", flag.ContinueOnError)
	dir := fs.String("dir", "", "the package's directory (required)")
	list := fs.String("delete", "", "a file naming the tests to take out, and the rows as TEST/ROW, one per line (required)")
	if err := fs.Parse(argv); err != nil {
		log.Errorf("redundancy prune: %v", err)
		return 2
	}
	if *dir == "" || *list == "" || fs.NArg() != 0 {
		log.Errorf("redundancy prune: -dir and -delete are required and nothing else is taken")
		return 2
	}
	tests, err := caselist.ReadDeleteSet(*list)
	var r *Result
	if err == nil {
		r, err = Prune(*dir, tests)
	}
	if err == nil {
		err = r.Write()
	}
	if err != nil {
		log.Errorf("redundancy prune: %v", err)
		return 1
	}
	for _, h := range r.Helpers {
		fmt.Fprintf(out, "helper gone: %s\n", h)
	}
	if r.Rows > 0 {
		fmt.Fprintf(out, "%d rows gone from tests that stay\n", r.Rows)
	}
	fmt.Fprintf(out, "%d tests and %d helpers gone, %d lines, %d files changed or removed\n", r.Tests, len(r.Helpers), r.Lines, len(r.Files))
	return 0
}
