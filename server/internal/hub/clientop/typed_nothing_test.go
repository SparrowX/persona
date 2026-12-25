package clientop

import (
	"net/http"
	"testing"
)

func TestMessageReceiptReopensOnlyWhatTypedNothing(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   bool
	}{
		{http.StatusOK, `{}`, false},
		{http.StatusAccepted, `{"delivered":"later"}`, false},
		{http.StatusConflict, `{"code":"runtime_error","error":"x"}`, true},
		{http.StatusConflict, `{"code":"input_draft","delivered":"none"}`, true},
		{http.StatusServiceUnavailable, `{"code":"node_unreachable"}`, true},
		{http.StatusBadGateway, `{"code":"timeout","delivered":"unknown"}`, false},
		{http.StatusConflict, `{"delivered":"yes"}`, false},
	} {
		if got := MessageTypedNothing(tc.status, []byte(tc.body)); got != tc.want {
			t.Errorf("typed nothing(%d, %s) = %v, want %v", tc.status, tc.body, got, tc.want)
		}
	}
}
