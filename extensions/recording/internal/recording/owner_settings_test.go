package recordingext

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
)

// The owner's zone, name, language and evening come from the host, and what it said last stays while it says nothing.
func TestOwnerSettingsFollowTheHost(t *testing.T) {
	var snap sessionport.PolicySnapshot
	var err error
	app := &runtimeApp{policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) { return snap, err }}
	if app.zoneOr() != time.UTC {
		t.Errorf("before the host said: %v", app.zoneOr())
	}
	snap.Owner.Zone, snap.Owner.Name, snap.Owner.Language, snap.Owner.Evening = "Asia/Tokyo", "Ada", "en", "20:15"
	app.readOwner(t.Context())
	check := func(when, zone, name, evening string) {
		t.Helper()
		if o := app.owner.get(); app.zoneOr().String() != zone || o.Name != name || o.Language != "en" || o.Evening != evening {
			t.Errorf("%s: %v %+v", when, app.zoneOr(), o)
		}
	}
	check("said", "Asia/Tokyo", "Ada", "20:15")
	err = errors.New("the host is away")
	app.readOwner(t.Context())
	check("away", "Asia/Tokyo", "Ada", "20:15")
	snap, err = sessionport.PolicySnapshot{}, nil // an older host, or the knowledge base is not open yet
	app.readOwner(t.Context())
	check("silent", "Asia/Tokyo", "Ada", "20:15")
	snap.Owner.Zone, snap.Owner.Name = "Europe/Paris", "Ada L."
	app.readOwner(t.Context())
	check("moved", "Europe/Paris", "Ada L.", "20:15")
	snap.Owner.Zone = "Nowhere/Atall"
	app.readOwner(t.Context())
	check("a zone nobody knows", "Europe/Paris", "Ada L.", "20:15")
}
