package extwire

import "encoding/json"

// ExtensionConfigDocument is an extension-specific settings JSON document. Its schema belongs to the extension, not
// to the host's generic migration seam.
type ExtensionConfigDocument json.RawMessage

func (d ExtensionConfigDocument) MarshalJSON() ([]byte, error) {
	return json.RawMessage(d).MarshalJSON()
}

func (d *ExtensionConfigDocument) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(d).UnmarshalJSON(data)
}

// ExtensionStateDocument is the raw JSON contents of one extension-owned data file. Its schema belongs to the
// extension, not to the host's generic migration seam.
type ExtensionStateDocument json.RawMessage

func (d ExtensionStateDocument) MarshalJSON() ([]byte, error) {
	return json.RawMessage(d).MarshalJSON()
}

func (d *ExtensionStateDocument) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(d).UnmarshalJSON(data)
}

// ExtensionDataSnapshot is a host-owned view of one installed extension for an explicit migration. State is the raw
// contents of a caller-named data file and is populated only when requested; Config is the saved extension settings.
type ExtensionDataSnapshot struct {
	StorageKey string
	Version    string
	Enabled    bool
	Config     ExtensionConfigDocument
	State      ExtensionStateDocument
}
