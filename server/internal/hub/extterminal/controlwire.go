package extterminal

// ControlMessage reports the state of a browser-controlled terminal.
func ControlMessage(machineID, sessionID, state string, cols, rows int, withSize bool, why string) map[string]any {
	msg := map[string]any{"type": "terminal_control", "machine_id": machineID, "session_id": sessionID, "state": state}
	if withSize {
		msg["cols"], msg["rows"] = cols, rows
	}
	if why != "" {
		msg["error"] = why
	}
	return msg
}

// PlainMessage tells an app that a terminal is read by screen instead of
// streamed while another view drives its size.
func PlainMessage(machineID, sessionID string) map[string]any {
	return map[string]any{"type": "terminal", "machine_id": machineID, "session_id": sessionID,
		"error": "unsupported: the terminal is read by screen while an app drives it at its size", "unsupported": true}
}
