package extterminal

import (
	"encoding/json"
	"testing"
)

func TestHerdrDataPushMatchesMap(t *testing.T) {
	for _, c := range []struct{ id, data string }{
		{"v1", "aGVsbG8="},
		{"", ""},
		{`v"<&>` + "\u2028", "not base64 <script>"},
	} {
		want, err := json.Marshal(map[string]any{"type": "herdr_data", "id": c.id, "data": c.data})
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(HerdrDataPush{Data: c.data, ID: c.id, Type: "herdr_data"})
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
}
