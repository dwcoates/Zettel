package typecheck

import (
	"os"
	"os/exec"
)

// Command is `testrun typecheck -name SUITE -- COMMAND...`: the
// TypeScript package in the working directory's typecheck, COMMAND, run
// incrementally from the host's seed.
func Command(log Logger, argv []string) int {
	if len(argv) < 4 || argv[0] != "-name" || argv[2] != "--" {
		log.Errorf("typecheck: usage: typecheck -name SUITE -- COMMAND..., got %q", argv)
		return 2
	}
	name, command := argv[1], argv[3:]
	pkgDir, err := os.Getwd()
	if err != nil {
		log.Errorf("typecheck %s: read the working directory: %v", name, err)
		return 1
	}
	seeds, err := DefaultSeedDir()
	if err != nil {
		log.Errorf("typecheck %s: %v", name, err)
		return 1
	}
	runCommand := func() error {
		cmd := exec.Command(command[0], command[1:]...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	if err := Run(pkgDir, name, seeds, runCommand, log); err != nil {
		log.Errorf("%v", err)
		return 1
	}
	return 0
}
