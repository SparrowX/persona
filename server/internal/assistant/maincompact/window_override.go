package maincompact

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

// Default, minimum, and maximum token counts for auto-compact window caps.
// 0 explicitly follows the launcher/model default (opting out of the global cap).
const (
	DefaultWindow = 400_000
	// MinWindow: the fixed prompt/tools/snapshot prefix is tens of thousands of tokens
	// and Claude Code compacts ~33K short of the window, so smaller caps thrash.
	MinWindow = 100_000
	// MaxWindow catches mistyped numbers; Node's SmallerCapacity still enforces the model's real limit.
	MaxWindow = 10_000_000

	// OverridesSettingKey stores per-conversation, per-model compact-window overrides
	// in the hub settings store without adding a database table or schema migration.
	OverridesSettingKey = "assistant.compact_window_overrides"

	// MaxConversationOverrides bounds the override book like models.MaxModelPicks.
	MaxConversationOverrides = 512

	// MaxModelsPerConversation bounds per-model entries stored for a single conversation.
	MaxModelsPerConversation = 32
)

// ErrInvalidWindow is returned when a compact-window value is neither 0 nor within [MinWindow, MaxWindow].
var ErrInvalidWindow = errors.New("value must be 0 (follow the launcher) or a whole number of tokens, 100000–10000000")

// ErrMissingKey is returned when an override is written without a launcher or model key.
var ErrMissingKey = errors.New("launcher or model is required for a compact-window override")

// ValidWindow reports whether w is 0 (follow launcher default) or within [MinWindow, MaxWindow].
func ValidWindow(w int) bool {
	return w == 0 || (w >= MinWindow && w <= MaxWindow)
}

// GlobalWindow returns the effective global main_compact_window: saved when valid, else DefaultWindow.
func GlobalWindow(saved *int) int {
	if saved != nil && ValidWindow(*saved) {
		return *saved
	}
	return DefaultWindow
}

// ModelKey returns the canonical "<launcher>:<model>" key for a conversation's override map.
// When model is empty (using the launcher's default model without an explicit model ID),
// ModelKey resolves to "<launcher>:" so default-model overrides stay isolated from explicitly
// named models on the same launcher. Returns "" when both launcher and model are blank.
func ModelKey(launcher, model string) string {
	l := strings.TrimSpace(launcher)
	m := strings.TrimSpace(model)
	if l == "" && m == "" {
		return ""
	}
	return l + ":" + m
}

// ConversationOverrides holds per-model compact-window overrides for one conversation.
// Its fields stay unexported to satisfy the application-layer domain rule while serializing
// to the canonical JSON representation in assistant.compact_window_overrides.
type ConversationOverrides struct {
	machineID string
	models    map[string]int
	at        time.Time
}

type conversationOverridesWire struct {
	MachineID string         `json:"machine_id,omitempty"`
	Models    map[string]int `json:"models,omitempty"`
	At        time.Time      `json:"at"`
}

func (o ConversationOverrides) MarshalJSON() ([]byte, error) {
	return json.Marshal(conversationOverridesWire{
		MachineID: o.machineID,
		Models:    o.models,
		At:        o.at,
	})
}

func (o *ConversationOverrides) UnmarshalJSON(data []byte) error {
	var w conversationOverridesWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	o.machineID = w.MachineID
	o.models = w.Models
	o.at = w.At
	return nil
}

// WindowFor returns the stored override for (launcher, model) and whether it exists and is valid.
func (o ConversationOverrides) WindowFor(launcher, model string) (int, bool) {
	key := ModelKey(launcher, model)
	if key == "" {
		return 0, false
	}
	v, ok := o.models[key]
	return v, ok && ValidWindow(v)
}

// ResolveWindow computes the authoritative main_compact_window value to send to a node.
//
// Semantics:
//   - override != nil (and valid): explicit override wins for both tracked and ordinary
//     conversations (0 explicitly opts out of the global cap and forces the launcher default;
//     100_000..10_000_000 sets an explicit cap).
//   - override == nil (absent) and tracked: inherits the global main_compact_window.
//   - override == nil (absent) and not tracked: returns send=false so callers delete
//     main_compact_window and keep the launcher default.
func ResolveWindow(override *int, global int, tracked bool) (window int, send bool) {
	if override != nil && ValidWindow(*override) {
		return *override, true
	}
	if tracked {
		return global, true
	}
	return 0, false
}

// ApplyWindow authoritatively sets or deletes p["main_compact_window"].
// Any caller-supplied value is always overwritten or removed.
func ApplyWindow(p map[string]any, override *int, global int, tracked bool) {
	isMain, _ := p["is_main"].(bool)
	if w, send := ResolveWindow(override, global, isMain || tracked); send {
		p["main_compact_window"] = w
	} else {
		delete(p, "main_compact_window")
	}
}

// LookupOverride returns a copy of the saved override for (sid, launcher, model), or nil when absent or invalid.
func LookupOverride(book map[string]ConversationOverrides, sid, launcher, model string) *int {
	if sid == "" {
		return nil
	}
	key := ModelKey(launcher, model)
	if key == "" {
		return nil
	}
	entry, ok := book[sid]
	if !ok {
		return nil
	}
	v, ok := entry.models[key]
	if !ok || !ValidWindow(v) {
		return nil
	}
	out := v
	return &out
}

// SetOverride returns an updated copy of book with sid's override for (launcher, model) set to window
// (or deleted when window == nil). It never mutates book in place. protectID (typically the main
// conversation ID) and sid are exempt from eviction when bounding to MaxConversationOverrides.
func SetOverride(
	book map[string]ConversationOverrides,
	sid, machine, launcher, model string,
	window *int,
	now time.Time,
	protectID string,
) (next map[string]ConversationOverrides, changed bool, err error) {
	if window != nil && !ValidWindow(*window) {
		return nil, false, ErrInvalidWindow
	}
	key := ModelKey(launcher, model)
	if sid == "" || key == "" {
		if window == nil {
			return book, false, nil
		}
		return nil, false, ErrMissingKey
	}
	cur, hadConv := book[sid]
	if window == nil {
		if !hadConv {
			return book, false, nil
		}
		if _, hadKey := cur.models[key]; !hadKey {
			return book, false, nil
		}
		next = cloneBook(book)
		entry := next[sid]
		delete(entry.models, key)
		if len(entry.models) == 0 {
			delete(next, sid)
		} else {
			entry.at = now
			next[sid] = entry
		}
		return next, true, nil
	}
	if hadConv {
		if prev, ok := cur.models[key]; ok && prev == *window && (machine == "" || cur.machineID == machine) {
			return book, false, nil
		}
	}
	next = cloneBook(book)
	entry := next[sid]
	if entry.models == nil {
		entry.models = map[string]int{}
	}
	entry.models[key] = *window
	if machine != "" {
		entry.machineID = machine
	}
	entry.at = now
	trimConversationModels(entry.models, key)
	next[sid] = entry
	evictOverrides(next, sid, protectID)
	return next, true, nil
}

// InheritOverrides copies valid per-model overrides from fromSID to toSID without overwriting any
// overrides already set on toSID. It never mutates book in place.
func InheritOverrides(
	book map[string]ConversationOverrides,
	fromSID, toSID, toMachine string,
	now time.Time,
	protectID string,
) (next map[string]ConversationOverrides, changed bool) {
	if fromSID == "" || toSID == "" || fromSID == toSID {
		return book, false
	}
	src, ok := book[fromSID]
	if !ok || len(src.models) == 0 {
		return book, false
	}
	valid := map[string]int{}
	for k, v := range src.models {
		if k != "" && ValidWindow(v) {
			valid[k] = v
		}
	}
	if len(valid) == 0 {
		return book, false
	}
	next = cloneBook(book)
	dst := next[toSID]
	if dst.models == nil {
		dst.models = map[string]int{}
	}
	for k, v := range valid {
		if _, exists := dst.models[k]; !exists {
			dst.models[k] = v
			changed = true
		}
	}
	if !changed {
		return book, false
	}
	if toMachine != "" {
		dst.machineID = toMachine
	} else if dst.machineID == "" {
		dst.machineID = src.machineID
	}
	dst.at = now
	trimConversationModels(dst.models, "")
	next[toSID] = dst
	evictOverrides(next, toSID, protectID)
	return next, true
}

func cloneBook(book map[string]ConversationOverrides) map[string]ConversationOverrides {
	out := make(map[string]ConversationOverrides, len(book))
	for k, v := range book {
		out[k] = ConversationOverrides{
			machineID: v.machineID,
			models:    maps.Clone(v.models),
			at:        v.at,
		}
	}
	return out
}

func trimConversationModels(models map[string]int, keepKey string) {
	if len(models) <= MaxModelsPerConversation {
		return
	}
	keys := slices.Sorted(maps.Keys(models))
	for _, k := range keys {
		if len(models) <= MaxModelsPerConversation {
			break
		}
		if k == keepKey {
			continue
		}
		delete(models, k)
	}
}

func evictOverrides(book map[string]ConversationOverrides, kept, protectID string) {
	for len(book) > MaxConversationOverrides {
		oldest := ""
		for id, entry := range book {
			if id == kept || id == protectID {
				continue
			}
			if oldest == "" || entry.at.Before(book[oldest].at) || (entry.at.Equal(book[oldest].at) && id < oldest) {
				oldest = id
			}
		}
		if oldest == "" {
			return
		}
		delete(book, oldest)
	}
}
