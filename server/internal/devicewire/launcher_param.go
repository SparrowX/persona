package devicewire

import "github.com/nwverse/persona/server/internal/proto"

// LauncherParam is the field of a node method's params that names the launcher it runs or probes, "launcher" or "name";
// "" for every other method. The node fetches that provider's secrets first, and the manager holds these methods until
// the node has its launcher catalog.
func LauncherParam(method string) string {
	switch method {
	case "session.start", MethodStartWorkSession, "assistant.send", "assistant.warm", "session.send", proto.MethodSessionSendUnseen:
		return "launcher"
	case "session.start.options", "launchers.check", "claude.auth_status", "launchers.models", "launchers.http", "launchers.probe", "launchers.model.check":
		return "name"
	}
	return ""
}
