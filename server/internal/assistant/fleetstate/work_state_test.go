package fleetstate

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestWorkStateRule(t *testing.T) {
	done := &proto.WorkState{Phase: proto.WorkDone}
	wake := time.Now()
	ext := &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Wait: "部署", WakeAt: wake}
	unwoken := &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Wait: "部署"}
	background := &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Line: "后台 1 个任务在跑"}
	user := &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser}
	for _, c := range []struct {
		state string
		w     *proto.WorkState
		want  string
	}{
		{proto.StateUnread, done, proto.StateIdle}, {proto.StateUnread, ext, proto.StateIdle},
		{proto.StateUnread, user, proto.StateUnread}, {proto.StateUnread, unwoken, proto.StateUnread},
		{proto.StateUnread, background, proto.StateIdle}, {proto.StateUnread, nil, proto.StateUnread},
		{proto.StateNeedsYou, done, proto.StateNeedsYou}, {proto.StateWorking, done, proto.StateWorking},
	} {
		if got := WorkState(c.state, c.w); got != c.want {
			t.Errorf("WorkState(%s, %+v) = %s, want %s", c.state, c.w, got, c.want)
		}
	}
}

// The work a turn did stays done when the turns after it ended with nothing to say; an answer, a turn whose words are not
// known and work that was not done end it.
func TestWorkStands(t *testing.T) {
	said := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	row := func(quiet bool, saidAt time.Time) *proto.Session {
		s := &proto.Session{Status: proto.StatusDone, UpdatedAt: said.Add(time.Hour)}
		s.SetQuietEnd(quiet, saidAt)
		return s
	}
	work := func(phase proto.WorkPhase, at time.Time) *proto.WorkState {
		return &proto.WorkState{Phase: phase, TurnAt: at}
	}
	for name, c := range map[string]struct {
		sess *proto.Session
		work *proto.WorkState
		want bool
	}{
		"quiet turns since":            {row(true, said), work(proto.WorkDone, said.Add(time.Second)), true},
		"an answer since":              {row(false, time.Time{}), work(proto.WorkDone, said.Add(time.Second)), false},
		"done before what it said":     {row(true, said), work(proto.WorkDone, said.Add(-time.Hour)), false},
		"what it said is not known":    {row(true, time.Time{}), work(proto.WorkDone, said.Add(time.Second)), false},
		"it was waiting for something": {row(true, said), work(proto.WorkBlocked, said.Add(time.Second)), false},
	} {
		if got := WorkStands(c.sess, c.work); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
