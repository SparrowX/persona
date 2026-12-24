package kb

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestReadPrivateLiveStaysOutOfEngineGet(t *testing.T) {
	e := kbdocTestEngine(t)
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	kbdocSeed(t, e, recID, now, "distributed consensus")

	liveJSON := []byte(`{
		"segments":[{"start":0,"end":5,"text":"distributed consensus"}],
		"explanations":[{"id":"exp_1","term":"Paxos","at":2,"clock":"10:00","explanation":"Consensus protocol."}],
		"private_asks":[{"id":"ask_1","question":"Is it leaderless?","mode":"direct","state":"answered","answer":"Basic Paxos has proposers and acceptors."}]
	}`)
	if err := os.WriteFile(e.Store.path(KindRecording, recID, liveFile), liveJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	// Engine.Get (used by kb_get / extensions) must NEVER expose private explanations or private asks.
	detail, err := e.Get(KindRecording, recID, 20000)
	if err != nil {
		t.Fatalf("Engine.Get: %v", err)
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatalf("marshal detail: %v", err)
	}
	if strings.Contains(string(raw), "Paxos") || strings.Contains(string(raw), "leaderless") ||
		strings.Contains(string(raw), `"explanations"`) || strings.Contains(string(raw), `"private_asks"`) {
		t.Fatalf("Engine.Get leaked private companion data: %s", raw)
	}

	// Store.ReadPrivateLive reads them for owner-authenticated detail views.
	exps, asks := e.Store.ReadPrivateLive(recID)
	if len(exps) == 0 || len(asks) == 0 {
		t.Fatalf("ReadPrivateLive returned empty: exp=%s asks=%s", exps, asks)
	}
}
