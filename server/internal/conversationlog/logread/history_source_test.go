package logread

import (
	"context"
	"strings"
	"testing"
)

func TestHistoryPageSQLUsesOnlyFixedSourcePrefixes(t *testing.T) {
	const statement = "WITH bounds AS MATERIALIZED (SELECT 1)"
	cases := []struct {
		source historyPageSource
		tag    string
	}{
		{HistoryPageSourceUnknown(), "/* src:hist_unknown */ "},
		{HistoryPageSourcePage(), "/* src:hist_page */ "},
		{HistoryPageSourceUserInputs(), "/* src:hist_user_inputs */ "},
		{HistoryPageSourceHandoff(), "/* src:hist_handoff */ "},
		{HistoryPageSourceQuietStored(), "/* src:hist_quiet_stored */ "},
		{HistoryPageSourceConversationRead(), "/* src:hist_conv_read */ "},
		{HistoryPageSourceAutofresh(), "/* src:hist_autofresh */ "},
		{HistoryPageSourceTailItems(), "/* src:hist_tail_items */ "},
		{historyPageSource{tag: 255}, "/* src:hist_unknown */ "},
	}
	for _, tc := range cases {
		ctx := WithHistoryPageSource(context.Background(), tc.source)
		if got := HistoryPageSQL(ctx, statement); got != tc.tag+statement {
			t.Errorf("source %d: SQL = %q, want fixed prefix %q", tc.source.tag, got, tc.tag)
		}
	}
	if got := HistoryPageSQL(context.Background(), statement); got != "/* src:hist_unknown */ "+statement {
		t.Fatalf("unspecified source = %q, want unknown prefix", got)
	}
}

func TestHistoryPageSQLDoesNotRenderRequestData(t *testing.T) {
	ctx := WithHistoryPageSource(context.Background(), HistoryPageSourcePage())
	ctx = context.WithValue(ctx, historyPageRequestKey{}, `["machine","session"]`)
	query := "SELECT payload FROM conversation_items WHERE session_id=$1"
	got := HistoryPageSQL(ctx, query)
	if strings.Count(got, "/* src:") != 1 || !strings.HasPrefix(got, "/* src:hist_page */ ") {
		t.Fatalf("unexpected source block: %q", got)
	}
	prefix, _, _ := strings.Cut(got, "*/ ")
	if strings.Contains(prefix, "machine") || strings.Contains(prefix, "session") {
		t.Fatalf("request data leaked into the statement prefix: %q", prefix)
	}
}

type historyPageRequestKey struct{}
