package healthstatus

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/update"
)

// fakeHub works its feature list out as the Hub does: from a default manager it reads from a database that may hang or
// fail, taking the built-in one when it cannot.
type fakeHub struct {
	hang  chan struct{} // reads wait for it; nil: they do not
	err   error
	owner string
	reads int
}

func (h *fakeHub) defaultOwner(ctx context.Context) (string, error) {
	h.reads++
	if h.hang != nil {
		select {
		case <-h.hang:
		case <-ctx.Done():
			return "built-in", ctx.Err()
		}
	}
	if h.err != nil {
		return "built-in", h.err
	}
	return h.owner, nil
}

func (h *fakeHub) features() []string {
	owner, _ := h.defaultOwner(context.Background())
	return []string{"of " + owner}
}

func TestFeatureListIsTheLastGoodOneAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l FeatureList
		h := &fakeHub{hang: make(chan struct{}), owner: "mine"}
		want := func(what string, most time.Duration, list ...string) {
			t.Helper()
			began := time.Now()
			if got := l.Soon(h.defaultOwner, h.features)(t.Context()); !slices.Equal(got, list) || time.Since(began) > most {
				t.Errorf("%s: %v after %s, want %v within %s", what, got, time.Since(began), list, most)
			}
		}
		for range 3 {
			want("hangs from the start", firstWait)
		}
		if synctest.Wait(); h.reads != 1 {
			t.Errorf("%d reads at once", h.reads)
		}
		close(h.hang)
		synctest.Wait()
		want("answers", 0, "of mine")
		h.hang = make(chan struct{})
		for range 60 { // a minute: the reads give up one after another meanwhile
			want("hangs", featureWait, "of mine")
			<-time.After(time.Second)
		}
		close(h.hang)
		synctest.Wait()
		h.err = errors.New("connection refused")
		want("stopped", 0, "of mine")
		h.err, h.owner = nil, "another"
		want("back, with another default manager", 0, "of another")
	})
}

// A list that changed hands while it was worked out may be of either manager.
func TestFeatureListOfTwoManagersIsNotKept(t *testing.T) {
	var l FeatureList
	h := &fakeHub{owner: "mine"}
	if got := l.Soon(h.defaultOwner, func() []string { h.owner = "another"; return h.features() })(t.Context()); got != nil {
		t.Errorf("kept %v", got)
	}
}

// Neither a credential nor a manager that cannot be asked holds up the answer, and features that are not known are left
// out: a client reads a missing flag as off.
func TestHealthAnswersWithinASecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hung := func(ctx context.Context, _ string) (Principal, bool) { <-ctx.Done(); return Principal{}, false }
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		req.Header.Set("Authorization", "Bearer token")
		var l FeatureList
		h := &fakeHub{hang: make(chan struct{})}
		meta := NewMetadata("hub", "Hub", "hub", 0, "", "", "test", l.Soon(h.defaultOwner, h.features), update.Build{}, true)
		for _, public := range []bool{false, true} {
			rec, began := httptest.NewRecorder(), time.Now()
			Write(rec, req, public, meta, hung, nil, &testCaller{t: t})
			if took := time.Since(began); rec.Code != http.StatusOK || took >= 900*time.Millisecond || strings.Contains(rec.Body.String(), `"features"`) {
				t.Errorf("public=%v: %d after %s: %s", public, rec.Code, took, rec.Body)
			}
		}
		if synctest.Wait(); h.reads != 1 {
			t.Errorf("%d reads of the default manager, want one for the answer that carries features", h.reads)
		}
		close(h.hang)
	})
}
