package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/sharedresources"
	"github.com/nwverse/persona/server/internal/proto"
	rq "github.com/nwverse/persona/server/internal/resourcequeue"
)

// The shared resources' side of the root package (#7891, internal/assistant/sharedresources): the component on each
// use, the Host it reaches the rest of the assistant through, and the root's old names for the files that still call
// them.

// sharedResources is the Service's shared resources (internal/assistant/sharedresources). They hold no state of their
// own (the leases are rows, the definitions and the mirrors settings), so each use makes them on the Service, a Service
// a test builds as a literal too.
func (s *Service) sharedResources() *sharedresources.Component {
	return sharedresources.New(sharedresourcesHost{s, s, s})
}

// resourceToolNames are the resource_* tools (fleet_tools.go).
var resourceToolNames = sharedresources.ToolNames()

// resourceDefinitions and resourceMirror are what the scheduled work queue reads (orchestration_policy.go).
func (s *Service) resourceDefinitions(ctx context.Context) ([]rq.Definition, error) {
	return s.sharedResources().Definitions(ctx)
}
func (s *Service) resourceMirror(ctx context.Context, id string) rq.Snapshot {
	return s.sharedResources().Mirror(ctx, id)
}

// resourceRoutes serves the shared resources' routes (service.go).
func (s *Service) resourceRoutes() { s.sharedResources().Routes() }

// resourceTool runs one of the resource_* tools for session on machine (tools.go, fleet_tools.go).
func (s *Service) resourceTool(ctx context.Context, machine, session, name string, args json.RawMessage) proto.ToolResult {
	return s.sharedResources().Tool(ctx, machine, session, name, args)
}

// resourceLoop refreshes the shared resources until ctx ends (service_run.go).
func (s *Service) resourceLoop(ctx context.Context) { s.sharedResources().Loop(ctx) }

// sharedresourcesHost is the shared resources' Host: the Service it forwards to, held in a field (platform_host.go
// says why).
type sharedresourcesHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ sharedresources.Host = sharedresourcesHost{}

func (h sharedresourcesHost) Canonical(machine string) string { return h.s.canonical(machine) }

// Nodes is the Service's devices, read at each call as the queue read s.devs before it moved: nil when the Service has
// none (a nil Devices converts to a nil Nodes).
func (h sharedresourcesHost) Nodes() sharedresources.Nodes { return h.s.devs }
