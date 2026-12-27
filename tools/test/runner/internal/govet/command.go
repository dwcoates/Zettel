package govet

import (
	"maps"
	"os"
	"slices"
)

// Logger is where the commands below say what they did.
type Logger = interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

// ModuleCommand is `testrun vet-module`: one module pass's vet, each
// package's verdict written for its check unit.
func ModuleCommand(log Logger, argv []string) int {
	o, err := ParseArgs(argv)
	if err != nil {
		log.Errorf("vet-module: %v", err)
		return 2
	}
	res, err := Vet(o, Exec)
	if err != nil {
		log.Errorf("vet-module of %d packages in %s: %v", len(o.Packages), o.Module, err)
		return 1
	}
	log.Infof("vet-module: %d of %d packages passed vet in %s", len(res.Passed), len(o.Packages), o.Module)
	for _, rel := range slices.Sorted(maps.Keys(res.Failed)) {
		log.Errorf("vet-module: %s did not pass vet; its vet unit fails with:\n%s", rel, res.Failed[rel])
	}
	return 0
}

// CheckCommand is `testrun vet-check RESULT`: a package's vet unit, failing
// with the package's findings when it did not pass the module's vet.
func CheckCommand(log Logger, argv []string) int {
	if len(argv) != 1 {
		log.Errorf("vet-check: usage: vet-check RESULT, got %q", argv)
		return 2
	}
	if err := Check(argv[0], os.Stdout); err != nil {
		log.Errorf("vet-check %s: %v", argv[0], err)
		return 1
	}
	return 0
}
