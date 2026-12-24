package recordingwire

import (
	"bytes"
	"errors"
	"fmt"
	"time"
)

// SessionRef names one session the way the rest of the API does.
type SessionRef struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
}

// LiveSegment is one finished sentence of the live log: seconds from the recording's start, as the upload's
// segments. Text "" is a placeholder position (an empty sentence), never fed.
type LiveSegment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
	// Source is whose sentence it is in hub mode (SourceHub, SourceDevice: filled from the phone's uploads); absent in
	// device mode. Only the hub sets it.
	Source string `json:"source,omitempty"`
}

// AskSource is an earlier meeting (kind recordings) or a project (kind projects) an answer drew on; When, Start and End
// are the meeting's minutes' (#4713: clients format Start / End and show When only without them).
type AskSource struct {
	Kind  string    `json:"kind"`
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	When  string    `json:"when,omitempty"`
	Start time.Time `json:"start,omitzero"`
	End   time.Time `json:"end,omitzero"`
}

// LiveAsk is a question asked during the meeting (POST /api/v1/recordings/{id}/ask) and its answer.
type LiveAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	// QuestionSent is the question as the request had it ("" without one), what a retry with the same id is matched on.
	QuestionSent   string      `json:"question_sent,omitempty"`
	QuestionSource string      `json:"question_source"`
	At             *float64    `json:"at,omitempty"`
	LiveNext       *int        `json:"live_next,omitempty"`
	State          string      `json:"state"` // pending | answered | failed
	Answer         string      `json:"answer"`
	Lang           string      `json:"lang"`
	Speak          bool        `json:"speak"`
	Sources        []AskSource `json:"sources"`
	Error          string      `json:"error,omitempty"`
	AskedAt        time.Time   `json:"asked_at"`
	AnsweredAt     *time.Time  `json:"answered_at,omitempty"`
	// Fed is the hub's: the answer already went to the attending session in a batch.
	Fed bool `json:"fed,omitempty"`
	// Room meetings (docs/assistant/meeting-minutes.md "Asking the room"). Via is the way it is answered (AskViaRoom or
	// AskViaMaterial), fixed when its first attempt goes out ("" before); Spoken the request's spoken (a Talk span);
	// Heard the lines a heard question was made of; Attempts the messages it sent the room, the latest last.
	Via      string        `json:"via,omitempty"`
	Spoken   bool          `json:"spoken,omitempty"`
	Heard    []LiveSegment `json:"heard,omitempty"`
	Attempts []AskAttempt  `json:"attempts,omitempty"`
	// Captions: a heard question a meeting bot asked for a caption that named Persona (no tap): answered only when the
	// caption speaks to Persona, else it ends no_answer and nobody is told.
	Captions bool `json:"captions,omitempty"`
}

// AskAttempt is one message a room ask sent the room: its attempt number k (1 for the first), its client_msg_id
// (ask-<id>-<k>), the room's last line before it (where its turn is read from) and when it went out.
type AskAttempt struct {
	K      int       `json:"k"`
	MsgID  string    `json:"msg_id"`
	Base   int       `json:"base"`
	SentAt time.Time `json:"sent_at,omitzero"`
}

// Live is live.json: the live log of an attended meeting and what became of it.
type Live struct {
	Segments []LiveSegment `json:"segments"` // index = position
	Bytes    int           `json:"bytes"`    // the live text's bytes in all (maxLiveBytes)
	Fed      int           `json:"fed"`      // positions given to FedTo at least once
	// FedTo is the session last fed (resolved: the main chat by its real ids), FedAt when.
	FedTo *SessionRef `json:"fed_to,omitempty"`
	FedAt time.Time   `json:"fed_at,omitzero"`
	// EndedAt is when the hub first saw an upload carrying ended_at (PutRecording); EndFed that the end batch went out.
	EndedAt time.Time `json:"ended_at,omitzero"`
	EndFed  bool      `json:"end_fed,omitempty"`
	// Problem is the last feeding problem (attendee_unavailable, attendee_not_allowed), the feeder's.
	Problem string `json:"problem,omitempty"`
	// Full: sentences were refused for the limits (ErrLiveFull), so the phone stopped sending them (problem live_full).
	Full bool      `json:"full,omitempty"`
	Asks []LiveAsk `json:"asks,omitempty"`
	// AsksRev is the asks' revision (the meeting_live event's asks): it goes up whenever they change (LiveUpdate).
	AsksRev int64 `json:"asks_rev,omitempty"`
	// Topics are the meeting's topics as its room set them (meeting_topics_set, TopicsSet), TopicsAt their last change
	// and TopicsRev their revision (the meeting_live event's topics), which goes up whenever they change (LiveUpdate).
	// Kept here, they go with the transcript: the trim takes live.json.
	Topics    []LiveTopic `json:"topics,omitempty"`
	TopicsAt  time.Time   `json:"topics_at,omitzero"`
	TopicsRev int64       `json:"topics_rev,omitempty"`
	// Highlights are the meeting's highlights so far as its room set them (meeting_highlights_set, HighlightsSet),
	// the earliest first; HighlightsAt their last change and HighlightsRev their revision (the meeting_live event's
	// highlights), which goes up whenever they change (LiveUpdate). They go with the transcript as the topics do.
	Highlights    []LiveHighlight `json:"highlights,omitempty"`
	HighlightsAt  time.Time       `json:"highlights_at,omitzero"`
	HighlightsRev int64           `json:"highlights_rev,omitempty"`
	// Explainer holds per-meeting real-time auto-explainer overrides (owner-private).
	Explainer    *ExplainerConfig `json:"explainer,omitempty"`
	ExplainerRev int64            `json:"explainer_rev,omitempty"`
	// Explanations are owner-private concept explanations generated asynchronously during the meeting.
	Explanations       []LiveExplanation `json:"explanations,omitempty"`
	ExplanationsRev    int64             `json:"explanations_rev,omitempty"`
	ExplanationsCursor int               `json:"explanations_cursor,omitempty"`
	ExplanationsAt     time.Time         `json:"explanations_at,omitzero"`
	// PrivateAsks are owner-private questions asked during the meeting (direct model or main_chat record).
	PrivateAsks    []PrivateAsk `json:"private_asks,omitempty"`
	PrivateAsksRev int64        `json:"private_asks_rev,omitempty"`
}

// ExplainerToggle is a closed tri-state override (unset, off, on) serialized as JSON true/false when set.
type ExplainerToggle uint8

const (
	ExplainerToggleUnset ExplainerToggle = iota
	ExplainerToggleOff
	ExplainerToggleOn
)

// ExplainerToggleOf encodes a concrete boolean as a set ExplainerToggle.
func ExplainerToggleOf(v bool) ExplainerToggle {
	if v {
		return ExplainerToggleOn
	}
	return ExplainerToggleOff
}

// Valid reports whether t is a defined ExplainerToggle state.
func (t ExplainerToggle) Valid() bool { return t <= ExplainerToggleOn }

// IsZero reports whether the override is unset (used by json omitzero).
func (t ExplainerToggle) IsZero() bool { return t == ExplainerToggleUnset }

// Set reports whether an explicit override was stored.
func (t ExplainerToggle) Set() bool { return t != ExplainerToggleUnset }

// Bool reports whether the override is explicitly enabled.
func (t ExplainerToggle) Bool() bool { return t == ExplainerToggleOn }

// MarshalJSON encodes set overrides as JSON true/false and unset as null.
func (t ExplainerToggle) MarshalJSON() ([]byte, error) {
	switch t {
	case ExplainerToggleOn:
		return []byte("true"), nil
	case ExplainerToggleOff:
		return []byte("false"), nil
	case ExplainerToggleUnset:
		return []byte("null"), nil
	default:
		return nil, fmt.Errorf("invalid ExplainerToggle %d", t)
	}
}

// UnmarshalJSON decodes JSON true/false/null into the closed tri-state override.
func (t *ExplainerToggle) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	switch {
	case bytes.Equal(trimmed, []byte("true")):
		*t = ExplainerToggleOn
		return nil
	case bytes.Equal(trimmed, []byte("false")):
		*t = ExplainerToggleOff
		return nil
	case bytes.Equal(trimmed, []byte("null")):
		*t = ExplainerToggleUnset
		return nil
	default:
		return fmt.Errorf("invalid explainer toggle %q", string(trimmed))
	}
}

// ExplainerConfig holds optional per-meeting overrides for the real-time auto-explainer.
type ExplainerConfig struct {
	Enabled    ExplainerToggle `json:"enabled,omitzero"`
	Context    string          `json:"context,omitempty"`
	ContextSet bool            `json:"context_set,omitempty"`
	UpdatedAt  time.Time       `json:"updated_at,omitzero"`
}

// ExplanationID identifies one auto-explained concept card on a recording's live document.
type ExplanationID string

// PrivateAskID identifies one owner-private question recorded on a recording's live document.
type PrivateAskID string

// PrivateAskMessageID identifies a main-chat client message associated with a private question.
type PrivateAskMessageID string

// PrivateAskMode is the closed channel enum for one private question record.
type PrivateAskMode string

const (
	PrivateAskModeDirect   PrivateAskMode = "direct"
	PrivateAskModeMainChat PrivateAskMode = "main_chat"
	PrivateAskModeUnknown  PrivateAskMode = "unknown"
)

// Valid reports whether m is a known PrivateAskMode.
func (m PrivateAskMode) Valid() bool {
	return m == PrivateAskModeDirect || m == PrivateAskModeMainChat
}

// PrivateAskState is the closed lifecycle state of one private question.
type PrivateAskState string

const (
	PrivateAskStatePending  PrivateAskState = "pending"
	PrivateAskStateAnswered PrivateAskState = "answered"
	PrivateAskStateFailed   PrivateAskState = "failed"
	PrivateAskStateUnknown  PrivateAskState = "unknown"
)

// Valid reports whether s is a known PrivateAskState.
func (s PrivateAskState) Valid() bool {
	return s == PrivateAskStatePending || s == PrivateAskStateAnswered || s == PrivateAskStateFailed
}

// PrivateAskFailure is the closed failure code recorded when a private question fails.
type PrivateAskFailure string

const (
	PrivateAskFailureNone             PrivateAskFailure = ""
	PrivateAskFailureModelTimeout     PrivateAskFailure = "model_timeout"
	PrivateAskFailureModelUnavailable PrivateAskFailure = "model_unavailable"
	PrivateAskFailureModelError       PrivateAskFailure = "model_error"
	PrivateAskFailureInterrupted      PrivateAskFailure = "interrupted"
	PrivateAskFailureUnknown          PrivateAskFailure = "unknown"
)

// Valid reports whether f is a known PrivateAskFailure code.
func (f PrivateAskFailure) Valid() bool {
	switch f {
	case PrivateAskFailureNone, PrivateAskFailureModelTimeout, PrivateAskFailureModelUnavailable,
		PrivateAskFailureModelError, PrivateAskFailureInterrupted:
		return true
	default:
		return false
	}
}

// LiveExplanation is one auto-explained concept or difficult term spotted in the live transcript.
type LiveExplanation struct {
	ID          ExplanationID `json:"id"`
	Term        string        `json:"term"`
	NormKey     string        `json:"norm_key,omitempty"`
	At          float64       `json:"at"`
	Clock       string        `json:"clock,omitempty"`
	Explanation string        `json:"explanation"`
	CreatedAt   time.Time     `json:"created_at,omitzero"`
}

// PrivateAsk is one owner-private question asked during a meeting (never shared with the meeting room).
type PrivateAsk struct {
	ID               PrivateAskID        `json:"id"`
	Question         string              `json:"question"`
	Mode             PrivateAskMode      `json:"mode"`
	State            PrivateAskState     `json:"state"`
	Answer           string              `json:"answer,omitempty"`
	Error            PrivateAskFailure   `json:"error,omitempty"`
	Model            string              `json:"model,omitempty"`
	Conversation     *SessionRef         `json:"conversation,omitempty"`
	ClientMsgID      PrivateAskMessageID `json:"client_msg_id,omitempty"`
	RefExplanationID ExplanationID       `json:"ref_explanation_id,omitempty"`
	RefTerm          string              `json:"ref_term,omitempty"`
	RefAt            *float64            `json:"ref_at,omitempty"`
	AskedAt          time.Time           `json:"asked_at,omitzero"`
	AnsweredAt       time.Time           `json:"answered_at,omitzero"`
}

// LiveTopic is one topic of the meeting: its title, its state, the seconds from the start when it began (nil: not
// said) and the room's short note on it.
type LiveTopic struct {
	Title string   `json:"title"`
	State string   `json:"state"`
	At    *float64 `json:"at,omitempty"`
	Note  string   `json:"note,omitempty"`
}

// LiveHighlight is one highlight of the meeting so far: one short sentence and the minute of the live log it was
// made in, At the start of that minute's first line and End the end of its last, in seconds from the recording's
// start.
type LiveHighlight struct {
	Text string  `json:"text"`
	At   float64 `json:"at"`
	End  float64 `json:"end"`
}

// HighlightSaid is one highlight as the room names it (meeting_highlights_set): its text and SaidAt, the clock time
// (H:MM or HH:MM) of a batch line it was made in. Malformed: the room's item was not an object with a string text and
// a string said_at, which CleanHighlights refuses in its place.
type HighlightSaid struct {
	Text, SaidAt string
	Malformed    bool
}

// Attendance roles. Off is stored as "" (omitted in meta.json). Notes is a room meeting's only (#8851): its room keeps
// the live log, the topics and the highlights while Persona answers nothing (Answering), so a meeting Persona was not
// invited to still has its live view; #2981's top-level attendance never takes it.
const (
	AttendanceOff         = "off"
	AttendanceNotes       = "notes"
	AttendanceListener    = "listener"
	AttendanceParticipant = "participant"
)

// What was wrong with an upload's attendance fields (RecordingPut.AttendanceProblem); attending is off then.
const (
	AttendanceUnknownRole = "unknown_role" // attendance is not off, listener or participant
	AttendanceNotMeeting  = "not_meeting"  // a role on a recording whose kind is not meeting
	AttendanceBadSession  = "bad_session"  // attending_session has exactly one id, or one over maxSessionIDRunes
)

// The ways an ask is answered (LiveAsk.Via).
const (
	AskViaRoom     = "room"
	AskViaMaterial = "material"
)

// The topics of a room meeting (docs/assistant/meeting-minutes.md "Phase 2: live view"): each done, current (at most
// one) or open, set whole by the room.
const (
	TopicDone    = "done"
	TopicCurrent = "current"
	TopicOpen    = "open"
	// The limits of meeting_topics_set: a call over one is refused, saying which.
	MaxTopics     = 20
	MaxTopicTitle = 80  // characters
	MaxTopicNote  = 200 // characters
)

// The limits of meeting_highlights_set (docs/assistant/meeting-minutes.md "Phase 2b: highlights"): a call over one is
// refused, saying which.
const (
	MaxHighlights    = 4
	MaxHighlightText = 80 // characters, once on one line
)

var (
	// ErrNotAttending: the stored upload has attendance off.
	ErrNotAttending = errors.New("Persona does not attend this recording")
	// ErrLiveGap: from is above the positions held; a LiveGapError says how many there are.
	ErrLiveGap = errors.New("live sentences are missing before from")
	// ErrLiveFull: the live log reached maxLivePositions or maxLiveBytes; nothing of the request was stored.
	ErrLiveFull = errors.New("the live log of this recording is full")
	// ErrBadLive wraps what is wrong with a live request (a negative from, too many sentences).
	ErrBadLive = errors.New("invalid live sentences")
	// ErrBadTopics wraps the limit a meeting_topics_set call broke (CleanTopics).
	ErrBadTopics = errors.New("invalid topics")
	// ErrBadHighlights wraps the limit a meeting_highlights_set call broke (CleanHighlights, HighlightsSet).
	ErrBadHighlights = errors.New("invalid highlights")
)

// LiveGapError is ErrLiveGap with how many positions the hub holds: the phone sends again from Next. errors.As finds
// it as a LiveGapError and as a *LiveGapError.
type LiveGapError struct{ Next int }

func (e LiveGapError) Error() string { return fmt.Sprintf("%v: send from %d", ErrLiveGap, e.Next) }

func (e LiveGapError) Unwrap() error { return ErrLiveGap }

func (e LiveGapError) As(target any) bool {
	if p, ok := target.(**LiveGapError); ok {
		c := e
		*p = &c
		return true
	}
	return false
}
