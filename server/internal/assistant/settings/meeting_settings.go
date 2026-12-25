package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Manager catalog keys for meeting companion settings.
const (
	MeetingLiveExplainerKey        = "assistant.meeting_live_explainer"
	MeetingLiveExplainerContextKey = "assistant.meeting_live_explainer_context"
	MeetingPrivateAskEnabledKey    = "assistant.meeting_private_ask_enabled"
	MeetingPrivateAskModeKey       = "assistant.meeting_private_ask_mode"
)

// Meeting companion defaults, bounds and validation error codes.
const (
	MaxMeetingExplainerContextRunes = 600

	DefaultMeetingQuietMinutes = 20
	DefaultMeetingLimitMinutes = 180
	MinMeetingQuietMinutes     = 5
	MaxMeetingQuietMinutes     = 240
	MinMeetingLimitMinutes     = 30
	MaxMeetingLimitMinutes     = 720

	CodeBadMeetingGuard      = "bad_meeting_guard"
	CodeBadMeetingExplainer  = "bad_meeting_explainer"
	CodeBadMeetingPrivateAsk = "bad_meeting_private_ask"
)

// MeetingCompanionSettings aliases the contract shape so callers keep concise signatures
// without introducing an exported application record.
type MeetingCompanionSettings = assistantwire.MeetingCompanionSettings

// MeetingCompanionView aliases the effective view projection.
type MeetingCompanionView = assistantwire.MeetingCompanionView

func MeetingTranscriptionDefault(v *string) string {
	if v != nil && *v == "hub" {
		return "hub"
	}
	return "device"
}

func MeetingTranscriptionExtension(v *string) string {
	if v != nil {
		return *v
	}
	return ""
}

// CleanMeetingGlossary keeps spellings, not instructions: one line per term,
// keeping the first spelling of any case-insensitive repeat.
func CleanMeetingGlossary(terms []string) ([]string, error) {
	out := make([]string, 0, min(len(terms), 200))
	for _, term := range terms {
		term = strings.Join(strings.Fields(term), " ")
		if utf8.RuneCountInString(term) > 40 {
			return nil, i18n.Err("assistant-meeting.bad_glossary")
		}
		if term == "" || slices.ContainsFunc(out, func(old string) bool { return strings.EqualFold(old, term) }) {
			continue
		}
		out = append(out, term)
		if len(out) > 200 {
			return nil, i18n.Err("assistant-meeting.bad_glossary")
		}
	}
	return out, nil
}

func MeetingGlossary(v *[]string) []string {
	if v != nil {
		if terms, err := CleanMeetingGlossary(*v); err == nil {
			return terms
		}
	}
	return []string{}
}

func MeetingMinutesOK(m, lo, hi int) bool { return m == 0 || m >= lo && m <= hi }

func MeetingQuietMinutes(v *int) int {
	if v != nil && MeetingMinutesOK(*v, MinMeetingQuietMinutes, MaxMeetingQuietMinutes) {
		return *v
	}
	return DefaultMeetingQuietMinutes
}

func MeetingLimitMinutes(v *int) int {
	if v != nil && MeetingMinutesOK(*v, MinMeetingLimitMinutes, MaxMeetingLimitMinutes) {
		return *v
	}
	return DefaultMeetingLimitMinutes
}

func CheckMeetingGuard(quiet, limit *int) error {
	if quiet != nil && !MeetingMinutesOK(*quiet, MinMeetingQuietMinutes, MaxMeetingQuietMinutes) {
		return i18n.Err("assistant-meeting.bad_quiet_minutes", i18n.Args{"min": MinMeetingQuietMinutes, "max": MaxMeetingQuietMinutes})
	}
	if limit != nil && !MeetingMinutesOK(*limit, MinMeetingLimitMinutes, MaxMeetingLimitMinutes) {
		return i18n.Err("assistant-meeting.bad_limit_minutes", i18n.Args{"min": MinMeetingLimitMinutes, "max": MaxMeetingLimitMinutes})
	}
	return nil
}

// MeetingLiveExplainerOn returns whether real-time auto-explanation defaults to on (default false).
func MeetingLiveExplainerOn(c MeetingCompanionSettings) bool {
	return c.MeetingLiveExplainer.Bool()
}

// MeetingLiveExplainerContext returns the cleaned default context/filter guidance (default empty).
func MeetingLiveExplainerContext(c MeetingCompanionSettings) string {
	if c.MeetingLiveExplainerContext == nil {
		return ""
	}
	cleaned, err := CleanMeetingExplainerContext(*c.MeetingLiveExplainerContext)
	if err != nil {
		return ""
	}
	return cleaned
}

// MeetingPrivateAskEnabled returns whether in-meeting private questions are enabled (default true).
func MeetingPrivateAskEnabled(c MeetingCompanionSettings) bool {
	return !c.MeetingPrivateAskEnabled.Set() || c.MeetingPrivateAskEnabled.Bool()
}

// MeetingPrivateAskMode returns the effective private-question channel ("direct" by default, or "main_chat").
func MeetingPrivateAskMode(c MeetingCompanionSettings) string {
	if c.MeetingPrivateAskMode == assistantwire.PrivateAskModeMainChat {
		return string(assistantwire.PrivateAskModeMainChat)
	}
	return string(assistantwire.PrivateAskModeDirect)
}

// MeetingCompanionProjection resolves persisted companion settings to their effective view values.
func MeetingCompanionProjection(c MeetingCompanionSettings) MeetingCompanionView {
	return MeetingCompanionView{
		MeetingLiveExplainer:        MeetingLiveExplainerOn(c),
		MeetingLiveExplainerContext: MeetingLiveExplainerContext(c),
		MeetingPrivateAskEnabled:    MeetingPrivateAskEnabled(c),
		MeetingPrivateAskMode:       MeetingPrivateAskMode(c),
	}
}

// CleanMeetingExplainerContext trims whitespace, normalizes newlines, and enforces the rune limit.
func CleanMeetingExplainerContext(raw string) (string, error) {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > MaxMeetingExplainerContextRunes {
		return "", i18n.Err("assistant-meeting.bad_explainer_context", i18n.Args{"max": MaxMeetingExplainerContextRunes})
	}
	return s, nil
}

// ValidMeetingPrivateAskMode reports whether mode is a supported private-question channel.
func ValidMeetingPrivateAskMode(mode string) bool {
	return assistantwire.PrivateAskMode(mode).Valid()
}

// DecodeMeetingCompanionPatch strictly validates and decodes raw JSON patch fields into dst.
// Missing fields are left unset/unchanged; explicit null or wrong JSON types return an error code.
func DecodeMeetingCompanionPatch(dst *MeetingCompanionSettings, explainer, explainerCtx, privateAskEnabled, privateAskMode json.RawMessage) (string, error) {
	if explainer != nil {
		var b *bool
		if err := json.Unmarshal(explainer, &b); err != nil || b == nil {
			return CodeBadMeetingExplainer, i18n.Err("assistant-meeting.bad_live_explainer")
		}
		dst.MeetingLiveExplainer = assistantwire.CompanionToggleOf(*b)
	}
	if explainerCtx != nil {
		var s *string
		if err := json.Unmarshal(explainerCtx, &s); err != nil || s == nil {
			return CodeBadMeetingExplainer, i18n.Err("assistant-meeting.bad_explainer_context", i18n.Args{"max": MaxMeetingExplainerContextRunes})
		}
		cleaned, err := CleanMeetingExplainerContext(*s)
		if err != nil {
			return CodeBadMeetingExplainer, err
		}
		dst.MeetingLiveExplainerContext = &cleaned
	}
	if privateAskEnabled != nil {
		var b *bool
		if err := json.Unmarshal(privateAskEnabled, &b); err != nil || b == nil {
			return CodeBadMeetingPrivateAsk, i18n.Err("assistant-meeting.bad_private_ask_enabled")
		}
		dst.MeetingPrivateAskEnabled = assistantwire.CompanionToggleOf(*b)
	}
	if privateAskMode != nil {
		var s *string
		if err := json.Unmarshal(privateAskMode, &s); err != nil || s == nil {
			return CodeBadMeetingPrivateAsk, i18n.Err("assistant-meeting.bad_private_ask_mode")
		}
		mode := strings.TrimSpace(*s)
		if !ValidMeetingPrivateAskMode(mode) {
			return CodeBadMeetingPrivateAsk, i18n.Err("assistant-meeting.bad_private_ask_mode")
		}
		dst.MeetingPrivateAskMode = assistantwire.PrivateAskMode(mode)
	}
	return "", nil
}

// ApplyMeetingCompanionPatch copies explicitly set fields from patch into dst.
func ApplyMeetingCompanionPatch(dst *MeetingCompanionSettings, patch MeetingCompanionSettings) {
	if patch.MeetingLiveExplainer.Set() {
		dst.MeetingLiveExplainer = patch.MeetingLiveExplainer
	}
	if patch.MeetingLiveExplainerContext != nil {
		dst.MeetingLiveExplainerContext = patch.MeetingLiveExplainerContext
	}
	if patch.MeetingPrivateAskEnabled.Set() {
		dst.MeetingPrivateAskEnabled = patch.MeetingPrivateAskEnabled
	}
	if patch.MeetingPrivateAskMode != assistantwire.PrivateAskModeUnset {
		dst.MeetingPrivateAskMode = patch.MeetingPrivateAskMode
	}
}

// DecodeMeetingTranscriptionModeGlossary validates the mode and glossary raw JSON fields.
func DecodeMeetingTranscriptionModeGlossary(modeOut **string, glossaryOut **[]string, mode, glossary json.RawMessage) string {
	if mode != nil {
		if err := json.Unmarshal(mode, modeOut); err != nil || *modeOut == nil ||
			(**modeOut != "device" && **modeOut != "hub") {
			return "bad_transcription_mode"
		}
	}
	if glossary != nil {
		var terms []*string
		if err := json.Unmarshal(glossary, &terms); err != nil || terms == nil {
			return "bad_glossary"
		}
		values := make([]string, 0, len(terms))
		for _, term := range terms {
			if term == nil {
				return "bad_glossary"
			}
			values = append(values, *term)
		}
		clean, err := CleanMeetingGlossary(values)
		if err != nil {
			return "bad_glossary"
		}
		*glossaryOut = &clean
	}
	return ""
}

// ParseMeetingExplainerContextSetting decodes and validates persona_settings input for assistant.meeting_live_explainer_context.
func ParseMeetingExplainerContextSetting(raw json.RawMessage) (string, error) {
	var text *string
	if err := json.Unmarshal(raw, &text); err != nil || text == nil {
		return "", i18n.Err("assistant-meeting.bad_explainer_context", i18n.Args{"max": MaxMeetingExplainerContextRunes})
	}
	return CleanMeetingExplainerContext(*text)
}

// ParseMeetingPrivateAskModeSetting decodes and validates persona_settings input for assistant.meeting_private_ask_mode.
func ParseMeetingPrivateAskModeSetting(raw json.RawMessage) (string, error) {
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil || !ValidMeetingPrivateAskMode(strings.TrimSpace(mode)) {
		return "", i18n.Err("assistant-meeting.bad_private_ask_mode")
	}
	return strings.TrimSpace(mode), nil
}

// MeetingCompanionSettingKeys lists the manager catalog keys bound for meeting companion settings.
func MeetingCompanionSettingKeys() []string {
	return []string{
		MeetingLiveExplainerKey,
		MeetingLiveExplainerContextKey,
		MeetingPrivateAskEnabledKey,
		MeetingPrivateAskModeKey,
	}
}

func meetingCompanionOrNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(none)"
	}
	return s
}

// MeetingCompanionSettingGet builds the persona_settings getter for one meeting companion key.
func MeetingCompanionSettingGet(key string, read func(context.Context) MeetingCompanionSettings) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		c := read(ctx)
		switch key {
		case MeetingLiveExplainerKey:
			return strconv.FormatBool(MeetingLiveExplainerOn(c)), nil
		case MeetingLiveExplainerContextKey:
			return meetingCompanionOrNone(MeetingLiveExplainerContext(c)), nil
		case MeetingPrivateAskEnabledKey:
			return strconv.FormatBool(MeetingPrivateAskEnabled(c)), nil
		case MeetingPrivateAskModeKey:
			return MeetingPrivateAskMode(c), nil
		default:
			return "", fmt.Errorf("unknown meeting companion setting %q", key)
		}
	}
}

// SetMeetingCompanionSetting prepares a persona_settings change for one meeting companion key.
func SetMeetingCompanionSetting(
	ctx context.Context,
	key string,
	raw json.RawMessage,
	read func(context.Context) MeetingCompanionSettings,
	hasStore func() bool,
	save func(context.Context, func(*MeetingCompanionSettings)) error,
) (summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) {
	c := read(ctx)
	switch key {
	case MeetingLiveExplainerKey, MeetingPrivateAskEnabledKey:
		trimmed := bytes.TrimSpace(raw)
		if !bytes.Equal(trimmed, []byte("true")) && !bytes.Equal(trimmed, []byte("false")) {
			return "", nil, nil, errors.New("value must be true or false")
		}
		next, _ := strconv.ParseBool(string(trimmed))
		before := MeetingLiveExplainerOn(c)
		msgKey := "assistant-settings_tool.change_meeting_live_explainer"
		if key == MeetingPrivateAskEnabledKey {
			before = MeetingPrivateAskEnabled(c)
			msgKey = "assistant-settings_tool.change_meeting_private_ask_enabled"
		}
		if next == before {
			return key + " is unchanged", nil, nil, nil
		}
		if !hasStore() {
			return "", nil, nil, errors.New("no database on this hub")
		}
		cardText = func(l i18n.Lang) string {
			return i18n.T(l, msgKey, i18n.Args{"before": strconv.FormatBool(before), "after": strconv.FormatBool(next)})
		}
		apply = func(ctx context.Context) (string, error) {
			if err := save(ctx, func(dst *MeetingCompanionSettings) {
				if key == MeetingLiveExplainerKey {
					dst.MeetingLiveExplainer = assistantwire.CompanionToggleOf(next)
				} else {
					dst.MeetingPrivateAskEnabled = assistantwire.CompanionToggleOf(next)
				}
			}); err != nil {
				return "", err
			}
			return fmt.Sprintf("%s is %v now.", key, next), nil
		}
		return "", cardText, apply, nil

	case MeetingLiveExplainerContextKey:
		cleaned, err := ParseMeetingExplainerContextSetting(raw)
		if err != nil {
			return "", nil, nil, err
		}
		before := MeetingLiveExplainerContext(c)
		if cleaned == before {
			return key + " is unchanged", nil, nil, nil
		}
		if !hasStore() {
			return "", nil, nil, errors.New("no database on this hub")
		}
		cardText = func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_meeting_live_explainer_context", i18n.Args{
				"before": meetingCompanionOrNone(before),
				"after":  meetingCompanionOrNone(cleaned),
			})
		}
		apply = func(ctx context.Context) (string, error) {
			if err := save(ctx, func(dst *MeetingCompanionSettings) { dst.MeetingLiveExplainerContext = &cleaned }); err != nil {
				return "", err
			}
			return key + " updated.", nil
		}
		return "", cardText, apply, nil

	case MeetingPrivateAskModeKey:
		mode, err := ParseMeetingPrivateAskModeSetting(raw)
		if err != nil {
			return "", nil, nil, err
		}
		before := MeetingPrivateAskMode(c)
		if mode == before {
			return key + " is unchanged", nil, nil, nil
		}
		if !hasStore() {
			return "", nil, nil, errors.New("no database on this hub")
		}
		label := func(l i18n.Lang, m string) string {
			return i18n.T(l, "assistant-settings_tool.meeting_private_ask_mode_"+m)
		}
		cardText = func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_meeting_private_ask_mode", i18n.Args{
				"before": label(l, before),
				"after":  label(l, mode),
			})
		}
		apply = func(ctx context.Context) (string, error) {
			if err := save(ctx, func(dst *MeetingCompanionSettings) { dst.MeetingPrivateAskMode = assistantwire.PrivateAskMode(mode) }); err != nil {
				return "", err
			}
			return fmt.Sprintf("%s is %s now.", key, mode), nil
		}
		return "", cardText, apply, nil

	default:
		return "", nil, nil, fmt.Errorf("unknown meeting companion setting %q", key)
	}
}

// MeetingCompanionSettingSet builds the persona_settings setter adapted for the root assistant package.
func MeetingCompanionSettingSet[C any](
	key string,
	read func(context.Context) MeetingCompanionSettings,
	hasStore func() bool,
	save func(context.Context, func(*MeetingCompanionSettings)) error,
	adapt func(string, func(i18n.Lang) string, func(context.Context) (string, error), error) (C, error),
) func(context.Context, json.RawMessage) (C, error) {
	return func(ctx context.Context, raw json.RawMessage) (C, error) {
		return adapt(SetMeetingCompanionSetting(ctx, key, raw, read, hasStore, save))
	}
}

// MeetingCompanionSettingGetOf builds the persona_settings getter from a generic profile reader.
func MeetingCompanionSettingGetOf[S any](
	key string,
	readProfile func(context.Context) S,
	fieldOf func(S) MeetingCompanionSettings,
) func(context.Context) (string, error) {
	return MeetingCompanionSettingGet(key, func(ctx context.Context) MeetingCompanionSettings {
		return fieldOf(readProfile(ctx))
	})
}

// MeetingCompanionSettingSetBatch builds a persona_settings setter that also supplies before/after values,
// raw-state reader, profile assignment, and applied confirmation so multi-setting batches can stage and
// reverse companion setting edits atomically.
func MeetingCompanionSettingSetBatch[S, R, C any](
	key string,
	readProfile func(context.Context) S,
	fieldOf func(S) MeetingCompanionSettings,
	fieldPtr func(*S) *MeetingCompanionSettings,
	hasStore func() bool,
	updateProfile func(context.Context, func(*S) error) (R, error),
	onChanged func(context.Context),
	adapt func(
		ctx context.Context,
		summary string,
		cardText func(i18n.Lang) string,
		apply func(context.Context) (string, error),
		before, after any,
		current func(S) any,
		assign func(*S) error,
		applied string,
		err error,
	) (C, error),
) func(context.Context, json.RawMessage) (C, error) {
	read := func(ctx context.Context) MeetingCompanionSettings { return fieldOf(readProfile(ctx)) }
	save := func(ctx context.Context, mutate func(*MeetingCompanionSettings)) error {
		if _, err := updateProfile(ctx, func(s *S) error { mutate(fieldPtr(s)); return nil }); err != nil {
			return err
		}
		if onChanged != nil {
			onChanged(ctx)
		}
		return nil
	}
	return func(ctx context.Context, raw json.RawMessage) (C, error) {
		summary, cardText, apply, err := SetMeetingCompanionSetting(ctx, key, raw, read, hasStore, save)
		if err != nil || cardText == nil {
			return adapt(ctx, summary, cardText, apply, nil, nil, nil, nil, "", err)
		}
		c := read(ctx)
		switch key {
		case MeetingLiveExplainerKey:
			next := bytes.Equal(bytes.TrimSpace(raw), []byte("true"))
			before := MeetingLiveExplainerOn(c)
			current := func(s S) any { return fieldOf(s).MeetingLiveExplainer }
			assign := func(s *S) error {
				fieldPtr(s).MeetingLiveExplainer = assistantwire.CompanionToggleOf(next)
				return nil
			}
			return adapt(ctx, summary, cardText, apply, before, next, current, assign, fmt.Sprintf("%s is %v now.", key, next), nil)
		case MeetingPrivateAskEnabledKey:
			next := bytes.Equal(bytes.TrimSpace(raw), []byte("true"))
			before := MeetingPrivateAskEnabled(c)
			current := func(s S) any { return fieldOf(s).MeetingPrivateAskEnabled }
			assign := func(s *S) error {
				fieldPtr(s).MeetingPrivateAskEnabled = assistantwire.CompanionToggleOf(next)
				return nil
			}
			return adapt(ctx, summary, cardText, apply, before, next, current, assign, fmt.Sprintf("%s is %v now.", key, next), nil)
		case MeetingLiveExplainerContextKey:
			cleaned, _ := ParseMeetingExplainerContextSetting(raw)
			before := MeetingLiveExplainerContext(c)
			current := func(s S) any { return fieldOf(s).MeetingLiveExplainerContext }
			assign := func(s *S) error {
				v := cleaned
				fieldPtr(s).MeetingLiveExplainerContext = &v
				return nil
			}
			return adapt(ctx, summary, cardText, apply, before, cleaned, current, assign, key+" updated.", nil)
		case MeetingPrivateAskModeKey:
			mode, _ := ParseMeetingPrivateAskModeSetting(raw)
			before := MeetingPrivateAskMode(c)
			current := func(s S) any { return fieldOf(s).MeetingPrivateAskMode }
			assign := func(s *S) error {
				fieldPtr(s).MeetingPrivateAskMode = assistantwire.PrivateAskMode(mode)
				return nil
			}
			return adapt(ctx, summary, cardText, apply, before, mode, current, assign, fmt.Sprintf("%s is %s now.", key, mode), nil)
		default:
			return adapt(ctx, summary, cardText, apply, nil, nil, nil, nil, "", nil)
		}
	}
}
