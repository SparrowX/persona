package healthhost

import (
	"context"
	"io"
	"net/http"
	"testing"
)

type stubWorkoutTransport struct {
	status         int
	body           string
	responseHeader http.Header
	methods        []string
	paths          []string
	headers        []http.Header
	bodies         [][]byte
}

func (t *stubWorkoutTransport) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, _, path string, header http.Header) error {
	t.methods = append(t.methods, r.Method)
	t.paths = append(t.paths, path)
	t.headers = append(t.headers, header.Clone())
	var raw []byte
	if r.Body != nil {
		raw, _ = io.ReadAll(r.Body)
	}
	t.bodies = append(t.bodies, raw)
	for key, values := range t.responseHeader {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(t.status)
	_, _ = io.WriteString(w, t.body)
	return nil
}

func TestClaimedWorkoutReceiptRead(t *testing.T) {
	tr := &stubWorkoutTransport{status: http.StatusOK, body: `{"found":true}`}
	client := NewClaimedWorkouts(tr)
	found, err := client.ClaimedWorkoutReceipt(context.Background(), "dddddddd-dddd-4ddd-8ddd-dddddddddddd")
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if tr.methods[0] != http.MethodGet ||
		tr.paths[0] != compatInternalPrefix+compatWorkoutsSuffix+"/dddddddd-dddd-4ddd-8ddd-dddddddddddd" ||
		tr.headers[0].Get(compatMarkerHeader) != "1" {
		t.Fatalf("request: %s %s %v", tr.methods[0], tr.paths[0], tr.headers[0])
	}

	tr = &stubWorkoutTransport{status: http.StatusNotFound}
	found, err = NewClaimedWorkouts(tr).ClaimedWorkoutReceipt(context.Background(), "dddddddd-dddd-4ddd-8ddd-dddddddddddd")
	if err != nil || found {
		t.Fatalf("old plugin without read route: found=%v err=%v", found, err)
	}

	tr = &stubWorkoutTransport{status: http.StatusServiceUnavailable, body: `{"error":"unavailable"}`}
	if _, err := NewClaimedWorkouts(tr).ClaimedWorkoutReceipt(context.Background(), "dddddddd-dddd-4ddd-8ddd-dddddddddddd"); err == nil {
		t.Fatal("plugin storage failure must remain retryable")
	}
}

func TestClaimedWorkoutCommitReportsDuplicate(t *testing.T) {
	tr := &stubWorkoutTransport{status: http.StatusOK, body: `{"accepted":true}`,
		responseHeader: http.Header{compatWorkoutDuplicateHeader: {"1"}}}
	client := NewClaimedWorkouts(tr)
	duplicate, err := client.CommitClaimedWorkout(context.Background(), []byte(`{"id":"workout"}`), "workout-task")
	if err != nil || !duplicate {
		t.Fatalf("duplicate=%v err=%v", duplicate, err)
	}
	if tr.methods[0] != http.MethodPost || tr.paths[0] != compatInternalPrefix+compatWorkoutsSuffix ||
		tr.headers[0].Get(compatWorkoutTaskHeader) != "workout-task" || string(tr.bodies[0]) != `{"id":"workout"}` {
		t.Fatalf("request: %s %s %v %q", tr.methods[0], tr.paths[0], tr.headers[0], tr.bodies[0])
	}

	tr = &stubWorkoutTransport{status: http.StatusServiceUnavailable}
	if _, err := NewClaimedWorkouts(tr).CommitClaimedWorkout(context.Background(), []byte(`{}`), "workout-task"); err == nil {
		t.Fatal("failed receipt commit must not be acknowledged")
	}
}
