package workspace

import (
	"context"
	"errors"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/headless"
	"zettel/logging/clock"
)

// THE NAMING CALL IS READIED WHILE THE USER TYPES. An unnamed create waits for
// its name before anything else can start, and most of that wait is the vendor
// process starting: 4.0s cold against 0.9s asked of a process started 4s
// before (medians of six each, alternated, load averages of 108 to 151,
// 2026-12-24). The editor says when a create prompt opens (ReadyNaming), the
// process is started then, and the create that names the prompt asks it. An
// agent's create comes from no prompt, and starts its own.

// opNamingReady files the records of the naming process kept ready.
const opNamingReady = "daemon.workspace.naming_ready"

// namingReadyBound is how long a naming process waits for the create prompt it
// was started for.
//
// MEASURED on the user's own create prompts, in the editor's logs up to
// 2026-12-24: 65 were sent, a median 32s after they opened and 117s at the
// longest, so 60s covers 52 of them, 90s covers 62 and this all 65. A closed
// prompt ends its process at once, so the bound is met only by a prompt left
// open, or by an editor that ended without saying so.
const namingReadyBound = 2 * time.Minute

// Which process answered a naming call, as its records say.
const (
	// namingProcessReady was started when the create prompt opened.
	namingProcessReady = "ready"
	// namingProcessCold was started for the question.
	namingProcessCold = "cold"
)

// newNamingStandby is the slot of the naming process kept ready, whose owner
// is a create prompt's id. nil when the build has no headless calls. The
// daemon's exit ends its process with every other the headless client started
// (headless.Client.Close).
func newNamingStandby(runner headless.Preparer, timers clock.Scheduler, log dlog.Logger) *headless.Standby[string] {
	if runner == nil {
		return nil
	}
	return headless.NewStandby[string](headless.StandbyConfig{
		Op:         opNamingReady,
		Prepare:    func(configDir string) (headless.Prepared, error) { return runner.Prepare(namingRequest(configDir, "")) },
		Idle:       namingReadyBound,
		IdleReason: "the create prompt stood open for " + namingReadyBound.String(),
		Clock:      timers,
		Log:        log,
	})
}

// namingRequest is the one shape every naming call is asked in, billing
// configDir. A process started ahead of its prompt carries no question yet.
func namingRequest(configDir, question string) headless.Request {
	return headless.Request{
		Kind:      headless.KindInference,
		Site:      NamingSite,
		Model:     headless.ModelHaiku,
		ConfigDir: configDir,
		Prompt:    question,
		Timeout:   NamingTimeout,
	}
}

// ReadyNaming implements Verbs.
func (v *verbs) ReadyNaming(repoDir, prompt string) error {
	if v.naming == nil {
		return nil
	}
	// AS CREATE READS IT, so both ask one account root for one repository.
	dir, err := normalizeDir(repoDir)
	if err != nil {
		return err
	}
	v.naming.Start(prompt, v.deps.Accounts.ConfigDirFor(dir), dlog.Context{"create_prompt": prompt, "repo_dir": dir})
	return nil
}

// UnreadyNaming implements Verbs.
func (v *verbs) UnreadyNaming(prompt string) {
	v.dropNaming(prompt, "no create will ask it for a name")
}

// dropNaming ends the process started for createPrompt, for reason, when one
// still waits for it. An empty createPrompt is a create from no prompt.
func (v *verbs) dropNaming(createPrompt, reason string) {
	if createPrompt != "" && v.naming != nil {
		v.naming.Drop(createPrompt, reason)
	}
}

// readyNaming is the naming process one create took out of the slot, which
// that create alone may ask, once. The nil one is a create that has none.
type readyNaming struct {
	process headless.Prepared
	// configDir is the account root it bills.
	configDir string
	// asked says the process was put its question, and ends by itself.
	asked bool
}

// takeNaming takes the process started for createPrompt, for a create in
// repoDir as normalizeDir reads it; nil when none waits, or the one that does
// bills another account. A CREATE TAKES IT AS IT STARTS, not when it comes to
// its name, so another prompt opened meanwhile gets a process of its own
// instead of this create's.
func (v *verbs) takeNaming(createPrompt, repoDir string) *readyNaming {
	if createPrompt == "" || v.naming == nil {
		return nil
	}
	configDir := v.deps.Accounts.ConfigDirFor(repoDir)
	process := v.naming.TakeFor(createPrompt, configDir)
	if process == nil {
		return nil
	}
	return &readyNaming{process: process, configDir: configDir}
}

// endUnasked ends the process r's create took and never asked.
func (r *readyNaming) endUnasked(log dlog.Logger, createPrompt string) {
	if r == nil || r.asked {
		return
	}
	r.asked = true
	r.process.Discard()
	log.Info(opNamingReady, "ended the naming process its create never asked", dlog.Context{"create_prompt": createPrompt})
}

// askName puts req to ready, or to a process started for the question when the
// create took none, has asked it already, bills another account by now, or took
// one that ended before its question. It answers which of the two was asked
// last.
func (v *verbs) askName(ctx context.Context, ready *readyNaming, req headless.Request) (headless.Response, string, error) {
	if ready != nil && !ready.asked && ready.configDir == req.ConfigDir {
		ready.asked = true
		resp, err := ready.process.Ask(ctx, req.Prompt)
		if !errors.Is(err, headless.ErrEndedUnasked) {
			return resp, namingProcessReady, err
		}
	}
	resp, err := v.deps.Headless.Run(ctx, req)
	return resp, namingProcessCold, err
}
