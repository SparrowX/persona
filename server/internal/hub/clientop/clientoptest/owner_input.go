package clientoptest

import "testing"

// CheckOwnerInputMark checks that the hub asks the node to recover only what a person's own app sent, never what a
// script holding the hub's own token, an extension or another app sent, nor because the caller set the field. send
// posts body as a device ("" for the hub's token) or an extension and returns what the node got.
func CheckOwnerInputMark(t *testing.T, send func(device, extension, body string) map[string]any) {
	t.Helper()
	for _, tc := range []struct {
		name, device, extension, extra string
		want                           bool
	}{
		{name: "own device", device: "phone", want: true},
		{name: "hub token"},
		{name: "hub token with the field set", extra: `,"recover_owner_input":true`},
		{name: "extension", device: "extension:x", extension: "x"},
		{name: "handed on by another app", device: "phone", extra: `,"via":"siri"`},
	} {
		sent := send(tc.device, tc.extension, `{"text":"hello","client_msg_id":"`+tc.name+`"`+tc.extra+`}`)
		if got := sent["recover_owner_input"] == true; sent["client_msg_id"] != tc.name || got != tc.want {
			t.Errorf("%s: recoverable %v, want %v (last message %v)", tc.name, got, tc.want, sent["client_msg_id"])
		}
	}
}
