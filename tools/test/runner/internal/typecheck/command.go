package typecheck

import (
	"os"
	"os/exec"
)

// Command is `testrun typecheck -name SUITE -- COMMAND...`: the
// TypeScript package in the working directory's typecheck, COMMAND, run
// incrementally from the host's seed.
func Command(log Logger, argv []string) int { return Types.command(log, argv) }

// LintCommand is `testrun lint -name SUITE -- COMMAND...`: that package's
// lint, run the same way.
func LintCommand(log Logger, argv []string) int { return Lint.command(log, argv) }

func (c Check) command(log Logger, argv []string) int {
	if len(argv) < 4 || argv[0] != "-name" || argv[2] != "--" {
		log.Errorf("%[1]s: usage: %[1]s -name SUITE -- COMMAND..., got %[2]q", c.Name, argv)
		return 2
	}
	name, command := argv[1], argv[3:]
	pkgDir, err := os.Getwd()
	if err != nil {
		log.Errorf("%s %s: read the working directory: %v", c.Name, name, err)
		return 1
	}
	seeds, err := DefaultSeedDir()
	if err != nil {
		log.Errorf("%s %s: %v", c.Name, name, err)
		return 1
	}
	runCommand := func() error {
		cmd := exec.Command(command[0], command[1:]...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	if err := c.Run(pkgDir, name, seeds, runCommand, log); err != nil {
		log.Errorf("%v", err)
		return 1
	}
	return 0
}
