package healthtell

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// ClaimedDelivery is the Manager's trusted answer to the plugin's TellDelivery port. The plugin owns the received
// business fact; this ledger only records the host's session selection and send outcome so a lost acknowledgement can
// be looked up without a second send.
type ClaimedDelivery struct {
	accepted   bool
	unknown    bool
	disabled   bool
	deliveryID string
	machineID  string
	sessionID  string
}

type claimedTellLookup interface {
	HealthTellByID(context.Context, string) (db.HealthTell, bool, error)
	HealthTellByClientID(context.Context, string) (db.HealthTell, bool, error)
}

type claimedTellStore interface {
	healthTellStore
	claimedTellLookup
}

// ErrHealthDisabled tells the plugin worker that Health is switched off. The row stays received and is resumed in
// order when Health is enabled again; it must not consume an attempt or become failed.
var ErrHealthDisabled = errors.New("health delivery is disabled")

// DeliverClaimed persists the host delivery ledger under the plugin tell id and runs the single ordered delivery
// through the same reservation and send machinery as the legacy worker. It never runs a background loop: the plugin's
// worker is the single owner in CLAIMED authority.
func (c *Component) DeliverClaimed(ctx context.Context, id, text, key string) (ClaimedDelivery, error) {
	if gate, ok := c.host.(healthDisabledHost); ok && gate.HealthDisabled() {
		return ClaimedDelivery{disabled: true}, ErrHealthDisabled
	}
	st, ok := c.host.Store().(claimedTellStore)
	if !ok {
		return ClaimedDelivery{}, errStoreUnavailable
	}
	if operations, ok := st.(interface {
		BeginHealthOperation(context.Context) (context.Context, func(), error)
	}); ok {
		admitted, done, err := operations.BeginHealthOperation(ctx)
		if err != nil {
			return ClaimedDelivery{}, err
		}
		defer done()
		ctx = admitted
	}
	row, _, err := st.InsertHealthTell(ctx, db.HealthTell{ID: id, ClientID: key, Text: text, Source: "claimed"})
	if err != nil {
		return ClaimedDelivery{}, err
	}
	if row.Status != "" && row.Status != assistantwire.HealthTellReceived {
		// A previous call already reached a terminal/confirmed state. Answer from the ledger, never resend.
		return c.deliveryFromRow(row), nil
	}
	_, _ = c.deliverHealthTell(ctx, st, row)
	current, found, err := st.HealthTellByID(ctx, id)
	if err != nil {
		return ClaimedDelivery{}, err
	}
	if !found {
		return ClaimedDelivery{}, errStoreUnavailable
	}
	return c.deliveryFromRow(current), nil
}

func (c *Component) deliveryFromRow(r db.HealthTell) ClaimedDelivery {
	out := ClaimedDelivery{machineID: r.MachineID, sessionID: r.SessionID, deliveryID: r.ClientID}
	switch r.Status {
	case assistantwire.HealthTellDelivered:
		out.accepted = true
	case assistantwire.HealthTellFailed:
		// A definite terminal failure is not an unknown send; the plugin records it and skips it forever.
		out.accepted = false
	default:
		// Still received: offline, retry window or uncertain start. The plugin first looks the receipt up and only
		// then records an attempt; it never blindly sends a second message.
		out.unknown = true
	}
	return out
}

// ClaimedReceipt answers an idempotency-key lookup after a lost acknowledgement. Found is true only for a delivered
// ledger row with a reserved conversation.
func (c *Component) ClaimedReceipt(ctx context.Context, key string) (found bool, deliveryID string, accepted bool, at time.Time, err error) {
	st, ok := c.host.Store().(claimedTellStore)
	if !ok {
		return false, "", false, time.Time{}, errStoreUnavailable
	}
	row, exists, err := st.HealthTellByClientID(ctx, key)
	if err != nil || !exists {
		return false, "", false, time.Time{}, err
	}
	if row.Status != assistantwire.HealthTellDelivered {
		return false, "", false, time.Time{}, nil
	}
	return true, key, true, row.UpdatedAt, nil
}

var errStoreUnavailable = errors.New("health tell store unavailable")
