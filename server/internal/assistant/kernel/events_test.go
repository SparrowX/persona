package kernel

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

const testEventName = "workspace.delivery.merged"

type testEventConsumer struct {
	calls int
}

func (c *testEventConsumer) HandleEvent(context.Context, modapi.Event) error {
	c.calls++
	return nil
}

func eventModule(id string, events []string, reg func(modapi.EventPort) error) fake {
	return fake{
		info: modapi.Info{
			ID:     id,
			API:    modapi.API,
			Origin: modapi.OriginBuiltin,
			Events: events,
		},
		reg: func(h modapi.Host) error {
			if reg == nil {
				return nil
			}
			return reg(h.Events())
		},
	}
}

func TestEventConsumerServedForDeclaredRegistration(t *testing.T) {
	consumer := &testEventConsumer{}
	module := eventModule("eventful", []string{testEventName}, func(p modapi.EventPort) error {
		return p.RegisterEventConsumer(testEventName, consumer)
	})
	k := New([]modapi.Module{module}, nil, t.Logf)
	if !k.Loaded("eventful") {
		t.Fatalf("module not loaded: %q", k.Skipped("eventful"))
	}
	got, ok := k.EventConsumer(testEventName)
	if !ok || got != modapi.EventConsumer(consumer) {
		t.Fatalf("consumer = %v, ok=%v", got, ok)
	}
	if _, ok := k.EventConsumer("other.event"); ok {
		t.Fatal("undeclared event reported live")
	}
}

func TestEventConsumerRegistrationRejections(t *testing.T) {
	for _, tc := range []struct {
		name     string
		events   []string
		register func(modapi.EventPort) error
		want     string
	}{
		{
			name:   "undeclared source",
			events: nil,
			register: func(p modapi.EventPort) error {
				return p.RegisterEventConsumer(testEventName, &testEventConsumer{})
			},
			want: "not declared in the module manifest",
		},
		{
			name:   "duplicate within module",
			events: []string{testEventName},
			register: func(p modapi.EventPort) error {
				if err := p.RegisterEventConsumer(testEventName, &testEventConsumer{}); err != nil {
					return err
				}
				return p.RegisterEventConsumer(testEventName, &testEventConsumer{})
			},
			want: "added twice",
		},
		{
			name:   "nil consumer",
			events: []string{testEventName},
			register: func(p modapi.EventPort) error {
				return p.RegisterEventConsumer(testEventName, nil)
			},
			want: "needs a consumer",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			module := eventModule("bad-events", tc.events, tc.register)
			k := New([]modapi.Module{module}, nil, t.Logf)
			if k.Loaded("bad-events") {
				t.Fatal("invalid event registration loaded")
			}
			if got := k.Skipped("bad-events"); !strings.Contains(got, tc.want) {
				t.Fatalf("skipped=%q, want substring %q", got, tc.want)
			}
			if _, ok := k.EventConsumer(testEventName); ok {
				t.Fatal("rejected module left a live consumer")
			}
		})
	}
}

func TestDeclaredEventWithoutConsumerDropsModule(t *testing.T) {
	module := eventModule("silent-events", []string{testEventName}, nil)
	k := New([]modapi.Module{module}, nil, t.Logf)
	if k.Loaded("silent-events") {
		t.Fatal("declared event source without a consumer loaded")
	}
	if got := k.Skipped("silent-events"); !strings.Contains(got, "not registered") {
		t.Fatalf("skipped=%q", got)
	}
}

func TestEventConsumerDroppedOnUnloadAndRestoredOnEnable(t *testing.T) {
	consumer := &testEventConsumer{}
	module := eventModule("toggleable", []string{testEventName}, func(p modapi.EventPort) error {
		return p.RegisterEventConsumer(testEventName, consumer)
	})
	loader := NewLoader([]modapi.Module{module}, modapi.Ports{}, t.Logf)

	live := loader.Load(nil, nil)
	if got, ok := live.EventConsumer(testEventName); !ok || got != modapi.EventConsumer(consumer) {
		t.Fatalf("live consumer = %v ok=%v", got, ok)
	}

	unloaded := loader.Load(func(id string) bool { return id == "toggleable" }, nil)
	if unloaded.Loaded("toggleable") {
		t.Fatal("module still reported loaded")
	}
	if _, ok := unloaded.EventConsumer(testEventName); ok {
		t.Fatal("unloaded generation kept an event consumer")
	}

	restored := loader.Load(nil, nil)
	if got, ok := restored.EventConsumer(testEventName); !ok || got != modapi.EventConsumer(consumer) {
		t.Fatalf("restored consumer = %v ok=%v", got, ok)
	}
}
