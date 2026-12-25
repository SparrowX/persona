package sessionspatch_test

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/sessionspatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestDeliveryRefreshesOnlyReplacedSource(t *testing.T) {
	for _, apart := range []bool{false, true} {
		t.Run(map[bool]string{false: "whole", true: "separate"}[apart], func(t *testing.T) {
			var h sessionspatch.History
			// The Hub may mark both lists unknown while its manager remains online.
			first, second, third := new(byte), new(byte), new(byte)
			live, archived := 0, 0
			publish := func(machine string, gen *byte, readiness sessionspatch.Readiness, rows []proto.Session, fail string) {
				t.Helper()
				d, ok := h.Delivery(machine, gen, readiness, nil, false)
				if !ok {
					return
				}
				if !d.Begin(gen) {
					t.Fatal("rejected stable source")
				}
				archOK := !apart || d.TellArchived(archiveread.Part{}, nil, func(string, []proto.Session) {}, func(event string, _ any) error {
					if event != assistantwire.EventFleetArchived {
						t.Fatalf("unexpected event %s", event)
					}
					if fail == "archive" {
						return errors.New("archive failed")
					}
					archived++
					return nil
				})
				event, _ := d.Prepare(assistantwire.FleetSessions{MachineID: wireids.MachineID(machine), Sessions: rows}, true)
				if event == "" {
					return
				}
				if event != assistantwire.EventFleetSessions {
					t.Fatalf("cross-connection patch %s", event)
				}
				if fail != "live" {
					live++
				}
				d.Finish(fail != "live" && archOK)
			}
			check := func(want, archives int) {
				t.Helper()
				if !apart {
					archives = 0
				}
				if live != want || archived != archives {
					t.Fatalf("live/archive %d/%d, want %d/%d", live, archived, want, archives)
				}
			}
			rows := sessionRows(30)
			publish("A", first, sessionspatch.SourceComplete(), rows, "")
			publish("B", first, sessionspatch.SourceComplete(), rows, "")
			publish("A", first, sessionspatch.SourceComplete(), rows, "")
			check(2, 2)
			if _, ok := h.Delivery("A", second, sessionspatch.SourceUnready(), nil, false); ok {
				t.Fatal("replacement accepted an unready list")
			}
			if _, ok := h.Delivery("A", second, sessionspatch.SourcePartial(), nil, false); ok {
				t.Fatal("replacement accepted a partial list without hub capability")
			}
			d, ok := h.Delivery("A", second, sessionspatch.SourceComplete(), nil, false)
			if !ok || d.Begin(third) {
				t.Fatal("accepted a read crossing connections")
			}
			publish("A", first, sessionspatch.SourceComplete(), rows, "")
			check(2, 2)
			publish("A", second, sessionspatch.SourceComplete(), rows, "")
			publish("B", first, sessionspatch.SourceComplete(), rows, "")
			publish("A", second, sessionspatch.SourceComplete(), rows, "")
			check(3, 3)
			publish("A", third, sessionspatch.SourceComplete(), []proto.Session{}, "live")
			publish("A", third, sessionspatch.SourceUnready(), rows, "")
			check(3, 4)
			publish("A", third, sessionspatch.SourceComplete(), []proto.Session{}, "")
			publish("A", third, sessionspatch.SourceComplete(), []proto.Session{}, "")
			check(4, 5)
			if apart {
				publish("A", nil, sessionspatch.SourceComplete(), []proto.Session{}, "archive")
				publish("A", nil, sessionspatch.SourceUnready(), rows, "")
				check(5, 5)
				publish("A", nil, sessionspatch.SourceComplete(), []proto.Session{}, "")
				check(6, 6)
			}
		})
	}
}

func TestDeliveryCompletesInitialPartialList(t *testing.T) {
	var h sessionspatch.History
	first, second := new(byte), new(byte)
	msg := assistantwire.FleetSessions{MachineID: "a", Sessions: sessionRows(4)}
	publish := func(generation *byte, readiness sessionspatch.Readiness, want string) {
		t.Helper()
		d, ok := h.Delivery("a", generation, readiness, nil, false)
		if !ok || !d.Begin(generation) {
			t.Fatal("unexpectedly rejected snapshot")
		}
		if d.Incomplete() {
			t.Fatal("omitted hub capability must never mark delivery incomplete")
		}
		event, _ := d.Prepare(msg, true)
		if event != want {
			t.Fatalf("event %q, want %q", event, want)
		}
		if event != "" {
			d.Finish(true)
		}
	}
	publish(first, sessionspatch.SourceUnready(), assistantwire.EventFleetSessions)
	if _, ok := h.Delivery("a", second, sessionspatch.SourceUnready(), nil, false); ok {
		t.Fatal("carried an unready source across reconnect")
	}
	if _, ok := h.Delivery("a", second, sessionspatch.SourcePartial(), nil, false); ok {
		t.Fatal("carried a partial source across reconnect without hub capability")
	}
	publish(first, sessionspatch.SourceComplete(), assistantwire.EventFleetSessions)
	publish(first, sessionspatch.SourceComplete(), "")
	publish(second, sessionspatch.SourceComplete(), assistantwire.EventFleetSessions)
	h.Reset()
	publish(first, sessionspatch.SourceComplete(), assistantwire.EventFleetSessions)
}

func TestDeliveryRestoresReconnectedSegmentsOnLogicalRoot(t *testing.T) {
	for _, root := range []*byte{nil, new(byte)} {
		var h sessionspatch.History
		msg := assistantwire.FleetSessions{MachineID: "a", Sessions: sessionRows(4)}
		b, c := new(byte), new(byte)
		var lists, archives int
		publish := func(segments map[string]*byte, fail bool, want int) {
			t.Helper()
			// Root is offline or projected only. Other segments are independent of it.
			d, ok := h.Delivery("a", root, sessionspatch.SourceUnready(), segments, false)
			if !ok || !d.Begin(root) {
				t.Fatal("unavailable root hid its active segment")
			}
			archiveOK := d.TellArchived(archiveread.Part{}, nil, func(string, []proto.Session) {}, func(event string, _ any) error {
				archives++
				return nil
			})
			event, _ := d.Prepare(msg, true)
			if event != "" {
				if event != assistantwire.EventFleetSessions {
					t.Fatal("patch against an invalidated root")
				}
				lists++
				d.Finish(!fail && archiveOK)
			}
			if lists != want || archives != want {
				t.Fatalf("live=%d, archive=%d, want both %d", lists, archives, want)
			}
		}
		publish(map[string]*byte{"b": b, "c": c}, false, 1)
		publish(map[string]*byte{"b": b}, false, 1) // no new evidence while c is unavailable
		c = new(byte)
		publish(map[string]*byte{"b": b, "c": c}, false, 2)
		publish(map[string]*byte{"b": b, "c": c}, false, 2)
		b = new(byte)
		publish(map[string]*byte{"b": b, "c": c}, true, 3)
		publish(map[string]*byte{"b": b, "c": c}, false, 4)
		publish(map[string]*byte{"b": b, "c": c}, false, 4)
	}
}
