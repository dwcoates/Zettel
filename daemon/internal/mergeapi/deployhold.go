package mergeapi

// DeployReleaseKind is what a release ran for the deploys its hold skipped.
type DeployReleaseKind int

const (
	// ReleaseNothingSkipped is a hold no deploy skipped its hook under.
	ReleaseNothingSkipped DeployReleaseKind = iota
	// ReleaseScriptRan is the script deploy hook run once, exiting 0.
	ReleaseScriptRan
	// ReleaseScriptFailed is the script deploy hook run once and failing.
	ReleaseScriptFailed
	// ReleasePromptNotRun is a prompt deploy hook, which has no owner to run
	// in at a release.
	ReleasePromptNotRun
	// ReleaseNoDeployHook is a repository whose config has no deploy hook any
	// more, or cannot be read.
	ReleaseNoDeployHook
)

// DeployRelease is a release's answer.
type DeployRelease struct {
	// Kind is what ran for the skipped deploys.
	Kind DeployReleaseKind
	// Skipped is how many deploys skipped their deploy hook during the hold.
	Skipped int
	// Path is the script, for the two script kinds.
	Path string
	// LogPath is the script's log, for the two script kinds.
	LogPath string
	// Detail is how the script failed, or why there was no hook to run.
	Detail string
}
