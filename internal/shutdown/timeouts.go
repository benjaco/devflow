// Package shutdown keeps the waits around supervised process cleanup in order.
package shutdown

import "time"

const (
	DefaultGrace = 5 * time.Second
	KillWait     = 500 * time.Millisecond

	// Canceling an active run starts process shutdown. Allow force-kill and
	// final log, status and lease writes before declaring ownership unresolved.
	ActiveRunTimeout = DefaultGrace + KillWait + 5*time.Second

	// The daemon still has to reconcile recorded resources and reply.
	RequestTimeout = ActiveRunTimeout + 5*time.Second
)
