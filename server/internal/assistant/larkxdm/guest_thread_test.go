package larkxdm

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type guardedRoute struct {
	snapshots []GuestThreadSnapshot
	commits   []GuestThreadSnapshot
	commitOK  bool
}

func (r *guardedRoute) inspect(_, _ string) GuestThreadSnapshot {
	return r.snapshots[len(r.snapshots)-1]
}

func (r *guardedRoute) commit(snapshot GuestThreadSnapshot, _, _ string) bool {
	r.commits = append(r.commits, snapshot)
	return r.commitOK
}

func activeOwner(key, session string, now time.Time) channelroute.GuestOccupant {
	return channelroute.NewGuestOccupant(
		key, assistantwire.ChannelTopicID("topic_"+session), 1, session, "mac", now, true, true,
	)
}

func snapshot(owners ...channelroute.GuestOccupant) GuestThreadSnapshot {
	return channelroute.NewGuestThreadSnapshot(true, "v2:direct:oc", 1, owners)
}

func TestBindGuardedThreadRefusesForeignLiveOwnerWithoutCommit(t *testing.T) {
	_, h, _ := newTestService("auto")
	route := &guardedRoute{commitOK: true}
	route.snapshots = []GuestThreadSnapshot{snapshot(activeOwner("v2:direct:oc", "sess_other", time.Now()))}
	if got := BindGuardedThread(context.Background(), h, route.inspect, route.commit, "oc", "om", "mac", "sess_self"); got {
		t.Fatal("foreign live owner must refuse")
	}
	if len(route.commits) != 0 {
		t.Fatalf("a refused bind must not commit: %+v", route.commits)
	}
	if len(h.reusableChecks) != 1 || h.reusableChecks[0] != "mac/sess_other" {
		t.Fatalf("reusable checks = %+v", h.reusableChecks)
	}
}

func TestBindGuardedThreadAllowsSelfAndStaleButProtectsUnknown(t *testing.T) {
	cases := []struct {
		name   string
		owner  channelroute.GuestOccupant
		reuse  bool
		wantOK bool
	}{
		{"same session", activeOwner("k", "sess_self", time.Now()), true, true},
		{"confirmed missing foreign", activeOwner("k", "sess_old", time.Now()), false, true},
		{"expired foreign", func() channelroute.GuestOccupant {
			return channelroute.NewGuestOccupant(
				"k", assistantwire.ChannelTopicID("topic_sess_old"), 1, "sess_old", "mac",
				time.Now().Add(-40*24*time.Hour), true, false,
			)
		}(), true, true},
		{"lookup error keeps reusable and refuses", activeOwner("k", "sess_old", time.Now()), true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, h, _ := newTestService("auto")
			h.sessionReusable = func(context.Context, string, string) bool { return tc.reuse }
			route := &guardedRoute{commitOK: true}
			route.snapshots = []GuestThreadSnapshot{snapshot(tc.owner)}
			got := BindGuardedThread(context.Background(), h, route.inspect, route.commit, "oc", "om", "mac", "sess_self")
			if got != tc.wantOK {
				t.Fatalf("got %v, want %v", got, tc.wantOK)
			}
			if tc.wantOK && len(route.commits) != 1 {
				t.Fatalf("expected one commit, got %d", len(route.commits))
			}
			if !tc.wantOK && len(route.commits) != 0 {
				t.Fatalf("refusal must not commit, got %d", len(route.commits))
			}
		})
	}
}

func TestBindGuardedThreadRejectsUnloadedOrEmptyRoute(t *testing.T) {
	_, h, _ := newTestService("auto")
	for _, snap := range []GuestThreadSnapshot{
		channelroute.NewGuestThreadSnapshot(false, "k", 0, nil),
		channelroute.NewGuestThreadSnapshot(true, "", 0, nil),
	} {
		route := &guardedRoute{commitOK: true}
		route.snapshots = []GuestThreadSnapshot{snap}
		if BindGuardedThread(context.Background(), h, route.inspect, route.commit, "oc", "om", "mac", "s") {
			t.Fatalf("snapshot %+v must not bind", snap)
		}
		if len(route.commits) != 0 {
			t.Fatal("no commit expected")
		}
	}
}

func TestBindGuardedThreadCommitFailureIsReported(t *testing.T) {
	_, h, _ := newTestService("auto")
	route := &guardedRoute{commitOK: false}
	route.snapshots = []GuestThreadSnapshot{snapshot()}
	if BindGuardedThread(context.Background(), h, route.inspect, route.commit, "oc", "om", "mac", "s") {
		t.Fatal("a failed commit must report false")
	}
}
