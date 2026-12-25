package kernel

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

// TestAuthorizeDirectionView pins the live-seat boundary: only the current lead conversation (or the bound external
// Agent seat on its machine) passes, and the authoritative tenure is returned verbatim.
func TestAuthorizeDirectionView(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	sameMachine := func(a, b string) bool { return a != "" && b != "" && a == b }

	native := modapi.WorkspaceDirection{ID: "conv-lead", TenureID: "tenure-native"}
	external := modapi.WorkspaceDirection{
		ID: "dir-external", TenureID: "tenure-external",
		MachineID: "mac-1", SessionID: "agent-seat-1",
	}

	cases := []struct {
		name        string
		view        modapi.WorkspaceDirection
		call        modapi.ToolCall
		sameMachine func(string, string) bool
		wantTenure  modapi.WorkspaceTenureID
		wantErr     bool
	}{
		{
			name:        "current native lead session",
			view:        native,
			call:        modapi.ToolCall{Session: "conv-lead"},
			sameMachine: sameMachine,
			wantTenure:  "tenure-native",
		},
		{
			name:        "native lead with matching machine",
			view:        modapi.WorkspaceDirection{ID: "conv-lead", TenureID: "tenure-native", MachineID: "mac-1"},
			call:        modapi.ToolCall{Machine: wireids.MachineID("mac-1"), Session: "conv-lead"},
			sameMachine: sameMachine, wantTenure: "tenure-native",
		},
		{
			name:        "former lead session after handover",
			view:        native,
			call:        modapi.ToolCall{Session: "conv-old-lead"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "another direction's session",
			view:        native,
			call:        modapi.ToolCall{Session: "conv-other"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "empty calling session",
			view:        native,
			call:        modapi.ToolCall{},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name: "ended direction",
			view: func() modapi.WorkspaceDirection {
				v := native
				v.EndedAt = now
				return v
			}(),
			call:        modapi.ToolCall{Session: "conv-lead"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "direction without an authoritative seat tenure",
			view:        modapi.WorkspaceDirection{ID: "conv-legacy"},
			call:        modapi.ToolCall{Session: "conv-legacy"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "current external Agent seat on its machine",
			view:        external,
			call:        modapi.ToolCall{Machine: wireids.MachineID("mac-1"), Session: "agent-seat-1"},
			sameMachine: sameMachine, wantTenure: "tenure-external",
		},
		{
			name:        "external direction called by another session",
			view:        external,
			call:        modapi.ToolCall{Machine: wireids.MachineID("mac-1"), Session: "agent-seat-2"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "external seat called from another machine",
			view:        external,
			call:        modapi.ToolCall{Machine: wireids.MachineID("mac-2"), Session: "agent-seat-1"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "external seat call missing machine",
			view:        external,
			call:        modapi.ToolCall{Session: "agent-seat-1"},
			sameMachine: sameMachine, wantErr: true,
		},
		{
			name:        "host machine check unavailable",
			view:        external,
			call:        modapi.ToolCall{Machine: wireids.MachineID("mac-1"), Session: "agent-seat-1"},
			sameMachine: nil, wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := AuthorizeDirectionView(tc.view, tc.call, tc.sameMachine)
			if tc.wantErr {
				if err != modapi.ErrWorkspaceLeadUnauthorized {
					t.Fatalf("err = %v, want %v", err, modapi.ErrWorkspaceLeadUnauthorized)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantTenure {
				t.Fatalf("tenure = %q, want %q", got, tc.wantTenure)
			}
		})
	}
}

// TestRapidAuthorizeDirectionView generates arbitrary seat/tenure/machine combinations and checks the pure
// predicate against a direct restatement of its rules. Every successful authorization returns the view's current
// tenure; a missing seat, wrong session, ended direction, empty tenure or machine mismatch always fails closed.
// The fixed table above remains the retained regression example for each rejection class.
func TestRapidAuthorizeDirectionView(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		const directionID = "dir-property"
		hasTenure := rapid.Bool().Draw(rt, "has_tenure")
		tenure := ""
		if hasTenure {
			tenure = rapid.SampledFrom([]string{"tenure-a", "tenure-b", "tenure-uuid"}).Draw(rt, "tenure")
		}
		externalSeat := rapid.Bool().Draw(rt, "external_seat")
		seatID := ""
		if externalSeat {
			seatID = rapid.StringMatching(`agent-[0-9]{1,3}`).Draw(rt, "seat_id")
		}
		hasMachine := rapid.Bool().Draw(rt, "has_machine")
		machine := ""
		if hasMachine {
			machine = rapid.StringMatching(`mac-[0-9]{1,3}`).Draw(rt, "machine")
		}
		ended := rapid.Bool().Draw(rt, "ended")
		session := rapid.SampledFrom([]string{"", directionID, seatID, "session-other", "agent-9"}).Draw(rt, "call_session")
		callMachine := ""
		if hasMachine {
			callMachine = rapid.SampledFrom([]string{"", machine, "mac-9"}).Draw(rt, "call_machine")
		}

		view := modapi.WorkspaceDirection{
			ID:       modapi.WorkspaceDirectionID(directionID),
			TenureID: modapi.WorkspaceTenureID(tenure),
		}
		if hasMachine {
			view.MachineID = wireids.MachineID(machine)
		}
		if externalSeat {
			view.SessionID = modapi.WorkspaceSessionID(seatID)
		}
		if ended {
			view.EndedAt = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
		}
		call := modapi.ToolCall{Session: modapi.WorkspaceSessionID(session)}
		if callMachine != "" {
			call.Machine = wireids.MachineID(callMachine)
		}
		sameMachine := func(a, b string) bool { return a != "" && b != "" && a == b }

		// Oracle restating the documented seat/tenure predicate.
		wantUnauthorized := session == "" || ended || tenure == ""
		if !wantUnauthorized {
			if externalSeat {
				wantUnauthorized = session != seatID
			} else {
				wantUnauthorized = session != directionID
			}
		}
		if !wantUnauthorized && hasMachine {
			wantUnauthorized = callMachine == "" || !sameMachine(callMachine, machine)
		}

		got, err := AuthorizeDirectionView(view, call, sameMachine)
		if wantUnauthorized {
			if err != modapi.ErrWorkspaceLeadUnauthorized {
				rt.Fatalf("err = %v, want ErrWorkspaceLeadUnauthorized for view=%+v call=%+v", err, view, call)
			}
			if got != "" {
				rt.Fatalf("unauthorized call returned tenure %q", got)
			}
			return
		}
		if err != nil {
			rt.Fatalf("authorized call err = %v, view=%+v call=%+v", err, view, call)
		}
		if got != modapi.WorkspaceTenureID(tenure) {
			rt.Fatalf("tenure = %q, want authoritative %q", got, tenure)
		}
	})
}
