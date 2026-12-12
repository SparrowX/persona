// Package sharedresources is the shared resources' lease queue (#13110): a resource many Agents share (a CI runner
// pool) is leased in turn from the manager's resource_leases table, under one advisory lock per resource and with
// fencing tokens in grant order; the external runner's own queue is mirrored from the resource's machine (the node
// calls resource.queue and resource.result); and the routes under /api/v1/resources, the six resource_* tools and a
// refresh every 15 seconds that tells the apps. It moved out of the root package as one component
// (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only through its
// Host, and the root reaches it only through its exported names.
//
//persona:layer application
package sharedresources

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// Host is what the shared resources take from the rest of the assistant: the platform's base (its store holds the
// leases, the definitions and the mirrors; its Event tells the apps) and its routes, the machine ids as the manager
// keeps them, and the calls to the resources' machines (docs/server/architecture.md "The assistant root package"). The
// root's resource_queue.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// Canonical is machine's id as the manager keeps it.
	Canonical(machine string) string
	// Nodes calls the nodes of the user's machines; nil when the assistant runs without a fleet.
	Nodes() Nodes
}

// Nodes is what the queue calls on a resource's machine: the external runner's queue and a run's result.
type Nodes interface {
	CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error)
}

// Component is the shared resources. It holds no state of its own (the leases are rows, the definitions and the
// mirrors settings), so the root makes one on each use.
type Component struct {
	host Host
}

// New is the shared resources on h.
func New(h Host) *Component { return &Component{host: h} }
