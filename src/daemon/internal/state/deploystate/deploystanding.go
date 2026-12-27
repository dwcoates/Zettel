package deploystate

// DeployEnding is how a deploy ended, as its check records it.
type DeployEnding string

// The endings a deploy's edges tell (deployprogress.Edges).
const (
	// DeployFinished: every component built and rolled out.
	DeployFinished DeployEnding = "finished"
	// DeployUnchanged: it finished, every component already up to date.
	DeployUnchanged DeployEnding = "unchanged"
	// DeployStoppedShort: it stopped before finishing: a build, a restart or
	// a rollout failed or could not finish.
	DeployStoppedShort DeployEnding = "stopped_short"
	// DaemonCrashed: no deploy at all. The daemon before the one that owed
	// the check died without its orderly exit, and the check is of that
	// death (the boot's daemon.boot.predecessor_died record).
	DaemonCrashed DeployEnding = "crashed"
)
