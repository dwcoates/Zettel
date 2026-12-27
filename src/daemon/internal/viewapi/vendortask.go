package viewapi

// VendorTaskAgent is the agent a vendor task id names: its id, and the name its
// spawn gave it. Agent is "" when no agent of the session is paired with the
// task id yet; RequestedName is "" when the agent was spawned unnamed.
type VendorTaskAgent struct {
	Agent         string
	RequestedName string
}
