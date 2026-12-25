package nodekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPreStartContextError(t *testing.T) {
	if err := PreStartContextError(context.Background(), time.Now()); err != nil {
		t.Fatalf("live ctx = %v, want nil", err)
	}
	if err := PreStartContextError(nil, time.Now()); err != nil {
		t.Fatalf("nil ctx = %v, want nil", err)
	}

	past, cancel := context.WithDeadline(i18n.With(context.Background(), i18n.En), time.Now().Add(-time.Second))
	defer cancel()
	err := PreStartContextError(past, time.Now().Add(-1500*time.Millisecond))
	var re *rpc.Error
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &re) {
		t.Fatalf("deadline err = %#v, want DeadlineExceeded + *rpc.Error", err)
	}
	if re.Code != devicewire.CodeDeadline {
		t.Fatalf("code = %q, want %q", re.Code, devicewire.CodeDeadline)
	}
	if !strings.Contains(re.Message, "Launch preparation did not finish") {
		t.Fatalf("message = %q", re.Message)
	}
	var data map[string]any
	if uerr := json.Unmarshal(re.Data, &data); uerr != nil {
		t.Fatalf("unmarshal data: %v", uerr)
	}
	if data["delivered"] != "none" || data["retryable"] != true || data["stage"] != "preparation_timeout" {
		t.Fatalf("data = %v, want delivered=none retryable=true stage=preparation_timeout", data)
	}

	canceled, stop := context.WithCancel(context.Background())
	stop()
	err = PreStartContextError(canceled, time.Now())
	re = nil
	if !errors.Is(err, context.Canceled) || !errors.As(err, &re) {
		t.Fatalf("canceled err = %#v, want Canceled + *rpc.Error", err)
	}
	if re.Code != devicewire.CodeDeadline {
		t.Fatalf("canceled code = %q, want %q", re.Code, devicewire.CodeDeadline)
	}
	data = nil
	if uerr := json.Unmarshal(re.Data, &data); uerr != nil {
		t.Fatalf("unmarshal canceled data: %v", uerr)
	}
	if data["delivered"] != "none" || data["retryable"] != false {
		t.Fatalf("canceled data = %v, want delivered=none retryable=false", data)
	}
	if _, hasStage := data["stage"]; hasStage {
		t.Fatalf("canceled data unexpectedly carries stage: %v", data)
	}
}

// A preparation met before the manager's list arrived reads as its cause, delivered nothing and may go again.
func TestPreparationFailedNotReadyIsRetryable(t *testing.T) {
	cause := errors.New("no such launcher")
	err := PreparationFailed(fmt.Errorf("probe: %w", NotReady(cause)))
	var refused *rpc.Error
	if !errors.As(err, &refused) || refused.Code != "" || err.Error() != "probe: no such launcher" || !errors.Is(err, cause) {
		t.Fatalf("refusal = %#v", err)
	}
	if got := string(refused.Data); got != `{"delivered":"none","retryable":true,"stage":"launchers_pending"}` {
		t.Fatalf("data = %s", got)
	}
	if err := PreparationFailed(cause); err != cause {
		t.Fatalf("a lasting failure changed: %v", err)
	}
}
