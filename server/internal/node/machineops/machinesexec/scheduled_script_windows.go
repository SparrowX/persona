//go:build windows

package machinesexec

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RunScheduledScript refuses scheduled POSIX shell scripts on Windows nodes.
func RunScheduledScript(context.Context, json.RawMessage, string) (proto.ScheduledScriptResult, error) {
	return proto.ScheduledScriptResult{}, &rpc.Error{Code: "unsupported", Message: "scheduled scripts require a POSIX node"}
}
