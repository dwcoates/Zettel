package workspaceapi

// OneShotTakeBack names what took a one-shot back from its agent for the user
// (TakeBackOneShot).
type OneShotTakeBack string

const (
	// TakenBackByUserPrompt is a prompt the user submitted, from the editor
	// or the webapp (promptorigin.UserSent).
	TakenBackByUserPrompt OneShotTakeBack = "user_prompt"
	// ArmClosed is a finished workspace, refused by a standing set on it and
	// by its host's re-announcement of it (the `finished` arm of each one's
	// error).
	ArmClosed = "finished"
	// ArmMainWorkspace is a one-shot mark on a repository's main workspace,
	// which is never a one-shot.
	ArmMainWorkspace = "main_workspace"
)
