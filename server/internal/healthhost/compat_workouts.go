package healthhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
)

const compatWorkoutsSuffix = "/assistant/health/workouts"

// ClaimedWorkouts is the Manager-side workout receipt port for the claimed Health plugin. The schedule task and its
// ordering stay in the Assistant; these calls only read and commit the plugin's durable idempotency receipt.
type ClaimedWorkouts struct {
	transport CompatTransport
}

// NewClaimedWorkouts adapts the extension transport when the composition provides one. A nil transport fails every
// claimed write retryably instead of acknowledging a receipt that was not stored.
func NewClaimedWorkouts(source any) ClaimedWorkouts {
	transport, _ := source.(CompatTransport)
	return ClaimedWorkouts{transport: transport}
}

func (c ClaimedWorkouts) ClaimedWorkoutReceipt(ctx context.Context, workoutID string) (bool, error) {
	if c.transport == nil {
		return false, errors.New("claimed Health workout receipt transport is unavailable")
	}
	receiptSuffix := compatWorkoutsSuffix + "/" + url.PathEscape(workoutID)
	req, err := newCompatRequest(ctx, http.MethodGet, receiptSuffix, nil)
	if err != nil {
		return false, err
	}
	answer := httptest.NewRecorder()
	if err := dispatchCompat(c.transport, answer, req, receiptSuffix); err != nil {
		return false, err
	}
	// Older plugins expose only the commit route. A missing route is not a stored receipt; the commit below remains
	// idempotent, while every actual plugin storage/transport failure stays retryable.
	if answer.Code == http.StatusNotFound || answer.Code == http.StatusMethodNotAllowed {
		return false, nil
	}
	if answer.Code != http.StatusOK {
		return false, fmt.Errorf("health workout receipt lookup failed: status %d", answer.Code)
	}
	var body struct {
		Found bool `json:"found"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		return false, fmt.Errorf("health workout receipt lookup returned an invalid response: %w", err)
	}
	return body.Found, nil
}

// CommitClaimedWorkout stores the first report value after the Manager task is durable. duplicate is true when the
// plugin already had the same workout receipt.
func (c ClaimedWorkouts) CommitClaimedWorkout(ctx context.Context, report []byte, taskID string) (bool, error) {
	if taskID == "" {
		return false, errors.New("health workout task is missing")
	}
	if c.transport == nil {
		return false, errors.New("claimed Health workout receipt transport is unavailable")
	}
	req, err := newCompatRequest(ctx, http.MethodPost, compatWorkoutsSuffix, bytes.NewReader(report))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(compatWorkoutTaskHeader, taskID)
	answer := httptest.NewRecorder()
	if err := dispatchCompat(c.transport, answer, req, compatWorkoutsSuffix); err != nil {
		return false, err
	}
	if answer.Code != http.StatusOK {
		return false, fmt.Errorf("health workout receipt failed: status %d", answer.Code)
	}
	return answer.Header().Get(compatWorkoutDuplicateHeader) == "1", nil
}
