// Package networkapi is what decided a failure was the network's, and the
// topbar's persistent-wifi mode change in the service's own spelling.
//
// It is a contract: values and pure functions, and nothing that does I/O. The
// standing of the network is internal/netstate, and the way back from the
// service is internal/wifitranslate.
package networkapi
