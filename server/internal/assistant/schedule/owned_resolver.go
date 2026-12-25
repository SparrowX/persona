package schedule

import "github.com/nwverse/persona/server/internal/modapi"

// OwnedSlotResolver bridges an owned task to the live kernel consumer for its
// module slot. It is injected once when the schedule component is constructed.
// The lifecycle surface is the same narrow interface the record fence uses, so
// this package never imports the runtime implementation.
func OwnedSlotResolver(runtime OwnedLifecycle) func(Task) (modapi.ScheduleConsumer, error) {
	return func(t Task) (modapi.ScheduleConsumer, error) {
		if t.Owner == nil {
			return nil, ErrOwnedSlotMissing
		}
		if !runtime.OwnedModuleLoaded(t.Owner.Module) {
			return nil, modapi.ErrScheduleUnavailable
		}
		consumer, ok := runtime.OwnedScheduleConsumer(t.Owner.Module, t.Owner.Slot)
		if !ok || consumer == nil {
			return nil, ErrOwnedSlotMissing
		}
		return consumer, nil
	}
}
