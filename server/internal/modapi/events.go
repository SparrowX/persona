package modapi

import "context"

// WorkspaceDeliveryMergedEvent is the one internal event source task-workspace
// may subscribe to: a confirmed pull-request merge with a canonical change
// link and a precise landing revision. Event names are internal constants,
// never client-supplied or wildcarded.
const WorkspaceDeliveryMergedEvent = "workspace.delivery.merged"

// Event is one typed manager-to-module event. Name identifies the declared
// source; the matching payload pointer is non-nil only for that source.
type Event struct {
	Name string
	// WorkspaceMerge is set for WorkspaceDeliveryMergedEvent.
	WorkspaceMerge *WorkspaceMergeDelivery
}

// EventConsumer receives live typed events for a declared event name. The
// host invokes it only while the module generation is live; a disabled or
// unloaded module receives no callback and writes nothing.
type EventConsumer interface {
	HandleEvent(context.Context, Event) error
}

// EventPort is the module-side subscription surface. Registration is accepted
// only for names declared in the module manifest and approved by the owner's
// reviewed program; the host still rechecks the exact grant at dispatch.
type EventPort interface {
	RegisterEventConsumer(name string, consumer EventConsumer) error
}
