// Package deployapi is a deploy, a rollout and a handover as they are asked for
// and answered: a workspace's standing on a daemon, what a handover accepted, what
// a deploy made of each component, a drain's reason as it is stored, and every
// refusal of one.
//
// It is a contract: values and pure functions, and nothing that does I/O. What
// does them is internal/deploy, internal/rollout and internal/drain.
package deployapi
