package traytell

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func hotPathTraySize(tb testing.TB) int {
	tb.Helper()
	scale := os.Getenv("PERSONA_HOT_PATH_SCALE")
	if scale == "" {
		scale = "large"
	}
	if scale != "large" && scale != "small" {
		tb.Fatalf("PERSONA_HOT_PATH_SCALE = %q, want large or small", scale)
	}
	n := 10000
	if scale == "small" {
		n = 256
	}
	if raw := os.Getenv("PERSONA_TRAY_BENCH_TODOS"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200000 {
			tb.Fatalf("PERSONA_TRAY_BENCH_TODOS = %q, want an integer from 1 to 200000", raw)
		}
		n = v
	}
	return n
}

func hotPathTraySessions() ([]*proto.Session, []proto.Interaction) {
	const sessionCount = 64
	sessions := make([]*proto.Session, sessionCount)
	for i := range sessions {
		state, status := "idle", "idle"
		switch i % 4 {
		case 0:
			state, status = "working", "working"
		case 1:
			state, status = "needs_you", "blocked"
		case 2:
			state, status = "unread", "done"
		}
		sessions[i] = &proto.Session{
			MachineID: "box",
			SessionID: fmt.Sprintf("s%06d", i),
			State:     state,
			Status:    status,
			UpdatedAt: time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC).Add(-time.Duration(i) * time.Minute),
		}
	}
	interactions := make([]proto.Interaction, 32)
	for i := range interactions {
		session := sessions[i%len(sessions)]
		interactions[i] = proto.Interaction{
			ID:         fmt.Sprintf("interaction-%03d", i),
			MachineID:  session.MachineID,
			SessionID:  session.SessionID,
			Kind:       "question",
			CreatedAt:  time.Date(2026, 12, 24, 11, 30, 0, 0, time.UTC).Add(-time.Duration(i) * time.Second),
			Delegating: i%3 == 0,
		}
	}
	return sessions, interactions
}

func hotPathTrayInput(interactions []proto.Interaction) assistantwire.TrayInput {
	return assistantwire.TrayInput{
		Main:                 "chat_0",
		BackgroundSupervisor: "background-supervisor",
		Interactions:         interactions,
		Now:                  time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC),
	}
}

func TestHotPathScaleSmoke(t *testing.T) {
	n := 64
	if testing.Short() {
		n = 16
	}
	rows, plans := benchList(n, 0)
	rowsFn := trayRowsSlice(rows)
	sessions, interactions := hotPathTraySessions()
	in := hotPathTrayInput(interactions)
	var teller Teller
	events := teller.Round(1, rowsFn, func([]string) map[string]assistantwire.TrayPlan { return plans }, in, sessions, time.UTC)
	if len(events) == 0 {
		t.Fatal("the first tray round published no events")
	}
	if _, ok := teller.Of("chat_0"); !ok {
		t.Fatal("the main conversation has no tray after the round")
	}
}

func BenchmarkHotPathScalePoll(b *testing.B) {
	n := hotPathTraySize(b)
	rows, plans := benchList(n, 0)
	rowsFn := trayRowsSlice(rows)
	load := func([]string) map[string]assistantwire.TrayPlan { return plans }

	b.Run("unchanged_poll", func(b *testing.B) {
		sessions, interactions := hotPathTraySessions()
		in := hotPathTrayInput(interactions)
		var teller Teller
		teller.Round(1, rowsFn, load, in, sessions, time.UTC)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			teller.Round(1, rowsFn, load, in, sessions, time.UTC)
		}
	})

	b.Run("new_generation", func(b *testing.B) {
		sessions, interactions := hotPathTraySessions()
		in := hotPathTrayInput(interactions)
		changed := append([]assistantwire.TrayTodo(nil), rows...)
		for i := 0; i < min(8, len(changed)); i++ {
			changed[i].Title = fmt.Sprintf("Synthetic changed task %06d", i)
		}
		changedRowsFn := trayRowsSlice(changed)
		var teller Teller
		teller.Round(1, rowsFn, load, in, sessions, time.UTC)
		generation := uint64(1)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; b.Loop(); i++ {
			generation = uint64(i + 2)
			list := rowsFn
			if i%2 == 0 {
				list = changedRowsFn
			}
			teller.Round(generation, list, load, in, sessions, time.UTC)
		}
	})

	b.Run("session_state_churn", func(b *testing.B) {
		sessions, interactions := hotPathTraySessions()
		in := hotPathTrayInput(interactions)
		var teller Teller
		teller.Round(1, rowsFn, load, in, sessions, time.UTC)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; b.Loop(); i++ {
			if i%2 == 0 {
				sessions[0].State, sessions[0].Status = "idle", "idle"
			} else {
				sessions[0].State, sessions[0].Status = "working", "working"
			}
			teller.Round(1, rowsFn, load, in, sessions, time.UTC)
		}
	})
}
