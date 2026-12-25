package taskapp

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestStaleHistoricalPeerReleasedForResumedRecovery documents why an older linked session that is stale-unknown or
// stopped/history-only must not pin supervision.resumed_at once a newer current agent is settled. Genuinely active
// older links stay blocking (fail-closed).
func TestStaleHistoricalPeerReleasedForResumedRecovery(t *testing.T) {
	now := time.Now().UTC()
	oldAt := now.Add(-2 * time.Hour)
	newAt := now.Add(-time.Minute)
	agentAt := func(i int) (string, string, bool, time.Time) {
		switch i {
		case 0:
			return "box", "old-hist", true, oldAt
		case 1:
			return "box", "current", true, newAt
		}
		return "", "", false, time.Time{}
	}
	cases := []struct {
		name     string
		oldRow   proto.Session
		wantGone bool
	}{
		{
			name:     "stale unknown old row released",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: oldAt},
			wantGone: true,
		},
		{
			name:     "archived unknown old row released",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, UpdatedAt: oldAt},
			wantGone: true,
		},
		{
			name:     "archived unknown post-successor update stays even with an archive mark",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, UpdatedAt: now, ArchiveChangedAt: &now},
			wantGone: false,
		},
		{
			name:     "archived unknown post-successor update without an archive mark stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, UpdatedAt: now},
			wantGone: false,
		},
		{
			name:     "recent unarchived unknown old row stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: now},
			wantGone: false,
		},
		{
			name:     "archived working old row stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusWorking, State: proto.StateWorking, Archived: true, UpdatedAt: now},
			wantGone: false,
		},
		{
			name:     "archived unknown old row with a pending question stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, PendingInteractions: 1, UpdatedAt: now},
			wantGone: false,
		},
		{
			name:     "archived unknown old row with queued input stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, Queued: []string{"next"}, UpdatedAt: now},
			wantGone: false,
		},
		{
			name:     "offline history old row released",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusOffline, State: proto.StateOffline, SourceKind: "codex_history", UpdatedAt: oldAt},
			wantGone: true,
		},
		{
			name:     "active working old row stays",
			oldRow:   proto.Session{MachineID: "box", SessionID: "old-hist", Status: proto.StatusWorking, State: proto.StateWorking, PaneID: "%1", UpdatedAt: now},
			wantGone: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			current := proto.Session{MachineID: "box", SessionID: "current", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now}
			gone := SupersededAgents(2, agentAt, []proto.Session{tc.oldRow, current})
			if got := gone[[2]string{"box", "old-hist"}]; got != tc.wantGone {
				t.Fatalf("old-hist gone=%v, want %v (gone=%v)", got, tc.wantGone, gone)
			}
		})
	}
}

func TestArchivedUnknownCannotElectItselfSupersessionLatest(t *testing.T) {
	t0 := time.Now().UTC().Add(-time.Hour)
	rows := []proto.Session{
		{MachineID: "box", SessionID: "first", Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: t0},
		{MachineID: "box", SessionID: "archived", Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, Host: "runtime-host", UpdatedAt: t0.Add(time.Minute)},
	}
	gone := SupersededAgents(2, func(i int) (string, string, bool, time.Time) {
		return "box", rows[i].SessionID, true, t0.Add(time.Duration(i) * time.Minute)
	}, rows)
	if len(gone) != 0 {
		t.Fatalf("an archived unknown row became the live successor: %v", gone)
	}
}

func TestArchivedHistoricalPeerDoesNotHoldSettlement(t *testing.T) {
	now := time.Now().UTC()
	oldAt := now.Add(-2 * time.Hour)
	newAt := now.Add(-time.Minute)
	for _, tc := range []struct {
		name        string
		oldRow      proto.Session
		wantSettled bool
	}{
		{
			name: "archived unknown previous session",
			oldRow: proto.Session{
				MachineID: "box", SessionID: "old-hist", Title: "Previous worker",
				Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, UpdatedAt: oldAt,
			},
			wantSettled: true,
		},
		{
			name: "archived unknown previous session with post-successor update",
			oldRow: proto.Session{
				MachineID: "box", SessionID: "old-hist", Title: "Previous worker",
				Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, UpdatedAt: now,
			},
			wantSettled: false,
		},
		{
			name: "unarchived unknown previous session",
			oldRow: proto.Session{
				MachineID: "box", SessionID: "old-hist", Title: "Previous worker",
				Status: proto.StatusUnknown, State: proto.StateUnknown, UpdatedAt: now,
			},
			wantSettled: false,
		},
		{
			name: "archived working previous session",
			oldRow: proto.Session{
				MachineID: "box", SessionID: "old-hist", Title: "Previous worker",
				Status: proto.StatusWorking, State: proto.StateWorking, Archived: true, UpdatedAt: now,
			},
			wantSettled: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := proto.Session{
				MachineID: "box", SessionID: "current", Title: "Current worker",
				Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now,
			}
			rows := []proto.Session{tc.oldRow, current}
			linkedAt := []time.Time{oldAt, newAt}
			link := func(i int) (string, string, bool, time.Time) {
				return "box", rows[i].SessionID, true, linkedAt[i]
			}
			gone := SupersededAgents(len(rows), link, rows)
			settledIn := func(_ []proto.Session, c proto.Session) bool {
				return AgentSettled(c, c.SessionID == "current", now, false)
			}
			if got := TaskAgentsSettledCurrent(len(rows), func(i int) (string, string, bool) {
				m, sid, active, _ := link(i)
				return m, sid, active
			}, rows, gone, settledIn); got != tc.wantSettled {
				t.Fatalf("TaskAgentsSettledCurrent = %v, want %v (gone=%v)", got, tc.wantSettled, gone)
			}
			active := make([]int, 0, len(rows))
			for i := range rows {
				if !gone[[2]string{"box", rows[i].SessionID}] {
					active = append(active, i)
				}
			}
			holders := FormatTaskSettleHolders(len(active), func(i int) (string, string, string) {
				c := rows[active[i]]
				return c.MachineID, c.SessionID, c.Title
			}, CurrentTaskAgents(rows, gone), nil, nil, settledIn)
			if tc.wantSettled && holders != "" {
				t.Fatalf("settlement is still held by %q", holders)
			}
			if !tc.wantSettled && !strings.Contains(holders, "Previous worker") {
				t.Fatalf("active previous session must keep holding settlement, got %q", holders)
			}
			reviewErr := ResumedReviewError("task", rows, CurrentTaskAgents(rows, gone), nil, len(active),
				func(i int) (string, string, string, bool) {
					c := rows[active[i]]
					return c.MachineID, c.SessionID, c.Title, false
				},
				func(c proto.Session) (bool, bool, bool) { return settledIn(nil, c), false, false })
			if reviewErr == nil {
				t.Fatal("ResumedReviewError must keep its refusal detail")
			}
			if tc.wantSettled && strings.Contains(reviewErr.Error(), "Previous worker") {
				t.Fatalf("refusal still names the archived predecessor: %v", reviewErr)
			}
			if !tc.wantSettled && !strings.Contains(reviewErr.Error(), "Previous worker") {
				t.Fatalf("refusal must name the unsafe predecessor: %v", reviewErr)
			}
		})
	}
}

func TestLatestArchivedUnknownRemainsASettleHolder(t *testing.T) {
	now := time.Now().UTC()
	rows := []proto.Session{
		{MachineID: "box", SessionID: "earlier", Title: "Earlier worker", Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now.Add(-time.Hour)},
		{MachineID: "box", SessionID: "latest", Title: "Latest worker", Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: true, UpdatedAt: now},
	}
	gone := SupersededAgents(2, func(i int) (string, string, bool, time.Time) {
		return "box", rows[i].SessionID, true, now.Add(time.Duration(i) * time.Minute)
	}, rows)
	if gone[[2]string{"box", "latest"}] {
		t.Fatalf("the latest archived unknown link must not be superseded: %v", gone)
	}
	settledIn := func(_ []proto.Session, c proto.Session) bool {
		return AgentSettled(c, true, now, false)
	}
	if TaskAgentsSettledCurrent(2, func(i int) (string, string, bool) {
		return "box", rows[i].SessionID, true
	}, rows, gone, settledIn) {
		t.Fatal("a latest archived unknown row must keep the task unsettled")
	}
	holders := FormatTaskSettleHolders(2, func(i int) (string, string, string) {
		return "box", rows[i].SessionID, rows[i].Title
	}, rows, nil, nil, settledIn)
	if !strings.Contains(holders, "Latest worker") {
		t.Fatalf("latest archived unknown row is not named as a holder: %q", holders)
	}
}

func TestSingleUnknownRemainsASettleHolder(t *testing.T) {
	for _, archived := range []bool{false, true} {
		name := "unarchived"
		if archived {
			name = "archived"
		}
		t.Run(name, func(t *testing.T) {
			row := proto.Session{
				MachineID: "box", SessionID: "only", Title: "Only worker",
				Status: proto.StatusUnknown, State: proto.StateUnknown, Archived: archived,
			}
			gone := SupersededAgents(1, func(int) (string, string, bool, time.Time) {
				return "box", "only", true, time.Now().UTC()
			}, []proto.Session{row})
			if len(gone) != 0 {
				t.Fatalf("a lone unknown row must not be superseded: %v", gone)
			}
			if AgentSettled(row, false, time.Time{}, false) {
				t.Fatal("a lone unknown row must not settle without proof")
			}
			holders := FormatTaskSettleHolders(1, func(int) (string, string, string) {
				return "box", "only", row.Title
			}, []proto.Session{row}, nil, nil, func(_ []proto.Session, c proto.Session) bool {
				return AgentSettled(c, false, time.Time{}, false)
			})
			if !strings.Contains(holders, "Only worker") || !strings.Contains(holders, "(unknown)") {
				t.Fatalf("unknown row must remain visible as the settle holder, got %q", holders)
			}
		})
	}
}
