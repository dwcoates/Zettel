// Package metricsapi is a measurement a page or an editor reports, checked: a
// latency, a stall and its culprit, and the editor's memory.
//
// It is a contract: values and pure functions, and nothing that does I/O. What
// records them is internal/runtimemetrics.
package metricsapi
