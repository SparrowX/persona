package agentdelivery

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInitialBindMatches(t *testing.T) {
	asked := time.Date(2026, 12, 25, 1, 2, 3, 0, time.UTC)
	row := &db.TodoDecisionRow{ID: "dec_1", AskID: "todo:decision@1", TodoID: "todo", Choice: "A"}
	base := decisionAnswerReceipt{Delivery: Verifying, Choice: "A", Answer: "A", RelayText: "relay", Observed: row, DecisionAskedAt: asked}
	withRow := func(r decisionAnswerReceipt, id, askID string) *decisionAnswerReceipt {
		obs := *r.Observed
		obs.ID, obs.AskID = id, askID
		r.Observed = &obs
		return &r
	}
	cases := []struct {
		name string
		cur  *decisionAnswerReceipt
		next *decisionAnswerReceipt
		want bool
	}{
		{"nil current receipt", nil, &base, true},
		{"matching unbound verifying receipt", &base, &base, true},
		{"bound probe id", func() *decisionAnswerReceipt { r := base; r.ProbeID = "msg-1"; return &r }(), &base, false},
		{"pending delivery", func() *decisionAnswerReceipt { r := base; r.Delivery = "pending"; return &r }(), &base, false},
		{"sent delivery", func() *decisionAnswerReceipt { r := base; r.Delivery = "sent"; return &r }(), &base, false},
		{"handback pending", func() *decisionAnswerReceipt {
			r := base
			r.ProbePhase, r.HandbackReason = proto.SessionDeliveryRejected, proto.CodeAgentStopped
			return &r
		}(), &base, false},
		{"missing observed", func() *decisionAnswerReceipt { r := base; r.Observed = nil; return &r }(), &base, false},
		{"missing next observed", &base, func() *decisionAnswerReceipt { r := base; r.Observed = nil; return &r }(), false},
		{"empty observed id", withRow(base, "", row.AskID), &base, false},
		{"empty observed ask id", withRow(base, row.ID, ""), &base, false},
		{"observed id mismatch", &base, withRow(base, "dec_2", row.AskID), false},
		{"observed ask id mismatch", &base, withRow(base, row.ID, "todo:decision@2"), false},
		{"choice mismatch", &base, func() *decisionAnswerReceipt { r := base; r.Choice = "B"; return &r }(), false},
		{"answer mismatch", &base, func() *decisionAnswerReceipt { r := base; r.Answer = "B"; return &r }(), false},
		{"relay text mismatch", &base, func() *decisionAnswerReceipt { r := base; r.RelayText = "other"; return &r }(), false},
		{"asked at mismatch", &base, func() *decisionAnswerReceipt { r := base; r.DecisionAskedAt = asked.Add(time.Second); return &r }(), false},
		{"next delivery not verifying", &base, func() *decisionAnswerReceipt { r := base; r.Delivery = "pending"; return &r }(), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cur.InitialBindMatches(tc.next); got != tc.want {
				t.Fatalf("InitialBindMatches() = %v, want %v", got, tc.want)
			}
		})
	}
}
