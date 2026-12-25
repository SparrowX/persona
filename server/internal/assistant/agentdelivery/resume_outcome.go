package agentdelivery

import (
	"cmp"
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

type resumePreflightError struct{ error }

func (e resumePreflightError) Unwrap() error { return e.error }

// MarkResumePreflight distinguishes a timed out local check from a wake
// whose actual outcome may be unknown.
func MarkResumePreflight(err error) error { return resumePreflightError{err} }

func ResumeFailedBeforeStart(err error) bool {
	_, ok := errors.AsType[resumePreflightError](err)
	return ok
}

type resumeAfterStartError struct{ error }

func (e resumeAfterStartError) Unwrap() error { return e.error }

// MarkResumeAfterStart keeps a later delivery failure from authorizing a replacement.
func MarkResumeAfterStart(err error) error { return resumeAfterStartError{err} }

func ResumeFailedAfterStart(err error) bool {
	_, ok := errors.AsType[resumeAfterStartError](err)
	return ok
}

// AnswerTakeoverNote records why the original linked session could not receive the answer.
func AnswerTakeoverNote(lang i18n.Lang, session proto.Session, cause error) map[string]string {
	reason := cmp.Or(textfmt.Clip(textfmt.OneLine(i18n.Localize(cause, lang)), 240), "the original session could not be resumed")
	return map[string]string{
		"text":       i18n.T(lang, "assistant-tasks.answer_takeover_note", i18n.Args{"reason": reason}),
		"from":       "assistant",
		"delivery":   "supervisor_takeover",
		"machine_id": session.MachineID, "session_id": session.SessionID,
	}
}
