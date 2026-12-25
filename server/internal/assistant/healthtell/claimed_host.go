package healthtell

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ClaimHost is the root's narrow surface for the CLAIMED Health tools, draft cards and view projection. The component
// never imports the assistant root package; the root implements these callbacks and reaches the component only through
// its exported methods.
type ClaimHost interface {
	platform.Base

	Claimed(ctx context.Context) bool
	ClaimSpaceKnown(ctx context.Context, machine, session string) (string, bool)
	ClaimGuest(ctx context.Context, machine, session string) (bool, error)
	ClaimVisitor(ctx context.Context, machine, session string) string
	ClaimViewStore() views.ViewStore
	ClaimToolSource() any
	ClaimConversationEvent(ctx context.Context, conversation string, ev assistantwire.AssistantViewEvent)
	ClaimCardShown(ctx context.Context, card assistantwire.StrengthCard)
	// LegacyHealthOn reports the compiled module owns Health (the LEGACY authority).
	LegacyHealthOn(ctx context.Context) bool
	// LegacyTool runs one native Health tool in the compiled module.
	LegacyTool(ctx context.Context, call healthhost.ToolCall) (string, error)
	// LegacyWorkoutReport renders one report through the compiled module.
	LegacyWorkoutReport(ctx context.Context, id, language string) (assistantwire.StrengthReportPrompt, bool, error)
	// LegacyCardAction runs one card settlement in the compiled module.
	LegacyCardAction(ctx context.Context, in healthhost.CardAction) (healthhost.CardResult, error)
}

// SetClaimHost wires the root callbacks for claimed tool and card handling.
func (c *Component) SetClaimHost(h ClaimHost) { c.claim = h }

func (c *Component) claimHost() ClaimHost { return c.claim }

// SpaceCall derives the trusted caller evidence for native Health tool listing and execution. Every field is
// host-derived from the live session, node attestation and caller identity; tool arguments can never set them.
func (c *Component) SpaceCall(ctx context.Context, machine, session string) exttools.SpaceCall {
	h := c.claimHost()
	space, known := h.ClaimSpaceKnown(ctx, machine, session)
	if machine == "" && session == "" {
		known = true
	}
	guest, err := h.ClaimGuest(ctx, machine, session)
	if err != nil {
		guest = true // an unreadable caller identity fails closed
	}
	assistant, marked := connector.ToolCallAssistantOf(ctx)
	if !marked {
		assistant = true // in-process/internal callers keep the historical assistant route
	}
	return exttools.NewSpaceCall(assistant, space, known, session, guest, h.ClaimVisitor(ctx, machine, session) != "")
}

// AuthorizeTool applies the shared Health predicate to one native tool call.
func (c *Component) AuthorizeTool(ctx context.Context, machine, session string) bool {
	h := c.claimHost()
	decision := NewSpacePolicy(h.ClaimToolSource()).Authorize(ctx, c.SpaceCall(ctx, machine, session))
	return decision.Allow()
}

// HealthSpaceBinding returns the restricted binding for the builtin Health space, or an empty binding when the
// shared predicate denies the caller.
func (c *Component) HealthSpaceBinding(ctx context.Context, known bool, session string) exttools.SpaceBinding {
	h := c.claimHost()
	call := AdmitEvidence(true, identity.SpaceHealth, known, session, false, false)
	binding, _ := NewSpacePolicy(h.ClaimToolSource()).HealthBinding(ctx, call)
	return binding
}

// Tool dispatches one native Health tool: the compiled module in LEGACY, the claimed plugin otherwise.
func (c *Component) Tool(ctx context.Context, call healthhost.ToolCall) (string, error) {
	h := c.claimHost()
	if h.LegacyHealthOn(ctx) {
		return h.LegacyTool(ctx, call)
	}
	if !h.Claimed(ctx) {
		return "", errors.New("unknown tool " + call.Name)
	}
	return c.InvokeTool(ctx, call)
}

// InvokeTool runs one claimed native Health tool and persists any draft card the plugin returns.
func (c *Component) InvokeTool(ctx context.Context, call healthhost.ToolCall) (string, error) {
	h := c.claimHost()
	evidence := c.SpaceCall(ctx, call.Machine, call.Session)
	if decision := NewSpacePolicy(h.ClaimToolSource()).Authorize(ctx, evidence); !decision.Allow() {
		return "", errors.New(call.Name + " is only available in a known Health conversation")
	}
	result, err := healthhost.NewToolCompat(h.ClaimToolSource()).InvokeNamedTool(
		ctx, call.Name, call.Session, string(h.Lang(ctx)), call.Args,
	)
	if err != nil {
		return "", err
	}
	if draft := result.Draft(); draft != nil {
		c.persistDraft(ctx, call.Machine, call.Session, draft)
	}
	return result.Result(), nil
}

// persistDraft creates the Manager-owned live Assistant view row for a plugin strength draft, mirroring the legacy
// store transaction that wrote both the draft and its card. The plugin never writes this table.
func (c *Component) persistDraft(ctx context.Context, machine, session string, draft *healthhost.ToolCardDraft) {
	h := c.claimHost()
	if draft == nil || draft.CardID() == "" || len(draft.View()) == 0 || machine == "" || session == "" {
		return
	}
	// The plugin scopes the draft to the conversation the host sent; never accept a card bound elsewhere.
	if draft.ConversationID() != "" && draft.ConversationID() != session {
		h.Logf("Health draft card conversation mismatch: plugin=%q host=%q", draft.ConversationID(), session)
		return
	}
	st := h.ClaimViewStore()
	if st == nil {
		return
	}
	now := time.Now().UTC()
	feedID := "health-view-" + randomHex(16)
	row := db.AssistantViewRow{
		ID: draft.CardID(), Conversation: session, MachineID: machine, View: draft.View(),
		Version: draft.Version(), CreatedAt: now, UpdatedAt: now,
	}
	if existing, err := st.AssistantView(ctx, session, draft.CardID()); err == nil && existing != nil {
		row = *existing // a replayed draft tool call must not create a second card
	} else if err != nil && !errors.Is(err, db.ErrAssistantViewNotFound) {
		h.Logf("Health draft card read: %v", err)
		return
	} else {
		feed := db.FeedRow{ID: feedID, Conversation: session, At: now, Kind: "view", Ref: draft.CardID()}
		if err := st.CreateAssistantView(ctx, row, feed); err != nil {
			h.Logf("Health draft card create: %v", err)
			return
		}
	}
	h.ClaimCardShown(ctx, assistantwire.StrengthCard{
		ID: draft.CardID(), Conversation: session, MachineID: machine, View: draft.View(),
		Version: row.Version, FeedID: feedID, At: row.CreatedAt,
	})
}

// WorkoutReport renders the report: the compiled module in LEGACY, the claimed plugin otherwise; found=false is a
// clean empty answer.
func (c *Component) WorkoutReport(ctx context.Context, id, language string) (assistantwire.StrengthReportPrompt, bool, error) {
	h := c.claimHost()
	if h.LegacyHealthOn(ctx) {
		return h.LegacyWorkoutReport(ctx, id, language)
	}
	if !h.Claimed(ctx) {
		// Never silently read the legacy tables when the plugin owns Health.
		return assistantwire.StrengthReportPrompt{}, false, nil
	}
	report, err := healthhost.NewToolCompat(h.ClaimToolSource()).WorkoutReport(ctx, id, language)
	if err != nil {
		return assistantwire.StrengthReportPrompt{}, false, err
	}
	if !report.Found() {
		return assistantwire.StrengthReportPrompt{}, false, nil
	}
	start, parseErr := parseReportStartDay(report.StartDay(), h.Location(ctx))
	if parseErr != nil {
		start = time.Time{}
	}
	return assistantwire.StrengthReportPrompt{Prompt: report.Prompt(), Start: start}, true, nil
}

// parseReportStartDay keeps the plugin's reported local day in the owner/Health
// location. Parsing it as UTC midnight would move a negative-offset day (for
// example America/Los_Angeles) to the previous calendar day when formatted
// again in the owner zone, misrouting the training chat.
func parseReportStartDay(day string, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	return time.ParseInLocation("2006-01-02", day, loc)
}

// CardAction settles one strength card bundle: the compiled module in LEGACY, the plugin in CLAIMED. The handler
// never enters the generic action outbox or starts an assistant turn.
func (c *Component) CardAction(w http.ResponseWriter, r *http.Request, st views.ViewActionStore, conversation, key string, in views.ViewActionInput) {
	ctx := r.Context()
	if in.ExpectedVersion < 1 || in.Page != "" || len(in.Values) > 0 || (in.Action != "save" && in.Action != "discard") {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-health_strength.invalid_action"))
		return
	}
	if c.claimHost().LegacyHealthOn(ctx) {
		c.legacyCardAction(w, r, st, conversation, key, in)
		return
	}
	c.claimedCardAction(w, r, st, conversation, key, in)
}

// claimedCardAction settles one bundle in the plugin (receipt-first), then CAS-updates the Manager-owned Assistant
// View projection. A lost CAS only replays the projection; the plugin receipt prevents duplicate records.
func (c *Component) claimedCardAction(w http.ResponseWriter, r *http.Request, st views.ViewActionStore, conversation, key string, in views.ViewActionInput) {
	h := c.claimHost()
	ctx := r.Context()
	if !h.Claimed(ctx) {
		apierr.WriteBody(w, http.StatusNotFound, apierr.Body(http.StatusNotFound, "not_found", i18n.Err("assistant-health_strength.unavailable")))
		return
	}
	row, v, ok := views.StoredCard(w, r, st, conversation, key, 0)
	if !ok {
		return
	}
	if session, known := h.Session(ctx, row.MachineID, conversation); known && spacework.RunSpace(session) != identity.SpaceHealth {
		apierr.WriteBody(w, http.StatusForbidden, apierr.Body(http.StatusForbidden, "permission_denied", i18n.Err("assistant-health_strength.not_health")))
		return
	}
	declared := false
	for _, a := range wire.Actions(v) {
		if a.ID == in.Action && a.Reply != "" {
			declared = true
		}
	}
	settlement, err := healthhost.NewToolCompat(h.ClaimToolSource()).SettleCard(ctx, healthhost.NewCardActionRequest(
		key, conversation, in.Action, in.ExpectedVersion, in.ClientMsgID, declared, string(h.Lang(ctx)),
	))
	if err != nil {
		var httpErr *healthhost.CompatHTTPError
		if errors.As(err, &httpErr) && httpErr.Status() == http.StatusNotFound {
			apierr.WriteBody(w, http.StatusNotFound, apierr.Body(http.StatusNotFound, "not_found", i18n.Err("assistant-health_strength.not_found")))
			return
		}
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	if raw := settlement.View(); raw != nil {
		projection, applyErr := ApplySettlement(ctx, st, row, settlement, time.Now())
		if applyErr != nil {
			if errors.Is(applyErr, ErrCardNotLive) {
				// An immutable transcript block cannot be CAS-written; still deliver the plugin's projection event.
				c.broadcastView(ctx, row, raw, settlement.At())
			} else {
				apierr.Write(w, http.StatusServiceUnavailable, applyErr)
				return
			}
		} else if projection != nil && projection.Row() != nil {
			c.broadcastView(ctx, projection.Row(), projection.View(), settlement.At())
		}
	}
	at, _ := time.Parse(time.RFC3339, settlement.At())
	actionRow := db.AssistantViewActionRow{
		Conversation: conversation, Key: key, Action: settlement.Action(), ClientMsgID: settlement.CommandID(),
		Values: json.RawMessage(`{}`), Status: "sent", At: at, UpdatedAt: at, Version: settlement.Version(),
	}
	switch settlement.Outcome() {
	case "done":
		apierr.WriteJSON(w, map[string]any{"action": views.WireViewAction(actionRow)})
	case "answered":
		views.WriteAlreadyAnswered(w, actionRow)
	case "changed":
		views.ViewChangedNow(w, r, st, conversation, key)
	case "invalid_draft", "invalid":
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-health_strength.invalid_draft"))
	case "not_found":
		apierr.WriteBody(w, http.StatusNotFound, apierr.Body(http.StatusNotFound, "not_found", i18n.Err("assistant-health_strength.not_found")))
	default:
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-health_strength.invalid_action"))
	}
}

// broadcastView emits the same AssistantViewChanged event the legacy module used after a card commit.
func (c *Component) broadcastView(ctx context.Context, row *db.AssistantViewRow, raw json.RawMessage, atText string) {
	h := c.claimHost()
	v, err := wire.ParseAssistantView(raw)
	if err != nil {
		h.Logf("Health card view: %v", err)
		return
	}
	at, err := time.Parse(time.RFC3339, atText)
	if err != nil || at.IsZero() {
		at = row.UpdatedAt
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if row.CreatedAt.IsZero() {
		row.CreatedAt = at
	}
	h.ClaimConversationEvent(ctx, row.Conversation, assistantwire.AssistantViewEvent{
		Conversation: wireids.ConversationID(row.Conversation), Type: assistantwire.AssistantViewChanged,
		View: wire.AssistantView{ID: row.ID, Conversation: row.Conversation, Version: row.Version, View: *v, CreatedAt: row.CreatedAt, UpdatedAt: at},
	})
}

// legacyCardAction is the compiled module path; its behavior is unchanged.
func (c *Component) legacyCardAction(w http.ResponseWriter, r *http.Request, st views.ViewActionStore, conversation, key string, in views.ViewActionInput) {
	h := c.claimHost()
	ctx := r.Context()
	// Settlement receipts must be checked before rejecting the old version carried by a retry.
	row, v, ok := views.StoredCard(w, r, st, conversation, key, 0)
	if !ok {
		return
	}
	if session, known := h.Session(ctx, row.MachineID, conversation); known && spacework.RunSpace(session) != identity.SpaceHealth {
		apierr.WriteBody(w, http.StatusForbidden, apierr.Body(http.StatusForbidden, "permission_denied", i18n.Err("assistant-health_strength.not_health")))
		return
	}
	declared := false
	for _, a := range wire.Actions(v) {
		if a.ID == in.Action && a.Reply != "" {
			declared = true
		}
	}
	res, err := h.LegacyCardAction(ctx, healthhost.CardAction{Conversation: conversation, Key: key, Action: in.Action, ClientMsgID: in.ClientMsgID, Version: in.ExpectedVersion, Declared: declared})
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	a := db.AssistantViewActionRow{Conversation: conversation, Key: key, Action: res.Action, ClientMsgID: res.ClientMsgID, Values: json.RawMessage(`{}`), Status: "sent", At: res.At, UpdatedAt: res.At, Version: res.Version}
	switch res.Outcome {
	case "done":
		apierr.WriteJSON(w, map[string]any{"action": views.WireViewAction(a)})
	case "answered":
		views.WriteAlreadyAnswered(w, a)
	case "changed":
		views.ViewChangedNow(w, r, st, conversation, key)
	case "invalid_draft":
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-health_strength.invalid_draft"))
	case "not_found":
		apierr.WriteBody(w, http.StatusNotFound, apierr.Body(http.StatusNotFound, "not_found", i18n.Err("assistant-health_strength.not_found")))
	default:
		apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-health_strength.invalid_action"))
	}
}
