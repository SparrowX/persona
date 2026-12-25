package push

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
)

// LockTest is the persisted lock-test record and its wire shape; the JSON tags stay owned by internal/db.
type LockTest = db.LockTest

// LockTestPrincipal is the authenticated device identity the lock-test routes accept: only the matching device
// credential, never a pairing hash or another device.
type LockTestPrincipal = lockTestPrincipal

type lockTestPrincipal struct {
	ID       string
	PairHash string
}

// LockTestStore is the lock-test persistence the routes need. A nil interface means storage is unavailable.
type LockTestStore interface {
	LockTest(ctx context.Context, deviceID, testID string) (*LockTest, error)
	ReceiveLockTest(ctx context.Context, deviceID, testID string, shown *bool, at time.Time) (*LockTest, error)
	CreateLockTest(ctx context.Context, test LockTest) error
}

// LockTestDeps binds the lock-test HTTP API to the Hub root's store and dispatcher wake.
type LockTestDeps = lockTestDeps

type lockTestDeps struct {
	Principal func(*http.Request) LockTestPrincipal
	Store     LockTestStore
	// NewTestID returns a fresh "lt_"-prefixed test id.
	NewTestID func() string
	// Wake re-arms the lock-test dispatcher after a test is scheduled.
	Wake func()
}

type lockTestRequest struct {
	DelaySeconds      *int  `json:"delay_seconds"`
	NotificationShown *bool `json:"notification_shown"`
}

// RegisterLockTestRoutes mounts the schedule, lookup and receipt routes for device lock tests.
func RegisterLockTestRoutes(api *http.ServeMux, d LockTestDeps) {
	serve := func(w http.ResponseWriter, r *http.Request) { serveLockTest(w, r, d) }
	api.HandleFunc("POST /api/v1/devices/{id}/lock-tests", serve)
	api.HandleFunc("GET /api/v1/devices/{id}/lock-tests/{test_id}", serve)
	api.HandleFunc("POST /api/v1/devices/{id}/lock-tests/{test_id}/receipt", serve)
}

// ServeLockTest is the handler shared by the three lock-test patterns and the root's white-box seam.
func ServeLockTest(w http.ResponseWriter, r *http.Request, d LockTestDeps) {
	serveLockTest(w, r, d)
}

func serveLockTest(w http.ResponseWriter, r *http.Request, d LockTestDeps) {
	p := d.Principal(r)
	deviceID, testID := r.PathValue("id"), r.PathValue("test_id")
	// The device ID is the credential ID, never the untrusted client_hello device_id.
	if p.ID == "" || p.PairHash != "" || p.ID != deviceID {
		writeErr(w, http.StatusForbidden, errors.New("a matching device credential is required"))
		return
	}
	if d.Store == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("lock test storage is unavailable"))
		return
	}
	if r.Method == http.MethodGet {
		test, err := d.Store.LockTest(r.Context(), deviceID, testID)
		writeLockTest(w, test, err, http.StatusNotFound)
		return
	}
	var input lockTestRequest
	if err := decodeJSONBody(w, r, &input, 4096); err != nil && !errors.Is(err, io.EOF) {
		writeBodyErr(w, err, errors.New("invalid lock test request"))
		return
	}
	if testID != "" {
		test, err := d.Store.ReceiveLockTest(r.Context(), deviceID, testID, input.NotificationShown, time.Now())
		writeLockTest(w, test, err, http.StatusConflict)
		return
	}
	delay := 30
	if input.DelaySeconds != nil {
		delay = *input.DelaySeconds
	}
	if delay < 1 || delay > 3600 {
		writeErr(w, http.StatusBadRequest, errors.New("delay_seconds must be between 1 and 3600"))
		return
	}
	now := time.Now()
	test := LockTest{
		TestID:    d.NewTestID(),
		DeviceID:  deviceID,
		CreatedAt: now,
		DueAt:     now.Add(time.Duration(delay) * time.Second),
		Status:    "scheduled",
	}
	if err := d.Store.CreateLockTest(r.Context(), test); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	d.Wake()
	apierr.WriteJSON(w, test)
}

func writeLockTest(w http.ResponseWriter, test *LockTest, err error, missingStatus int) {
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
	} else if test == nil {
		writeErr(w, missingStatus, errors.New("lock test not found or not sent"))
	} else {
		apierr.WriteJSON(w, test)
	}
}
