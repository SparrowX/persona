package intake

import (
	"context"
	"errors"
)

// ErrReminderRefresh tells the Manager that a legacy notification button id
// cannot be proven against a live plugin occurrence. The host must refresh the
// notification/button state instead of accepting the click or minting a new
// quick-action ticket.
var ErrReminderRefresh = errors.New("health intake: reminder occurrence requires refresh")

// CompatLegacyReminder serves the private legacy notification route for old
// buttons. Unlike RespondToReminder it never trusts an arbitrary reminder id:
// the id must match a real, current, unconsumed occurrence in the durable store,
// with the same settings/items/reminder revisions the notification was issued
// under. After the response the occurrence is marked consumed so a repeated
// click asks for a refresh.
func (in *Intake) CompatLegacyReminder(ctx context.Context, response ReminderResponse) (ReminderResponseResult, error) {
	if in.store == nil {
		return ReminderResponseResult{}, ErrUnavailable
	}
	if response.ReminderID == "" || len(response.ReminderID) > 192 ||
		response.Action != ReminderDrink && response.Action != ReminderLog && response.Action != ReminderSnooze {
		return ReminderResponseResult{}, ErrReminderRefresh
	}

	state, err := in.store.LoadReminder(ctx)
	if err != nil {
		return ReminderResponseResult{}, err
	}
	occ, found := findLegacyOccurrence(state, response.ReminderID)
	if !found {
		return ReminderResponseResult{}, ErrReminderRefresh
	}
	// Reuse the full choice validation: pending state, expiry, allowed action,
	// installation generation, settings hash, items revision and reminder
	// last/snooze fingerprint. The legacy route supplies no quick-operation
	// identity, so the current installation is the trusted manager generation.
	cmd := ReminderQuickCommand{
		Ref: occ.Ref, Installation: state.Installation, Action: response.Action,
	}
	if err := in.validateOccurrenceChoice(ctx, state, occ, cmd, in.clock.Now()); err != nil {
		return ReminderResponseResult{}, ErrReminderRefresh
	}

	// The entry id must stay the stable legacy derivation the old notification
	// used. LegacyID is the original "water-<millis>" id; Ref is the newer
	// opaque occurrence key.
	stableID := occ.LegacyID
	if stableID == "" {
		stableID = occ.Ref
	}
	result, err := in.RespondToReminder(ctx, ReminderResponse{
		ReminderID: stableID, Action: response.Action, Amount: response.Amount,
	})
	if err != nil {
		if errors.Is(err, ErrInvalidEntry) {
			return ReminderResponseResult{}, ErrReminderRefresh
		}
		return ReminderResponseResult{}, err
	}

	if err := in.markLegacyOccurrenceConsumed(ctx, occ.Ref, response.Action); err != nil {
		return ReminderResponseResult{}, err
	}
	return result, nil
}

func findLegacyOccurrence(state ReminderState, id string) (ReminderOccurrence, bool) {
	if occ, ok := state.Occurrences[id]; ok {
		return occ, true
	}
	for _, occ := range state.Occurrences {
		if occ.LegacyID == id {
			return occ, true
		}
	}
	return ReminderOccurrence{}, false
}

func (in *Intake) markLegacyOccurrenceConsumed(ctx context.Context, ref string, action ReminderAction) error {
	now := in.clock.Now().UTC()
	return in.updateReminder(ctx, func(current *ReminderState) bool {
		occ, ok := current.Occurrences[ref]
		if !ok || occ.State != OccurrencePending {
			return false
		}
		occ.State = OccurrenceConsumed
		occ.WinningAction = action
		occ.ConfirmedAt = now
		current.Occurrences[ref] = occ
		if current.Pending != nil && current.Pending.OccurrenceRef == ref {
			current.Pending = nil
		}
		return true
	})
}
