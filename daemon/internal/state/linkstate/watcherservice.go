package linkstate

// ServiceWatcher names the Watcher's requests in service_requests.
const ServiceWatcher = "watcher"

// LinkFollow is a link's follow standing: the subscription its workspace
// holds to the link's pull request in the Watcher, read through the attach.
type LinkFollow struct {
	// Ended is set once the pull request merged or closed.
	Ended *PullRequestEnd
}

// ServiceRequest is a service's request a create is made for.
type ServiceRequest struct {
	Service string
	ID      string
}

// A FEED CARD'S QUESTION IS HANDED TO ONE WORKSPACE, however often its send is
// tried (workspace.Verbs.AskAboutCard), and which one is recorded here under
// the asker and the send's idempotency key.
const (
	// ServiceCardIntake names the intake workspace a question made.
	ServiceCardIntake = "card-intake"
	// ServiceCardQuestion names the workspace already addressing the card
	// that a question was sent to.
	ServiceCardQuestion = "card-question"
	// ServiceCardQuestionBegun marks a prompt as a question whose hand-off was
	// begun, recorded for the asker before anything of it is done
	// (workspace.Verbs.BeginCardQuestion).
	ServiceCardQuestionBegun = "card-question-begun"
)

// ServiceCreateFailureReported marks a service's request whose failed create was
// reported to its repository's main worktree, recorded for that workspace
// (workspace.Verbs.Create). A request is made again until it succeeds, and one
// report of it is enough.
const ServiceCreateFailureReported = "create-failure-reported"
