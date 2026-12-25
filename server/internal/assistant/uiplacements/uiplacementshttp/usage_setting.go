package uiplacementshttp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/usage"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

var errUsageQuery = errors.New("use get with a concrete Web scope and one placement owner")
var errUsageUnavailable = errors.New("control counts unavailable on this manager")

// usageSettingsQuery is the plain persona_settings read input for
// appearance.ui_placements_usage. It is a normal read-only key: the tool catalog and the
// model decide when to call it, exactly like assistant.capability_usage.
type usageSettingsQuery struct {
	Owner  w.UIPlacementOwnerKind `json:"owner"`
	Scope  w.UIPlacementScope     `json:"scope"`
	Window string                 `json:"window,omitempty"`
	Region w.UIPlacementRegionID  `json:"region_id,omitempty"`
	Cursor string                 `json:"cursor,omitempty"`
}

// usageSettingsRow is the complete Agent-facing aggregate fact. Only the raw counts are
// projected: direct activations, overflow activations and their sum. There is no tier, score
// or recommendation; layout edits keep using appearance.ui_placements and its approval flow.
type usageSettingsRow struct {
	ID       string `json:"id"`
	Direct   int64  `json:"direct"`
	Overflow int64  `json:"overflow"`
	Total    int64  `json:"total"`
}

// usageSettingsReport is the bounded page returned to the Agent. The cursor is opaque and
// carries the (region_id, entry_id) keyset position even though rows project id only.
type usageSettingsReport struct {
	Owner        w.UIPlacementOwnerKind `json:"owner"`
	Scope        w.UIPlacementScope     `json:"scope"`
	Window       string                 `json:"window"`
	Enabled      bool                   `json:"enabled"`
	FirstDay     string                 `json:"first_day_utc"`
	LastDay      string                 `json:"last_day_utc"`
	ObservedOnly bool                   `json:"observed_only"`
	Rows         []usageSettingsRow     `json:"rows"`
	Cursor       string                 `json:"cursor,omitempty"`
}

func (s Setting) UsageAvailable(ctx context.Context) bool {
	return s.Available(ctx) || (s.hello(ctx).UIPlacementHubScope != "" && s.manager != "" && s.store() != nil)
}

// GetUsage is deliberately separate from Get. Discovery, ordinary reads, proposals and
// audit snapshots must never query usage or receive any usage-dependent metadata.
func (s Setting) GetUsage(ctx context.Context, raw json.RawMessage) (string, error) {
	var q usageSettingsQuery
	if len(raw) > 2048 || jsonv2.Unmarshal(raw, &q, jsonv2.RejectUnknownMembers(true)) != nil ||
		!usageScope(q.Scope) || !q.Owner.Valid() || (q.Window != "" && q.Window != "7d" && q.Window != "30d") {
		return "", errUsageQuery
	}
	var after *usage.Position
	if q.Cursor != "" {
		position, ok := decodeUsageCursor(q.Cursor)
		if !ok || position.Region() == "" || position.ID() == "" || (q.Region != "" && q.Region != position.Region()) {
			return "", errUsageQuery
		}
		after = &position
	}
	window := "30d"
	if q.Window == "7d" {
		window = "7d"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var owner w.UIPlacementOwnerRef
	var st Store
	var rec w.UIPlacementRecommendation
	if q.Owner == w.UIPlacementOwnerKindAssistantPrivate {
		owner = w.UIPlacementOwnerRef{Kind: q.Owner, HubScope: s.hello(ctx).UIPlacementHubScope, ManagerID: s.manager}
		if owner.HubScope == "" || owner.ManagerID == "" {
			return "", errUsageUnavailable
		}
		st = s.store()
		if st == nil {
			return "", errUsageUnavailable
		}
		var err error
		rec, err = privateRecommendation(ctx, st)
		if err != nil {
			return "", errUsageUnavailable
		}
	} else {
		owner, st = s.source(ctx)
		if st == nil {
			return "", errUsageUnavailable
		}
		rec = presentationRecommendation(publicRecommendation(), true)
	}
	db, ok := st.(usage.Database)
	if !ok {
		return "", errUsageUnavailable
	}
	allowed, err := usageTargets(owner, rec, q.Scope)
	if err != nil {
		return "", errUsageUnavailable
	}
	page, err := usage.Read(ctx, db, owner, usage.NewQuery(q.Owner, q.Scope, q.Window, q.Region, after), allowed, time.Now())
	if err != nil {
		return "", errUsageUnavailable
	}
	return encodeUsageSettings(page, window)
}

// usageCursorSep separates the region and entry id inside the opaque cursor. Dotted IDs never
// contain a NUL byte.
const usageCursorSep = "\x00"

func encodeUsageCursor(p usage.Position) string {
	return base64.RawURLEncoding.EncodeToString([]byte(p.Region().String() + usageCursorSep + p.ID().String()))
}

func decodeUsageCursor(cursor string) (usage.Position, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return usage.Position{}, false
	}
	i := bytes.IndexByte(raw, 0)
	if i <= 0 || i == len(raw)-1 {
		return usage.Position{}, false
	}
	return usage.NewPosition(w.UIPlacementRegionID(raw[:i]), w.UIPlacementID(raw[i+1:])), true
}

const maxUsageBytes = 4096

func encodeUsageSettings(page usage.Report, window string) (string, error) {
	rows := make([]usageSettingsRow, 0, len(page.Rows()))
	positions := make([]usage.Position, 0, len(page.Rows()))
	for _, total := range page.Rows() {
		rows = append(rows, usageSettingsRow{
			ID:       total.ID().String(),
			Direct:   total.Direct(),
			Overflow: total.Overflow(),
			Total:    total.Sum(),
		})
		positions = append(positions, total.Position())
	}
	report := usageSettingsReport{
		Owner:        page.Owner(),
		Scope:        page.Scope(),
		Window:       window,
		Enabled:      page.Enabled(),
		FirstDay:     page.FirstDay(),
		LastDay:      page.LastDay(),
		ObservedOnly: page.ObservedOnly(),
		Rows:         rows,
	}
	// The storage layer already keysets at its page size; carry its cursor unless the byte
	// budget below trims rows, in which case the cursor moves to the last row kept.
	if page.Next() != nil {
		report.Cursor = encodeUsageCursor(*page.Next())
	}
	for {
		body, err := json.Marshal(report)
		if err != nil {
			return "", errUsageUnavailable
		}
		if len(body) <= maxUsageBytes {
			return string(body), nil
		}
		if len(report.Rows) <= 1 {
			return "", errUsageUnavailable
		}
		kept := len(report.Rows) - 1
		report.Rows = report.Rows[:kept]
		report.Cursor = encodeUsageCursor(positions[kept-1])
	}
}
