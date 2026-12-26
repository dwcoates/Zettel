package mergelogs

import (
	"context"

	"zettel/daemon/internal/scriptrunner"
)

// HookScriptRunner runs one script hook: argv in dir with the options' added
// environment and timeout, handing each output line to onLine as it is
// written (scriptrunner.Runner).
type HookScriptRunner interface {
	RunLinesWith(ctx context.Context, dir string, argv []string, opts scriptrunner.Options, onLine func(string)) (scriptrunner.Run, error)
}
