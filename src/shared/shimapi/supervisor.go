package shimapi

// ActorStandDown is the kill attribution the supervisor's own sweep records.
// It is how the exit of an in-flight spawn is told from a crash: nothing else
// in the daemon knew that process existed, so nothing else could have named
// the actor.
const ActorStandDown = "shimclient.standdown"
