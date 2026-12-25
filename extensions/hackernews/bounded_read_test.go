package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestFetchRejectsOversizedBody serves valid JSON larger than answerMost and
// requires the bounded read to reject it instead of buffering the whole body.
func TestFetchRejectsOversizedBody(t *testing.T) {
	big := `["` + strings.Repeat("a", int(answerMost)+1) + `"]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(big))
	}))
	t.Cleanup(srv.Close)

	site := newSite(srv.URL)
	_, err := site.fetch(context.Background(), "/topstories.json")
	if !errors.Is(err, errBadAnswer) {
		t.Fatalf("oversized valid JSON err = %v, want errBadAnswer", err)
	}
}

func TestFetchAcceptsSmallValidBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[1,2,3]`))
	}))
	t.Cleanup(srv.Close)

	site := newSite(srv.URL)
	body, err := site.fetch(context.Background(), "/topstories.json")
	if err != nil {
		t.Fatalf("small valid body failed: %v", err)
	}
	if string(body) != "[1,2,3]" {
		t.Fatalf("body = %q", body)
	}
}
