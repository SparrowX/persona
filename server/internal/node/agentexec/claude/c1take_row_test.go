package claude

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestC1TakeoverRowState(t *testing.T) {
	offline := proto.StatusOffline
	interrupted := proto.StatusInterrupted
	active := proto.StatusWorking

	t.Run("terminal stoppable", func(t *testing.T) {
		st, ok := TakeoverRowState(proto.SourceClaudeTerminal, active, true)
		if !ok || !st.Running || !st.CanResume || st.Reason != "" {
			t.Fatalf("state %+v ok=%v", st, ok)
		}
	})
	t.Run("terminal not stoppable", func(t *testing.T) {
		st, ok := TakeoverRowState(proto.SourceClaudeTerminal, active, false)
		if !ok || !st.Running || st.CanResume || st.Reason != proto.ClaudeTakeoverUnavailable {
			t.Fatalf("state %+v ok=%v", st, ok)
		}
	})
	t.Run("desktop", func(t *testing.T) {
		st, ok := TakeoverRowState(proto.SourceClaudeDesktop, active, true)
		if !ok || !st.Running || st.CanResume || st.Reason != proto.ClaudeTakeoverDesktop {
			t.Fatalf("state %+v ok=%v", st, ok)
		}
		for _, status := range []string{offline, interrupted} {
			st, _ := TakeoverRowState(proto.SourceClaudeDesktop, status, true)
			if st.Running {
				t.Errorf("desktop %s should not be running", status)
			}
		}
	})
	t.Run("bg never resumable", func(t *testing.T) {
		st, ok := TakeoverRowState(proto.SourceClaudeBg, active, true)
		if !ok || !st.Running || st.CanResume || st.Reason != proto.ClaudeTakeoverUnavailable {
			t.Fatalf("state %+v ok=%v", st, ok)
		}
	})
	t.Run("untagged only when ended", func(t *testing.T) {
		if _, ok := TakeoverRowState("", active, true); ok {
			t.Fatal("active untagged row must be skipped")
		}
		for _, status := range []string{offline, interrupted} {
			st, ok := TakeoverRowState("", status, true)
			if !ok || !st.CanResume || st.Running {
				t.Errorf("untagged %s: state %+v ok=%v", status, st, ok)
			}
		}
	})
	t.Run("unknown source skipped", func(t *testing.T) {
		if _, ok := TakeoverRowState("mystery", active, true); ok {
			t.Fatal("unknown source must be skipped")
		}
	})
}
