package kernel

import (
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// Events serves the module's declared internal event subscriptions. The
// registration is live only while the module generation is loaded; the kernel
// snapshot hands a consumer to the manager and drops it on unload.
func (h *host) Events() modapi.EventPort {
	return scopedEventPort{info: h.info, host: h}
}

type scopedEventPort struct {
	info modapi.Info
	host *host
}

func (p scopedEventPort) RegisterEventConsumer(name string, consumer modapi.EventConsumer) error {
	if !proto.ValidScriptEventSource(name) {
		return fmt.Errorf("event source %q is not a valid internal name", name)
	}
	if !slices.Contains(p.info.Events, name) {
		return fmt.Errorf("event source %q is not declared in the module manifest", name)
	}
	if consumer == nil {
		return fmt.Errorf("event source %q needs a consumer", name)
	}
	if _, ok := p.host.events[name]; ok {
		return fmt.Errorf("event source %q added twice", name)
	}
	p.host.events[name] = consumer
	p.host.eventOrder = append(p.host.eventOrder, name)
	return nil
}

// EventConsumer returns the live consumer registered for an event name. It is
// absent while the owning module is unloaded or never registered.
func (k *Kernel) EventConsumer(name string) (modapi.EventConsumer, bool) {
	if k == nil {
		return nil, false
	}
	consumer, ok := k.events[name]
	return consumer, ok && consumer != nil
}
