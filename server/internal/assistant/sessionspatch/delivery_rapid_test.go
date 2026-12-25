package sessionspatch_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/sessionspatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestDeliveryPartialReconnectSyncsNewSessionsAndConvergesOnComplete(t *testing.T) {
	var h sessionspatch.History
	gen1, gen2, gen3 := new(byte), new(byte), new(byte)

	type sentRecord struct {
		event      string
		incomplete bool
		ids        []string
	}
	var liveSent []sentRecord
	var archivedSent []assistantwire.FleetArchived

	publish := func(gen *byte, readiness sessionspatch.Readiness, rows []proto.Session) bool {
		t.Helper()
		d, ok := h.Delivery("box", gen, readiness, nil, true)
		if !ok {
			return false
		}
		if !d.Begin(gen) {
			t.Fatal("rejected current generation")
		}
		archOK := d.TellArchived(archiveread.Part{}, nil, func(string, []proto.Session) {}, func(event string, params any) error {
			if event != assistantwire.EventFleetArchived {
				t.Fatalf("unexpected archive event %q", event)
			}
			archivedSent = append(archivedSent, params.(assistantwire.FleetArchived))
			return nil
		})
		event, payload := d.Prepare(assistantwire.FleetSessions{MachineID: "box", Sessions: rows}, true)
		if event == "" {
			return true
		}
		var rec sentRecord
		rec.event = event
		if event == assistantwire.EventFleetSessions {
			var msg assistantwire.FleetSessions
			if err := json.Unmarshal(payload, &msg); err != nil {
				t.Fatalf("unmarshal fleet.sessions: %v", err)
			}
			rec.incomplete = msg.Incomplete
			for _, s := range msg.Sessions {
				rec.ids = append(rec.ids, s.SessionID)
			}
		}
		liveSent = append(liveSent, rec)
		d.Finish(archOK)
		return true
	}

	row := func(id, status string) proto.Session {
		return proto.Session{MachineID: "box", SessionID: id, Status: status}
	}

	// 1. Initial complete publish on gen1.
	if !publish(gen1, sessionspatch.SourceComplete(), []proto.Session{row("s1", proto.StatusIdle), row("s2", proto.StatusIdle)}) {
		t.Fatal("initial complete publish rejected")
	}
	if len(liveSent) != 1 || liveSent[0].event != assistantwire.EventFleetSessions || liveSent[0].incomplete {
		t.Fatalf("initial live send = %+v, want complete whole list", liveSent)
	}
	if len(archivedSent) != 1 || archivedSent[0].Incomplete {
		t.Fatalf("initial archive send = %+v, want complete archive", archivedSent)
	}

	// 2. Machine goes offline on gen1 (same generation, unready): unchanged retained rows stay suppressed.
	if !publish(gen1, sessionspatch.SourceUnready(), []proto.Session{row("s1", proto.StatusIdle), row("s2", proto.StatusIdle)}) {
		t.Fatal("same-generation unready unexpectedly rejected")
	}
	if len(liveSent) != 1 {
		t.Fatalf("offline unready on same generation emitted spurious send: %+v", liveSent)
	}

	// 3. Reconnect on gen2 before initial list arrives (unready): must reject.
	if publish(gen2, sessionspatch.SourceUnready(), []proto.Session{row("s1", proto.StatusIdle), row("s2", proto.StatusIdle)}) {
		t.Fatal("unready replacement connection must be rejected")
	}
	if len(liveSent) != 1 || len(archivedSent) != 1 {
		t.Fatalf("unready replacement mutated history: live=%d archived=%d", len(liveSent), len(archivedSent))
	}

	// 4. gen2 reports partial list (s2 missing due to unlisted runtime): delivers whole Incomplete=true.
	if !publish(gen2, sessionspatch.SourcePartial(), []proto.Session{row("s1", proto.StatusIdle)}) {
		t.Fatal("partial replacement connection rejected")
	}
	if len(liveSent) != 2 || liveSent[1].event != assistantwire.EventFleetSessions || !liveSent[1].incomplete || !slices.Equal(liveSent[1].ids, []string{"s1"}) {
		t.Fatalf("partial reconnect send = %+v, want whole incomplete [s1]", liveSent[len(liveSent)-1])
	}
	if len(archivedSent) != 2 || !archivedSent[1].Incomplete {
		t.Fatalf("partial reconnect archive = %+v, want incomplete archive", archivedSent[len(archivedSent)-1])
	}

	// 5. Duplicate partial snapshot on gen2 is suppressed.
	if !publish(gen2, sessionspatch.SourcePartial(), []proto.Session{row("s1", proto.StatusIdle)}) {
		t.Fatal("same-connection partial rejected")
	}
	if len(liveSent) != 2 {
		t.Fatalf("duplicate partial snapshot was not suppressed: live=%d", len(liveSent))
	}

	// 6. New session s3 created while gen2 stays partial: delivered immediately as whole Incomplete=true (no patch).
	if !publish(gen2, sessionspatch.SourcePartial(), []proto.Session{row("s1", proto.StatusIdle), row("s3", proto.StatusWorking)}) {
		t.Fatal("new session under partial rejected")
	}
	if len(liveSent) != 3 || liveSent[2].event != assistantwire.EventFleetSessions || !liveSent[2].incomplete || !slices.Equal(liveSent[2].ids, []string{"s1", "s3"}) {
		t.Fatalf("new session under partial = %+v, want whole incomplete [s1 s3]", liveSent[len(liveSent)-1])
	}

	// 7. Second reconnect (gen3) while still persistently partial with identical rows still refreshes whole list.
	if !publish(gen3, sessionspatch.SourcePartial(), []proto.Session{row("s1", proto.StatusIdle), row("s3", proto.StatusWorking)}) {
		t.Fatal("second partial reconnect rejected")
	}
	if len(liveSent) != 4 || liveSent[3].event != assistantwire.EventFleetSessions || !liveSent[3].incomplete {
		t.Fatalf("second partial reconnect = %+v, want whole incomplete refresh", liveSent[len(liveSent)-1])
	}
	if len(archivedSent) != 3 || !archivedSent[2].Incomplete {
		t.Fatalf("second partial reconnect archive = %+v", archivedSent)
	}

	// 8. Missing runtime recovers with identical rows [s1, s3] (s2 truly gone) and Incomplete=false:
	// must emit a full complete refresh for both live and archived even though row contents match step 7.
	if !publish(gen3, sessionspatch.SourceComplete(), []proto.Session{row("s1", proto.StatusIdle), row("s3", proto.StatusWorking)}) {
		t.Fatal("complete recovery rejected")
	}
	if len(liveSent) != 5 || liveSent[4].event != assistantwire.EventFleetSessions || liveSent[4].incomplete {
		t.Fatalf("complete recovery send = %+v, want whole complete refresh", liveSent[len(liveSent)-1])
	}
	if len(archivedSent) != 4 || archivedSent[3].Incomplete {
		t.Fatalf("complete recovery archive = %+v, want complete archive", archivedSent[len(archivedSent)-1])
	}

	// 9. Subsequent update on complete gen3 resumes incremental patching.
	if !publish(gen3, sessionspatch.SourceComplete(), []proto.Session{row("s1", proto.StatusIdle), row("s3", proto.StatusDone)}) {
		t.Fatal("post-recovery update rejected")
	}
	if len(liveSent) != 6 || liveSent[5].event != assistantwire.EventFleetSessionsPatch {
		t.Fatalf("post-recovery update = %+v, want fleet.sessions_patch", liveSent[len(liveSent)-1])
	}

	// 10. Same-connection transition Complete -> Partial -> Complete with identical rows still converges.
	if !publish(gen3, sessionspatch.SourcePartial(), []proto.Session{row("s1", proto.StatusIdle), row("s3", proto.StatusDone)}) {
		t.Fatal("same-connection complete->partial rejected")
	}
	if len(liveSent) != 7 || liveSent[6].event != assistantwire.EventFleetSessions || !liveSent[6].incomplete {
		t.Fatalf("complete->partial send = %+v, want whole incomplete", liveSent[len(liveSent)-1])
	}
	if !publish(gen3, sessionspatch.SourceComplete(), []proto.Session{row("s1", proto.StatusIdle), row("s3", proto.StatusDone)}) {
		t.Fatal("same-connection partial->complete rejected")
	}
	if len(liveSent) != 8 || liveSent[7].event != assistantwire.EventFleetSessions || liveSent[7].incomplete {
		t.Fatalf("partial->complete send = %+v, want whole complete convergence", liveSent[len(liveSent)-1])
	}
}

func TestDeliveryLegacyHubWithoutCapabilityRejectsPartialReconnect(t *testing.T) {
	var h sessionspatch.History
	gen1, gen2 := new(byte), new(byte)
	rows := []proto.Session{
		{MachineID: "box", SessionID: "s1", Status: proto.StatusIdle},
		{MachineID: "box", SessionID: "s2", Status: proto.StatusIdle},
	}

	// 1. Even before first publication, a live SourcePartial snapshot is rejected
	// fail-closed when the hub lacks IncompleteSessions (e.g. after manager restart).
	if _, ok := h.Delivery("box", gen1, sessionspatch.SourcePartial(), nil, false); ok {
		t.Fatal("initial partial snapshot must be rejected when hub lacks IncompleteSessions capability")
	}

	// 2. Unready initial snapshot followed by complete snapshot delivers without setting Incomplete.
	d, ok := h.Delivery("box", gen1, sessionspatch.SourceUnready(), nil, false)
	if !ok || !d.Begin(gen1) || d.Incomplete() {
		t.Fatalf("initial unready on legacy hub = ok:%v incomplete:%v, want true/false", ok, d.Incomplete())
	}
	ev, payload := d.Prepare(assistantwire.FleetSessions{MachineID: "box", Sessions: rows[:1]}, true)
	var firstMsg assistantwire.FleetSessions
	if ev != assistantwire.EventFleetSessions || json.Unmarshal(payload, &firstMsg) != nil || firstMsg.Incomplete {
		t.Fatalf("initial legacy hub event = %q msg=%+v, want whole Incomplete=false", ev, firstMsg)
	}
	d.Finish(true)

	// 3. Completing on gen1 forces a full refresh without setting Incomplete.
	d, ok = h.Delivery("box", gen1, sessionspatch.SourceComplete(), nil, false)
	if !ok || !d.Begin(gen1) || d.Incomplete() {
		t.Fatalf("complete on gen1 = ok:%v incomplete:%v", ok, d.Incomplete())
	}
	ev, _ = d.Prepare(assistantwire.FleetSessions{MachineID: "box", Sessions: rows}, true)
	if ev != assistantwire.EventFleetSessions {
		t.Fatalf("gen1 completion event = %q, want %q", ev, assistantwire.EventFleetSessions)
	}
	d.Finish(true)

	// 4. Reconnect on gen2 while partial: rejected fail-closed so the older hub cannot evict s2.
	if _, ok := h.Delivery("box", gen2, sessionspatch.SourcePartial(), nil, false); ok {
		t.Fatal("partial reconnect must be rejected when hub lacks IncompleteSessions capability")
	}

	// 5. Complete snapshot on gen2 is accepted and delivered with Incomplete=false.
	d, ok = h.Delivery("box", gen2, sessionspatch.SourceComplete(), nil, false)
	if !ok || !d.Begin(gen2) || d.Incomplete() {
		t.Fatalf("complete reconnect on legacy hub = ok:%v incomplete:%v", ok, d.Incomplete())
	}
	ev, payload = d.Prepare(assistantwire.FleetSessions{MachineID: "box", Sessions: rows}, true)
	var completeMsg assistantwire.FleetSessions
	if ev != assistantwire.EventFleetSessions || json.Unmarshal(payload, &completeMsg) != nil || completeMsg.Incomplete {
		t.Fatalf("complete reconnect event = %q msg=%+v, want whole Incomplete=false", ev, completeMsg)
	}
	d.Finish(true)

	// 6. After History.Reset (bus reconnect), partial snapshots stay rejected fail-closed.
	h.Reset()
	if _, ok := h.Delivery("box", gen2, sessionspatch.SourcePartial(), nil, false); ok {
		t.Fatal("post-reset partial snapshot must be rejected when hub lacks IncompleteSessions capability")
	}
	d, ok = h.Delivery("box", gen2, sessionspatch.SourceComplete(), nil, false)
	if !ok || !d.Begin(gen2) || d.Incomplete() {
		t.Fatalf("post-reset complete on legacy hub = ok:%v incomplete:%v", ok, d.Incomplete())
	}
	ev, _ = d.Prepare(assistantwire.FleetSessions{MachineID: "box", Sessions: rows}, true)
	if ev != assistantwire.EventFleetSessions {
		t.Fatalf("post-reset complete event = %q, want %q", ev, assistantwire.EventFleetSessions)
	}
	d.Finish(true)
}

func TestDeliveryLegacyHubRejectsSameGenerationPartialDegradation(t *testing.T) {
	var h sessionspatch.History
	gen1 := new(byte)
	full := []proto.Session{
		{MachineID: "box", SessionID: "s1", Status: proto.StatusIdle},
		{MachineID: "box", SessionID: "s2", Status: proto.StatusIdle},
	}

	// 1. Initial complete publish on gen1 establishes patch base on the older Hub.
	d, ok := h.Delivery("box", gen1, sessionspatch.SourceComplete(), nil, false)
	if !ok || !d.Begin(gen1) || d.Incomplete() {
		t.Fatalf("initial complete on legacy hub = ok:%v incomplete:%v", ok, d.Incomplete())
	}
	ev, _ := d.Prepare(assistantwire.FleetSessions{MachineID: "box", Sessions: full}, true)
	if ev != assistantwire.EventFleetSessions {
		t.Fatalf("initial event = %q, want %q", ev, assistantwire.EventFleetSessions)
	}
	d.Finish(true)

	// 2. Same generation degrades to SourcePartial (e.g. Codex home unreadable):
	// must reject fail-closed so Prepare cannot emit a patch or whole list omitting s2.
	if _, ok := h.Delivery("box", gen1, sessionspatch.SourcePartial(), nil, false); ok {
		t.Fatal("same-generation partial snapshot must be rejected when hub lacks IncompleteSessions capability")
	}

	// 3. Same generation recovers SourceComplete with s2 intact plus a new session s3:
	// resumes normal incremental patching from the last complete base.
	recovered := append(slices.Clone(full), proto.Session{MachineID: "box", SessionID: "s3", Status: proto.StatusWorking})
	d, ok = h.Delivery("box", gen1, sessionspatch.SourceComplete(), nil, false)
	if !ok || !d.Begin(gen1) || d.Incomplete() {
		t.Fatalf("recovered complete on legacy hub = ok:%v incomplete:%v", ok, d.Incomplete())
	}
	ev, _ = d.Prepare(assistantwire.FleetSessions{MachineID: "box", Sessions: recovered}, true)
	if ev != assistantwire.EventFleetSessionsPatch {
		t.Fatalf("recovered event = %q, want %q", ev, assistantwire.EventFleetSessionsPatch)
	}
	d.Finish(true)
}

func TestRapidDeliveryReconnectPartialAndConvergenceInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var h sessionspatch.History
		allowIncomplete := rapid.Bool().Draw(rt, "hubIncompleteSessions")
		gen := new(byte)

		// Simulated Hub state for machine "m1": tracks current rows and whether
		// a disconnect marked them unknown.
		hubRows := map[string]string{} // sessionID -> status
		hubPublished := false
		genPublished := false

		// Node state: sessions on healthy runtime + optional missing runtime.
		healthy := map[string]string{}
		ext := map[string]string{}
		listed := false
		extListed := false
		nextID := 0

		buildNodeList := func() []proto.Session {
			var ids []string
			for id := range healthy {
				ids = append(ids, id)
			}
			if extListed {
				for id := range ext {
					if _, dup := healthy[id]; !dup {
						ids = append(ids, id)
					}
				}
			}
			slices.Sort(ids)
			out := make([]proto.Session, 0, len(ids))
			for _, id := range ids {
				status, ok := healthy[id]
				if !ok {
					status = ext[id]
				}
				out = append(out, proto.Session{MachineID: "m1", SessionID: id, Status: status})
			}
			return out
		}

		applyHubWhole := func(msg assistantwire.FleetSessions) {
			// An older hub without IncompleteSessions ignores msg.Incomplete and
			// always replaces its whole list.
			if !allowIncomplete || !msg.Incomplete {
				clear(hubRows)
				for _, s := range msg.Sessions {
					hubRows[s.SessionID] = s.Status
				}
				return
			}
			for _, s := range msg.Sessions {
				hubRows[s.SessionID] = s.Status
			}
		}

		applyHubPatch := func(p assistantwire.FleetSessionsPatch) {
			if p.Order != nil {
				keep := make(map[string]bool, len(*p.Order))
				for _, id := range *p.Order {
					keep[string(id)] = true
				}
				for id := range hubRows {
					if !keep[id] {
						delete(hubRows, id)
					}
				}
			}
			for id, raw := range p.Rows {
				var s proto.Session
				if err := json.Unmarshal(raw, &s); err != nil {
					rt.Fatalf("unmarshal patch row: %v", err)
				}
				hubRows[string(id)] = s.Status
			}
		}

		publishStep := func(allowFail bool) {
			readiness := sessionspatch.SourceReadiness(listed, listed && extListed)
			rows := buildNodeList()
			d, ok := h.Delivery("m1", gen, readiness, nil, allowIncomplete)
			if !ok {
				if allowIncomplete && listed {
					rt.Fatalf("live listed snapshot rejected on capable hub: readiness=(listed=%v complete=%v)", listed, extListed)
				}
				if !allowIncomplete && listed && extListed {
					rt.Fatal("complete snapshot rejected on legacy hub")
				}
				return
			}
			if !allowIncomplete && listed && !extListed {
				rt.Fatal("legacy hub accepted live partial snapshot without IncompleteSessions capability")
			}
			if !allowIncomplete && hubPublished && !genPublished && (!listed || !extListed) {
				rt.Fatalf("legacy hub accepted incomplete replacement snapshot: listed=%v complete=%v", listed, extListed)
			}
			if !allowIncomplete && d.Incomplete() {
				rt.Fatal("legacy hub delivery marked incomplete")
			}
			if !d.Begin(gen) {
				rt.Fatal("current generation rejected in Begin")
			}
			event, payload := d.Prepare(assistantwire.FleetSessions{MachineID: "m1", Sessions: rows}, true)
			if event == "" {
				return
			}
			if allowFail && rapid.Bool().Draw(rt, "failWrite") {
				d.Finish(false)
				return
			}
			switch event {
			case assistantwire.EventFleetSessions:
				var msg assistantwire.FleetSessions
				if err := json.Unmarshal(payload, &msg); err != nil {
					rt.Fatalf("unmarshal fleet.sessions: %v", err)
				}
				if !allowIncomplete && msg.Incomplete {
					rt.Fatal("sent Incomplete=true to hub without capability")
				}
				if d.Incomplete() != msg.Incomplete {
					rt.Fatalf("delivery.Incomplete()=%v != wire %v", d.Incomplete(), msg.Incomplete)
				}
				applyHubWhole(msg)
			case assistantwire.EventFleetSessionsPatch:
				if d.Incomplete() {
					rt.Fatal("emitted fleet.sessions_patch for incomplete delivery")
				}
				var p assistantwire.FleetSessionsPatch
				if err := json.Unmarshal(payload, &p); err != nil {
					rt.Fatalf("unmarshal fleet.sessions_patch: %v", err)
				}
				applyHubPatch(p)
			default:
				rt.Fatalf("unexpected event %q", event)
			}
			d.Finish(true)
			hubPublished = true
			genPublished = true
		}

		steps := rapid.IntRange(8, 35).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 8).Draw(rt, "op")
			switch op {
			case 0: // Create a session on the healthy runtime and publish if listed.
				nextID++
				id := fmt.Sprintf("h-%d", nextID)
				healthy[id] = proto.StatusWorking
				if listed {
					canDeliver := allowIncomplete || extListed
					publishStep(false)
					if canDeliver {
						if got := hubRows[id]; got != proto.StatusWorking {
							rt.Fatalf("new healthy session %s not visible on Hub immediately (cap=%v listed=%v complete=%v): got %q", id, allowIncomplete, listed, extListed, got)
						}
					}
				}
			case 1: // Update an existing healthy session status.
				if len(healthy) > 0 {
					ids := make([]string, 0, len(healthy))
					for id := range healthy {
						ids = append(ids, id)
					}
					slices.Sort(ids)
					id := ids[rapid.IntRange(0, len(ids)-1).Draw(rt, "healthyIdx")]
					statuses := []string{proto.StatusWorking, proto.StatusIdle, proto.StatusDone}
					nextStatus := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, "status")]
					healthy[id] = nextStatus
					if listed {
						canDeliver := allowIncomplete || extListed
						publishStep(false)
						if canDeliver {
							if got := hubRows[id]; got != nextStatus {
								rt.Fatalf("updated healthy session %s status = %q, want %q", id, got, nextStatus)
							}
						}
					}
				}
			case 2: // Add or modify a session on the external runtime.
				nextID++
				ext[fmt.Sprintf("e-%d", nextID)] = proto.StatusIdle
			case 3: // Node disconnects and reconnects on a new generation (initially unready).
				for id, st := range hubRows {
					if st != proto.StatusOffline {
						hubRows[id] = proto.StatusUnknown
					}
				}
				gen = new(byte)
				genPublished = false
				listed = false
				extListed = false
				// Unready publish attempt must not clear unknown rows once previously published.
				wasPublished := hubPublished
				before := make(map[string]string, len(hubRows))
				for k, v := range hubRows {
					before[k] = v
				}
				publishStep(false)
				if wasPublished {
					if len(hubRows) != len(before) {
						rt.Fatalf("unready replacement changed Hub row count: %d -> %d", len(before), len(hubRows))
					}
					for id, st := range before {
						if hubRows[id] != st {
							rt.Fatalf("unready replacement mutated Hub row %s: %q -> %q", id, st, hubRows[id])
						}
					}
				}
			case 4: // Reconnected node supplies its first partial list (external runtime still unlisted).
				listed = true
				extListed = false
				knownBefore := make([]string, 0, len(hubRows))
				for id := range hubRows {
					knownBefore = append(knownBefore, id)
				}
				publishStep(false)
				// On a capable hub (via Incomplete merge) or a legacy hub (via fail-closed
				// rejection), no previously known session may ever be evicted by a partial list.
				for _, id := range knownBefore {
					if _, ok := hubRows[id]; !ok {
						rt.Fatalf("partial publish evicted previously known Hub session %s (cap=%v)", id, allowIncomplete)
					}
				}
				if allowIncomplete {
					for id, want := range healthy {
						if got := hubRows[id]; got != want {
							rt.Fatalf("partial publish left healthy session %s at %q, want %q", id, got, want)
						}
					}
				}
			case 5: // Missing external runtime recovers (may keep or drop earlier ext sessions).
				if rapid.Bool().Draw(rt, "dropExt") {
					clear(ext)
				}
				listed = true
				extListed = true
				publishStep(false)
				// After complete publish, Hub must converge to exact equality with node list.
				wantRows := buildNodeList()
				if len(hubRows) != len(wantRows) {
					rt.Fatalf("complete publish did not converge count: hub=%v node=%v", hubRows, wantRows)
				}
				for _, s := range wantRows {
					if got := hubRows[s.SessionID]; got != s.Status {
						rt.Fatalf("complete publish mismatch for %s: hub=%q node=%q", s.SessionID, got, s.Status)
					}
				}
			case 6: // Same-connection transient incompleteness (e.g. optional Codex home unavailable).
				if listed {
					extListed = false
					knownBefore := make([]string, 0, len(hubRows))
					for id := range hubRows {
						knownBefore = append(knownBefore, id)
					}
					publishStep(false)
					for _, id := range knownBefore {
						if _, ok := hubRows[id]; !ok {
							rt.Fatalf("same-connection incomplete publish evicted Hub session %s (cap=%v)", id, allowIncomplete)
						}
					}
				}
			case 7: // Publish with possible transient bus failure and retry.
				publishStep(true)
			case 8: // Manager bus reconnects (History.Reset) while Hub retains existing rows.
				h.Reset()
				hubPublished = false
				genPublished = false
				if listed && !extListed {
					knownBefore := make([]string, 0, len(hubRows))
					for id := range hubRows {
						knownBefore = append(knownBefore, id)
					}
					publishStep(false)
					for _, id := range knownBefore {
						if _, ok := hubRows[id]; !ok {
							rt.Fatalf("post-reset partial publish evicted Hub session %s (cap=%v)", id, allowIncomplete)
						}
					}
				}
			}
		}

		// Final convergence check: once node recovers complete, Hub matches exact truth.
		listed = true
		extListed = true
		publishStep(false)
		wantRows := buildNodeList()
		if len(hubRows) != len(wantRows) {
			rt.Fatalf("final convergence count mismatch: hub=%v node=%v", hubRows, wantRows)
		}
		for _, s := range wantRows {
			if got := hubRows[s.SessionID]; got != s.Status {
				rt.Fatalf("final convergence mismatch for %s: hub=%q node=%q", s.SessionID, got, s.Status)
			}
		}
	})
}
