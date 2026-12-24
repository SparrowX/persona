package recordingwire

import "time"

// MeetingPolicy is the owner's meeting policy the recording module reads from the core in one pass: the glossary
// used to spell a meeting's terms, the while-recording guard reminders (#22603), whether live meeting rooms may use
// WebFetch in addition to WebSearch, and the debug-only speaker-turns import switch (#17674). The zero value means no
// glossary, no guard reminders, web read off and speaker-turns import off.
type MeetingPolicy struct {
	// Glossary are the owner's cleaned meeting terms, one per line.
	Glossary []string
	// GuardQuiet is the quiet-no-speech reminder delay; 0 turns that reminder off.
	GuardQuiet time.Duration
	// GuardLimit is the maximum recording length reminder; 0 turns that reminder off.
	GuardLimit time.Duration
	// GuardAutoEnd ends a quiet meeting nobody answered after its reminder.
	GuardAutoEnd bool
	// RoomWebRead lets live meeting rooms use WebFetch in addition to WebSearch.
	RoomWebRead bool
	// SpeakerTurnsImport enables PUT /api/v1/recordings/{id}/speakers/turns.
	SpeakerTurnsImport bool
	// LiveExplainerEnabled is the global default for real-time auto-explanations (default false).
	LiveExplainerEnabled bool
	// LiveExplainerContext is the optional default scene/filter guidance for real-time explanations.
	LiveExplainerContext string
	// PrivateAskEnabled controls whether private questions are available during meetings (default true).
	PrivateAskEnabled bool
	// PrivateAskMode selects "direct" (default independent direct model) or "main_chat" (follow main chat).
	PrivateAskMode string
}
