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
