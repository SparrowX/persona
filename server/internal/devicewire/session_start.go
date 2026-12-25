package devicewire

import "github.com/nwverse/persona/server/internal/proto"

// MethodStartWorkSession uses the same creation and ownership handling as
// session.start, but requires the node to validate the selected start options.
const MethodStartWorkSession = "session.start.work"

// MethodStartBackendSession requires a Node that understands backend workspace use receipts.
const MethodStartBackendSession = "session.start.backend_workspace"

// MethodResumeSessionOnce starts an existing session without input under a
// separate resumable operation key. Older nodes refuse this method.
const MethodResumeSessionOnce = "start.resume"

func IsSessionStart(method string) bool {
	return method == "session.start" || method == MethodStartWorkSession || method == MethodStartBackendSession || method == MethodResumeSessionOnce
}

// SessionPolicyMethod applies the original transport's safeguards to a
// keyed resume or a send whose exact input is checked again by the node.
func SessionPolicyMethod(method string) string {
	switch method {
	case MethodResumeSessionOnce:
		return "session.start"
	case proto.MethodSessionSendUnseen:
		return "session.send"
	}
	return method
}
