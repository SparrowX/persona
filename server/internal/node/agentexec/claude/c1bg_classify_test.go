package claude

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestC1BgStatusMap(t *testing.T) {
	cases := map[string]string{
		"busy": proto.StatusWorking, "idle": proto.StatusIdle,
		"shell": proto.StatusIdle, "waiting": proto.StatusBlocked,
	}
	for raw, want := range cases {
		if got := MapBgStatus(raw); got != want {
			t.Errorf("MapBgStatus(%q) = %q, want %q", raw, got, want)
		}
	}
	if got := MapBgStatus("mystery"); got != "" {
		t.Errorf("unknown status = %q, want empty", got)
	}
}

func TestC1OnAgentsListIdle(t *testing.T) {
	a := host.Agent{AgentStatus: proto.StatusWorking}
	if got := OnAgentsList(a); got.AgentStatus != proto.StatusIdle {
		t.Fatalf("status = %q, want idle", got.AgentStatus)
	}
}

func TestC1ParkedJobShownIn(t *testing.T) {
	valid := func(id string) bool { return id == "ok-id" }
	cases := []struct {
		name               string
		sessionID, jobName string
		title              string
		want               string
	}{
		{"shown when title matches and id valid", "ok-id", "job", "job", "ok-id"},
		{"empty id", "", "job", "job", ""},
		{"invalid id", "bad", "job", "job", ""},
		{"empty name", "ok-id", "", "job", ""},
		{"title differs", "ok-id", "job", "other", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParkedJobShownIn(tc.sessionID, tc.jobName, tc.title, valid); got != tc.want {
				t.Fatalf("ParkedJobShownIn = %q, want %q", got, tc.want)
			}
		})
	}
}
