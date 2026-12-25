package extmgr

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Read-only compatibility view for older clients (#41174, Part of #38391). Core no longer recommends or sets up
// any particular speech vendor: speech and voice onboarding belongs to the speech extensions themselves. The GET route
// stays for rolling upgrades (the older clients still read its offer field), but offer is never populated. The wire
// shape and its generated Go/TS types stay until Harmony and Apple have removed their consumers; see
// schema/wire/speech-setup.schema.json.

// speechSetupRoutes registers the route on the manager's API mux. The pattern is a literal so the hub's route-scope
// scan reads it; its scope is "-" (full credentials only). While the manager is away, clients show what they showed
// before (no readiness).
func (h *Manager) speechSetupRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/extensions/-/speech-setup", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, h.speechSetup(r.Context(), h.requestLang(r)))
	})
}

// speechSetup is the readiness-only answer in language l.
func (h *Manager) speechSetup(ctx context.Context, l i18n.Lang) extwire.SpeechSetup {
	out := extwire.SpeechSetup{}
	ps := h.extensions
	if ps == nil || ps.reg == nil {
		return out
	}
	ctx = i18n.With(ctx, l)
	for _, p := range ps.reg.List() {
		if !p.Record.Enabled || p.Full == nil {
			continue
		}
		if v := ps.summaryView(ctx, p); v.Kind == "voice" && (v.Status == host.StateRunning || v.Status == host.StateStopped) {
			out.Calls.Ready = true
			break
		}
	}
	choice, known := h.meetingChoice(ctx)
	out.Meetings.Ready = known && choice.Ready
	return out
}

// meetingChoice is the assistant's meeting transcription choice and whether it transcribes now; not known while the
// assistant does not answer.
func (h *Manager) meetingChoice(ctx context.Context) (assistantwire.MeetingTranscriptionChoice, bool) {
	res, err := buswire.Call(ctx, assistantCaller(h.callAssistant), assistantwire.MeetingTranscriptionChoiceMethod, assistantwire.MeetingTranscriptionChoose{})
	return res, err == nil
}
