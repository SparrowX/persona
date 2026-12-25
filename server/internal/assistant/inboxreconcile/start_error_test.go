package inboxreconcile_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Only a refusal that proves nothing began is definite; whatever may have reached the node is not.
func TestDefiniteStartError(t *testing.T) {
	refused := errors.New("no computer runs the Inbox agent")
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"none", nil, false},
		{"one the caller names", refused, true},
		{"no machine code", &rpc.Error{Code: proto.CodeNoMachine}, true},
		{"machine pending", &rpc.Error{Code: proto.CodeMachinePending}, true},
		{"claude missing", &rpc.Error{Code: proto.CodeClaudeMissing}, true},
		{"launcher missing", &rpc.Error{Code: proto.CodeLauncherMissing}, true},
		{"launcher incompatible code", &rpc.Error{Code: proto.CodeLauncherIncompatible}, true},
		{"node outdated", &rpc.Error{Code: proto.CodeNodeOutdated}, true},
		{"deadline", context.DeadlineExceeded, false},
		{"dropped", rpc.ErrDropped, false},
		{"closed", rpc.ErrClosed, false},
		{"offline", apierr.ErrOffline, false},
		{"timeout code", &rpc.Error{Code: "timeout"}, false},
		{"unreachable code", &rpc.Error{Code: "node_unreachable"}, false},
		{"plain error", errors.New("upstream 502 bad gateway"), false},
		{"empty code", &rpc.Error{Message: "boom"}, false},
	} {
		if got := inboxreconcile.DefiniteStartError(c.err, nil, refused); got != c.want {
			t.Errorf("%s: definite = %v, want %v", c.name, got, c.want)
		}
	}
}
