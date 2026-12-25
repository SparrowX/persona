package integration_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type noGivenIDDevices struct{ busDevices }

func (noGivenIDDevices) NodeAnnounced(_, capability string) bool {
	return capability != nodeproto.VisitorGivenID
}

// A visitor's conversation on Kiro, and the Agents it starts on Hermes and Kiro, run under the ids they are
// given: the visitor's before the computer is asked, with none of the owner's tools, also after a restart.
func TestVisitorsOnRuntimesThatTakeAnID(t *testing.T) {
	w := newVisitorWorld(t)
	on := func(name, source, agent string, conversations bool) proto.Launcher {
		return proto.Launcher{Name: name, Source: source, Agent: agent, Assistant: conversations, PromptOptional: true}
	}
	launchers := []proto.Launcher{on("kiro", "kiro", "kiro", true), on("hermes", "hermes", "hermes", false)}
	w.hub.fleetTestHub.mu.Lock()
	w.hub.launchers["server"] = append(w.hub.launchers["server"], launchers...)
	w.hub.fleetTestHub.mu.Unlock()
	var allowed []proto.DiscoveredOptInEntry
	for _, l := range launchers {
		allowed = append(allowed, proto.DiscoveredOptInEntry{Machine: "server", Launcher: l.Name, Enabled: true})
	}
	must(t, w.db.PutSetting(t.Context(), "execution.discovered_opt_in", map[string]any{"initialized": true, "version": 1, "enabled": allowed}))
	must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(models.PurposeLarkxGuest), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.kiro"}}))
	devices := busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}
	peer := overBusWithDevices(w, piVisitorDevices{devices})
	var full string
	w.hub.on(func(method, id string) {
		if method == assistant.DeviceAssistantSend {
			full = id
		}
		if w.keptStart(id) == "" {
			t.Errorf("%s of %s reached the computer before it was kept as the visitor's", method, id)
		}
	}, nil)
	var out map[string]any
	must(t, peer.Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{
		RequestID: "req_given", MessageID: "msg_given", ChatID: "oc_given", SenderID: assistantwire.LarkxDMSenderID("ou_given"),
		Question: "How is the project?", Mode: "auto", Review: "rules", FullSession: true, ExpiresAt: time.Now().Add(time.Hour)}, &out))
	w.hub.settle()
	if !strings.HasPrefix(full, "kiro-") {
		t.Fatalf("no conversation on Kiro: %q", full)
	}
	ids := []string{full}
	for _, l := range launchers {
		text, denied := w.on("visitor", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/`+l.Name+`","launcher":"`+l.Name+`","prompt":"check the project"}`)
		w.hub.settle()
		starts := w.hub.agentStarts()
		if denied || len(starts) == 0 {
			t.Fatalf("%s: %s", l.Name, text)
		}
		p := starts[len(starts)-1]
		id, _ := p["session_id"].(string)
		if p["launcher"] != l.Name || p["visitor"] != true || p["visitor_runtime"] != l.Source || id == "" || w.keptStart(id) == "" || !strings.Contains(text, id) {
			t.Errorf("%s was sent unbound: %v (%s)", l.Name, p, text)
		}
		ids = append(ids, id)
	}
	check := func(when string) {
		for _, id := range ids {
			c := w.on(when, id, id == full)
			if slices.Contains(c.Tools(), "mail_list") || !refusedMail(w, c) {
				t.Errorf("%s: %s has the owner's tools", when, id)
			}
		}
	}
	check("the visitor")
	w.hub.on(nil, nil)
	w.answersUnder("another-session")
	if text, denied := w.on("visitor", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/other","launcher":"hermes","prompt":"check the project"}`); !denied || strings.Contains(text, "another-session") ||
		w.keptStart("another-session") != "" || !slices.ContainsFunc(w.stoppedNow(), func(s string) bool { return strings.Contains(s, "another-session") }) {
		t.Errorf("an answer under another id was not stopped and refused: %s; stopped %v", text, w.stoppedNow())
	}
	w.answersUnder("")
	w.hub.settle()
	w.restart(w.db)
	check("after a restart")
	w.devices = func() assistant.Devices { return noGivenIDDevices{devices} }
	w.restart(w.db)
	before := len(w.hub.agentStarts())
	if _, denied := w.on("on an older computer", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/old","launcher":"hermes","prompt":"check the project"}`); !denied || len(w.hub.agentStarts()) != before {
		t.Error("started on a computer that does not hold the runtime to its id")
	}
}
