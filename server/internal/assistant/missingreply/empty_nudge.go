package missingreply

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// Empty-turn auto nudge configuration.
//
// The hub already asks once for a missing reply (answer_again). This extends that bounded recovery to a
// per-original-turn budget of N short, tool-free nudges (default 2) and makes it switchable. The owner-facing
// values are the standard assistant profile fields (assistant.empty_turn_nudge /
// assistant.empty_turn_nudge_max_attempts, persisted in the "assistant" profile document); this component reads
// them through a small local DTO so it needs neither the root Settings type (an import cycle) nor a new Host
// surface. Unset means the historical behaviour stays on; the only behavioural change is the higher default
// attempt budget the feature requests.
const (
	// profileSettingsKey is settings.ProfileKey ("assistant"), the manager profile document.
	profileSettingsKey = "assistant"

	// EmptyNudgeDefaultMaxAttempts is the shipped budget per original owner turn.
	EmptyNudgeDefaultMaxAttempts = 2
	// EmptyNudgeMaxAttemptsCap is the hard upper bound. A larger value would amplify a persistently empty turn
	// (and its model cost) without adding safety; one nudge is already the historical budget.
	EmptyNudgeMaxAttemptsCap = 5
	// EmptyNudgeMinAttempts is the smallest accepted budget. A stored 0 is normalized to the default rather than
	// disabling recovery; the on/off switch is the disable path.
	EmptyNudgeMinAttempts = 1
)

// emptyNudgeProfile is the slice of the root assistant Settings document this component reads. JSON tags match
// Settings.EmptyTurnNudge / EmptyTurnNudgeMaxAttempts exactly.
type emptyNudgeProfile struct {
	Enabled     *bool `json:"empty_turn_nudge,omitempty"`
	MaxAttempts *int  `json:"empty_turn_nudge_max_attempts,omitempty"`
}

// EmptyNudgeSettings is the resolved, effective value. Fields stay private so the application component does not
// add an exported-field record to the domain-layer guard; the root wiring reads them through accessors.
type EmptyNudgeSettings struct {
	enabled     bool
	maxAttempts int
}

// Enabled reports whether automatic empty-turn nudges are on.
func (s EmptyNudgeSettings) Enabled() bool { return s.enabled }

// MaxAttempts is the resolved per-turn attempt budget.
func (s EmptyNudgeSettings) MaxAttempts() int { return s.maxAttempts }

// Resolve applies shipped defaults and clamps the stored number.
func (p emptyNudgeProfile) Resolve() EmptyNudgeSettings {
	return ResolveEmptyNudge(p.Enabled, p.MaxAttempts)
}

// ResolveEmptyNudge resolves the two persisted profile fields into effective values.
func ResolveEmptyNudge(enabled *bool, maxAttempts *int) EmptyNudgeSettings {
	s := EmptyNudgeSettings{enabled: true, maxAttempts: EmptyNudgeDefaultMaxAttempts}
	if enabled != nil {
		s.enabled = *enabled
	}
	if maxAttempts != nil {
		n := *maxAttempts
		switch {
		case n < EmptyNudgeMinAttempts:
			n = EmptyNudgeDefaultMaxAttempts
		case n > EmptyNudgeMaxAttemptsCap:
			n = EmptyNudgeMaxAttemptsCap
		}
		s.maxAttempts = n
	}
	return s
}

// ValidMaxAttempts reports whether an owner-supplied whole number is accepted before normalization.
func ValidMaxAttempts(n int) bool {
	return n >= EmptyNudgeMinAttempts && n <= EmptyNudgeMaxAttemptsCap
}

// EmptyTurnNudgeMaxKey is the persona_settings key for the per-turn nudge budget (same literal as
// settings.EmptyTurnNudgeMaxAttemptsKey; kept here so the root binder needs no settings import cycle).
const EmptyTurnNudgeMaxKey = "assistant.empty_turn_nudge_max_attempts"

// IntNames lists the bounded integer settings intOwnSettings binds for this component.
var IntNames = []string{"empty_turn_nudge_max_attempts"}

// CatalogKey adapts the single name to intOwnSettings' per-name key function.
func CatalogKey(string) string { return EmptyTurnNudgeMaxKey }

// Bounds returns the accepted inclusive attempt range.
func Bounds(string) (int, int) { return EmptyNudgeMinAttempts, EmptyNudgeMaxAttemptsCap }

// Messages names the localized bad/unchanged/change/saved strings for the budget.
func Messages(string) (bad, unchanged, change, saved string) {
	return "assistant-settings_tool.bad_empty_turn_nudge_max_attempts",
		"assistant-settings_tool.unchanged_empty_turn_nudge_max_attempts",
		"assistant-settings_tool.change_empty_turn_nudge_max_attempts",
		"assistant-settings_tool.saved_empty_turn_nudge_max_attempts"
}

// EmptyOn resolves the switch: unset means on (historical single recovery kept working).
func EmptyOn(v *bool) bool { return v == nil || *v }

// EmptyMax resolves the stored budget into the effective clamped value.
func EmptyMax(v *int) int { return ResolveEmptyNudge(nil, v).MaxAttempts() }

// LoadEmptyNudgeSettings reads the profile slice. A missing/unreadable document is the shipped default: recovery
// stays on and a read failure must not block turn settlement.
func LoadEmptyNudgeSettings(ctx context.Context, st platform.Store) EmptyNudgeSettings {
	if st == nil {
		return emptyNudgeProfile{}.Resolve()
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var profile emptyNudgeProfile
	found, err := st.Setting(cctx, profileSettingsKey, &profile)
	if err != nil || !found {
		return emptyNudgeProfile{}.Resolve()
	}
	return profile.Resolve()
}
