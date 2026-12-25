package logread

import "context"

// historyPageSource is a closed source value: its unexported tag can only be set by the constructors below.
type historyPageSource struct{ tag uint8 }

const (
	historyPageTag uint8 = iota + 1
	historyUserInputsTag
	historyHandoffTag
	historyQuietStoredTag
	historyConversationReadTag
	historyAutofreshTag
	historyTailItemsTag
)

const (
	historyUnknownComment          = "/* src:hist_unknown */ "
	historyPageComment             = "/* src:hist_page */ "
	historyUserInputsComment       = "/* src:hist_user_inputs */ "
	historyHandoffComment          = "/* src:hist_handoff */ "
	historyQuietStoredComment      = "/* src:hist_quiet_stored */ "
	historyConversationReadComment = "/* src:hist_conv_read */ "
	historyAutofreshComment        = "/* src:hist_autofresh */ "
	historyTailItemsComment        = "/* src:hist_tail_items */ "
)

// HistoryPageSourceUnknown marks a stored-page read outside the seven named entries.
func HistoryPageSourceUnknown() historyPageSource { return historyPageSource{} }

// HistoryPageSourcePage marks the main stored-page read.
func HistoryPageSourcePage() historyPageSource { return historyPageSource{tag: historyPageTag} }

// HistoryPageSourceUserInputs marks the user-input index read.
func HistoryPageSourceUserInputs() historyPageSource {
	return historyPageSource{tag: historyUserInputsTag}
}

// HistoryPageSourceHandoff marks the handoff read.
func HistoryPageSourceHandoff() historyPageSource { return historyPageSource{tag: historyHandoffTag} }

// HistoryPageSourceQuietStored marks the quiet stored-conversation read.
func HistoryPageSourceQuietStored() historyPageSource {
	return historyPageSource{tag: historyQuietStoredTag}
}

// HistoryPageSourceConversationRead marks the logical conversation page read.
func HistoryPageSourceConversationRead() historyPageSource {
	return historyPageSource{tag: historyConversationReadTag}
}

// HistoryPageSourceAutofresh marks the automatic-freshness probe read.
func HistoryPageSourceAutofresh() historyPageSource {
	return historyPageSource{tag: historyAutofreshTag}
}

// HistoryPageSourceTailItems marks the physical tail-item read.
func HistoryPageSourceTailItems() historyPageSource {
	return historyPageSource{tag: historyTailItemsTag}
}

type historyPageSourceKey struct{}

// WithHistoryPageSource marks ctx's stored-page reads with one closed source value.
func WithHistoryPageSource(ctx context.Context, source historyPageSource) context.Context {
	return context.WithValue(ctx, historyPageSourceKey{}, source)
}

// HistoryPageSQL puts the selected fixed source comment in front of the final statement.
func HistoryPageSQL(ctx context.Context, query string) string {
	source, _ := ctx.Value(historyPageSourceKey{}).(historyPageSource)
	return source.comment() + query
}

func (s historyPageSource) comment() string {
	switch s.tag {
	case historyPageTag:
		return historyPageComment
	case historyUserInputsTag:
		return historyUserInputsComment
	case historyHandoffTag:
		return historyHandoffComment
	case historyQuietStoredTag:
		return historyQuietStoredComment
	case historyConversationReadTag:
		return historyConversationReadComment
	case historyAutofreshTag:
		return historyAutofreshComment
	case historyTailItemsTag:
		return historyTailItemsComment
	default:
		return historyUnknownComment
	}
}
