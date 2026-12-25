package healthtell

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
)

// CardStore is the durable Assistant view projection the Manager owns for Health cards.
type CardStore interface {
	AssistantCard(ctx context.Context, conversation, key string) (*db.AssistantViewRow, error)
	UpdateAssistantView(ctx context.Context, conversation, id string, expected int64, view json.RawMessage, at time.Time) (*db.AssistantViewRow, error)
}

// CardSettler is the claimed plugin's settlement endpoint.
type CardSettler interface {
	SettleCard(ctx context.Context, in healthhost.CardActionRequest) (healthhost.CardSettlement, error)
}

// ErrCardNotLive says the card is an immutable transcript block rather than a live Assistant view; the host cannot
// CAS-update it. Claimed cards are created as live rows, so this only happens for legacy/foreign cards.
var ErrCardNotLive = errors.New("health card is not a live assistant view")

// CardProjection is the result of persisting one settlement's view. Replayed means the business settlement was
// already committed and this write only reconciled the stale projection (no plugin action or record was repeated).
type CardProjection struct {
	row      *db.AssistantViewRow
	replayed bool
	view     json.RawMessage
}

// Row is the committed live view row after the projection.
func (p CardProjection) Row() *db.AssistantViewRow { return p.row }

// View is the compact projected view JSON.
func (p CardProjection) View() json.RawMessage { return p.view }

// Replayed says the settlement only replayed an already-committed view.
func (p CardProjection) Replayed() bool { return p.replayed }

// ApplySettlement CAS-updates the live Assistant view from the plugin's settled projection. It never invokes the
// plugin again: on a version conflict it either recognizes an already-current projection (replay only) or retries
// the projection write once against the fresh version.
func ApplySettlement(ctx context.Context, store CardStore, row *db.AssistantViewRow, settlement healthhost.CardSettlement, now time.Time) (*CardProjection, error) {
	if row == nil || len(settlement.View()) == 0 {
		return nil, nil
	}
	view := compactJSON(settlement.View())
	at := now
	if t, err := time.Parse(time.RFC3339, settlement.At()); err == nil && !t.IsZero() {
		at = t
	}
	updated, err := store.UpdateAssistantView(ctx, row.Conversation, row.ID, row.Version, view, at)
	if err == nil {
		return &CardProjection{row: updated, view: view}, nil
	}
	if !errors.Is(err, db.ErrAssistantViewVersion) {
		if errors.Is(err, db.ErrAssistantViewNotFound) {
			return nil, ErrCardNotLive
		}
		return nil, err
	}
	// The CAS lost: the business settlement is already durable in the plugin (receipt-first), so reconcile the
	// projection only. Re-read the winner and adopt its version; never re-run the settlement.
	conflictErr := err
	current, err := store.AssistantCard(ctx, row.Conversation, row.ID)
	if err != nil {
		return nil, err
	}
	if current == nil || current.Version < row.Version {
		return nil, conflictErr
	}
	if jsonEqual(current.View, view) {
		return &CardProjection{row: current, replayed: true, view: current.View}, nil
	}
	updated, err = store.UpdateAssistantView(ctx, current.Conversation, current.ID, current.Version, view, at)
	if err != nil {
		if errors.Is(err, db.ErrAssistantViewVersion) {
			latest, readErr := store.AssistantCard(ctx, row.Conversation, row.ID)
			if readErr != nil {
				return nil, readErr
			}
			if jsonEqual(latest.View, view) {
				return &CardProjection{row: latest, replayed: true, view: latest.View}, nil
			}
			return nil, err
		}
		return nil, err
	}
	return &CardProjection{row: updated, replayed: true, view: view}, nil
}

func compactJSON(raw json.RawMessage) json.RawMessage {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

func jsonEqual(a, b json.RawMessage) bool {
	ca, cb := compactJSON(a), compactJSON(b)
	return string(ca) == string(cb)
}
