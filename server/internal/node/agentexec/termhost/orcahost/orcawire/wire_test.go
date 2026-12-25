package orcawire_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
)

func TestCapOfferClosedSetAndJSON(t *testing.T) {
	if !orcawire.CapOfferInherit.Valid() || !orcawire.CapNotOffered.Valid() {
		t.Fatal("defined CapOffer values must be valid")
	}
	if orcawire.CapOffer(2).Valid() {
		t.Fatal("undefined CapOffer value must be invalid")
	}
	if orcawire.CapOfferInherit.String() != "inherit" || orcawire.CapNotOffered.String() != "not_offered" {
		t.Fatalf("unexpected names: %q, %q", orcawire.CapOfferInherit, orcawire.CapNotOffered)
	}

	if raw, err := json.Marshal(orcawire.CapOfferInherit); err != nil || string(raw) != "null" {
		t.Fatalf("marshal inherit = %s, %v", raw, err)
	}
	if raw, err := json.Marshal(orcawire.CapNotOffered); err != nil || string(raw) != "false" {
		t.Fatalf("marshal not offered = %s, %v", raw, err)
	}
	if _, err := json.Marshal(orcawire.CapOffer(99)); err == nil {
		t.Fatal("marshal invalid CapOffer should fail")
	}

	// Reused struct: explicit null clears CapNotOffered back to CapOfferInherit, while an absent key leaves it as is.
	caps := orcawire.SessionCaps{
		Model:        orcawire.CapNotOffered,
		Modes:        orcawire.CapNotOffered,
		QueueEdit:    orcawire.CapNotOffered,
		QueueSendNow: orcawire.CapNotOffered,
	}
	if err := json.Unmarshal([]byte(`{"model": null, "queue_edit": false, "rewind": true}`), &caps); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if caps.Model != orcawire.CapOfferInherit || caps.Modes != orcawire.CapNotOffered ||
		caps.QueueEdit != orcawire.CapNotOffered || caps.QueueSendNow != orcawire.CapNotOffered || !caps.Rewind {
		t.Fatalf("reused caps = %+v", caps)
	}

	for _, bad := range []string{`true`, `"false"`, `0`, `{}`} {
		var got orcawire.CapOffer
		if err := json.Unmarshal([]byte(bad), &got); err == nil {
			t.Errorf("unmarshal %s succeeded (%v), want error", bad, got)
		}
	}
}
