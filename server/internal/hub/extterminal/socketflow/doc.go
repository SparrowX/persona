// Package socketflow owns the bounded queues used by a hub WebSocket writer.
// Control frames retain the existing connection queue. High-rate terminal data
// uses TerminalQueue so one slow view can be ended without closing the socket.
//
//persona:layer library
package socketflow
