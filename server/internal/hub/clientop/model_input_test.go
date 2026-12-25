package clientop

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type modelInputReceiptStore struct {
	state devicewire.ModelInputState
}

func (s *modelInputReceiptStore) MessageModelInput(_ context.Context, machine, session, id string) (devicewire.ModelInputState, error) {
	if machine == "m1" && session == "s1" && id == "abc10000-0000-4000-8000-000000000001" {
		return s.state, nil
	}
	return devicewire.ModelInputUnconfirmed, nil
}

func TestMessageOperationShowsModelInputSeparatelyFromTransport(t *testing.T) {
	store := &modelInputReceiptStore{}
	const id = "abc10000-0000-4000-8000-000000000001"
	ctx := context.Background()
	op := &db.ClientOp{ID: id, Kind: "message", State: "done", Target: devicewire.ClientOpTarget("/api/v1/sessions/m1/s1/messages", "")}
	for _, tc := range []struct {
		reported, want devicewire.ModelInputState
		notice         bool
	}{
		{"", devicewire.ModelInputUnconfirmed, true},
		{devicewire.ModelInputRead, devicewire.ModelInputRead, false},
		{devicewire.ModelInputCancelled, devicewire.ModelInputCancelled, false},
	} {
		store.state = tc.reported
		raw, err := json.Marshal(WithModelInput(ctx, store, op, i18n.Default))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			State      string
			ModelInput devicewire.ModelInputState `json:"model_input"`
			Notice     string                     `json:"model_input_notice"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.State != "done" || got.ModelInput != tc.want || (got.Notice != "") != tc.notice {
			t.Fatalf("operation after report %q = %s", tc.reported, raw)
		}
	}
}
