package extterminal

// FullEndMessage ends one browser-owned Full terminal view without changing
// any other view on the connection.
func FullEndMessage(id, why, code string, unsupported bool) map[string]any {
	msg := map[string]any{"type": "herdr_end", "id": id}
	if why != "" {
		msg["error"] = why
	}
	if code != "" {
		msg["code"] = code
	}
	if unsupported {
		msg["unsupported"] = true
	}
	return msg
}

// HerdrDataPush names the unexported legacy wire shape for hub callers.
type HerdrDataPush = herdrDataPush

type herdrDataPush struct {
	Data string `json:"data"`
	ID   string `json:"id"`
	Type string `json:"type"`
}
