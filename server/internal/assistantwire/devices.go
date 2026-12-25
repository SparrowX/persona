package assistantwire

import "github.com/nwverse/persona/server/internal/devicewire"

// HubDeviceMethods are the device.call methods the hub answers itself, from what it holds (the rest are a node's own
// and go to that machine's node as they are). The manager that connects the computers (internal/devices) calls the
// nodes itself and sends the hub only these.
var HubDeviceMethods = map[string]bool{
	DeviceDevicesList:          true,
	DeviceInteractionsList:     true,
	DeviceSessionsList:         true,
	DeviceSessionGet:           true,
	DeviceSessionFollow:        true,
	DeviceSessionUnfollow:      true,
	DeviceSessionSendOnce:      true,
	DeviceAssistantAnswerAgain: true,
}

// TracksSessionWrite identifies session operations whose callers distinguish
// failures before a node call from a possibly delivered request.
func TracksSessionWrite(method string) bool {
	method = devicewire.SessionPolicyMethod(method)
	return devicewire.IsSessionStart(method) || method == DeviceSessionSend || method == DeviceSessionSendOnce ||
		method == DeviceAssistantAnswerAgain || method == DeviceAssistantResumeTurn || method == devicewire.MethodCloseTaskTerminal
}
