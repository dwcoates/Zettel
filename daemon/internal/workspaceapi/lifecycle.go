package workspaceapi

// This file is a create's part in its repository's LIFECYCLE
// (repoconfig.v1.LifecycleConfig): the facts the hooks of every later stage
// read (who created the workspace, and the Slack message it was created for),
// and the CREATION STAGE, run once the workspace is registered and before its
// session's first prompt.
//
// THE DAEMON NEVER POSTS TO SLACK. A workspace created for a Slack message
// records the message and stores it among its links as a reference; what the
// thread is told is the repository's hooks' to say, the emoji-ack defaults
// included (lifecycleconfig/stages.go).
//
// A CREATION SCRIPT THAT FAILS FAILS THE CREATE, which is undone (create's
// unmaterialize) and reported to the repository's main workspace like every
// failed create (reportCreateFailure): a workspace whose repository could not
// set it up is never handed over half-made.

// SlackOriginLabel is the label the originating thread is stored under among
// the workspace's links.
const SlackOriginLabel = "Originating Slack thread"

// ArmLifecycleConfigInvalid is a create into a repository whose lifecycle
// config is unusable, so its creation stage cannot be read
// (zettel.v1.CreateWorkspaceError.lifecycle_config_invalid). Its `path` and
// `detail` fields name the file and why.
const ArmLifecycleConfigInvalid = "lifecycle_config_invalid"

// ArmCreationHookFailed is a create whose creation-stage hook failed
// (zettel.v1.CreateWorkspaceError.creation_hook_failed). Its `path`,
// `detail` and `log_path` fields name the hook, how it failed, and its log.
const ArmCreationHookFailed = "creation_hook_failed"
