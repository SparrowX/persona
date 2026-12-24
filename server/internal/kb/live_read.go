package kb

// The read path of live.go: Core, with or without the recording module (docs/plans/plan-kb-recording-port.md,
// section 1; docs/architecture/core-and-modules.md "Recording").

import (
	"bytes"
	"encoding/json"
	"os"
)

const liveFile = "live.json"

// jsonNull: a field absent or null.
func jsonNull(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) == 0 || string(raw) == "null"
}

// ReadPrivateLive reads the owner-private real-time explanations and private Q&A history stored inside a recording's
// live.json. Callers must only expose these fields on owner-authenticated detail views, never to extensions or kb_get.
func (s *Store) ReadPrivateLive(id string) (explanations, privateAsks json.RawMessage) {
	recID, ok := RecordingID(id)
	if !ok {
		return nil, nil
	}
	raw, err := os.ReadFile(s.path(KindRecording, recID, liveFile))
	if err != nil || len(raw) == 0 {
		return nil, nil
	}
	var doc struct {
		Explanations []json.RawMessage `json:"explanations"`
		PrivateAsks  []json.RawMessage `json:"private_asks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil
	}
	if len(doc.Explanations) > 0 {
		if b, err := json.Marshal(doc.Explanations); err == nil {
			explanations = b
		}
	}
	if len(doc.PrivateAsks) > 0 {
		if b, err := json.Marshal(doc.PrivateAsks); err == nil {
			privateAsks = b
		}
	}
	return explanations, privateAsks
}
