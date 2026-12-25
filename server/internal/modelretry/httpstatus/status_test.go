package httpstatus

import (
	"fmt"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

func TestStatusContext(t *testing.T) {
	for _, text := range []string{"/tmp/job-429/log", "runner.go:429", "127.0.0.1:429", "12:04:05.429", "s-429-dead", "lark:f1:429", "429.0", "429:12", "x429", "429x", "stream ID 429; INTERNAL_ERROR", "STREAM_ID=429", "Stream-Id: 429", "stream id : 429", `{"stream_id":429}`, `{"stream-id":"429"}`} {
		if Has(text, "429") {
			t.Errorf("spurious status in %q", text)
		}
	}
	for _, text := range []string{`{"code":429}`, `{"code":"429"}`, "status:429", "HTTP 429", "(code 429)", "API Error: 429", "status=429", "stream ID 429; HTTP 429", "HTTP 429 ... stream ID 403"} {
		if !Has(text, "429") {
			t.Errorf("missing status in %q", text)
		}
	}
}

func TestStreamAndStatus(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.OneOf(rapid.IntRange(0, 1<<31-1), rapid.IntRange(400, 599)).Draw(t, "id")
		label := rapid.SampledFrom([]string{"stream ID ", "STREAM_id=", "stream-id: ", "Stream\tId = ", `"streamID":`}).Draw(t, "label")
		stream := fmt.Sprintf("%s%d; ", label, id)
		code := strconv.Itoa(rapid.IntRange(400, 599).Draw(t, "status"))
		for _, text := range []string{stream + "status " + code, "HTTP " + code + "; " + stream} {
			count := 0
			for i, got := range Codes(text) {
				count++
				if got != code || text[i:i+3] != code {
					t.Fatalf("unexpected %s in %q", got, text)
				}
			}
			if count != 1 || ClientError(text) != (code[0] == '4' && code != "429") || ServerError(text) != (code[0] == '5') {
				t.Fatalf("misclassified %q", text)
			}
		}
	})
}
