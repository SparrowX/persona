package light

import (
	"path/filepath"
)

// KiroBridgeArgs builds the argv for the embedded Kiro companion runtime. personadBin is the Persona Link install's
// program the companion is told to invoke for its MCP chats ("" to omit); a Persona Link install calls it persona-node,
// which a lookup for personad does not find (#14582, #35857).
func KiroBridgeArgs(dir, socket, kiroBin, instance, personadBin string) []string {
	args := []string{filepath.Join(dir, "kiro", "companion.mjs"),
		"--socket", socket, "--kiro-bin", kiroBin, "--parent-stdin"}
	if instance != "" {
		args = append(args, "--instance", instance)
	}
	if personadBin != "" {
		args = append(args, "--personad-bin", personadBin)
	}
	return args
}

// OpencodeBridgeArgs builds the argv for the embedded OpenCode companion runtime.
func OpencodeBridgeArgs(dir, socket, opencodeBin, instance, personadBin string) []string {
	args := []string{filepath.Join(dir, "opencode", "companion.mjs"),
		"--socket", socket, "--bin", opencodeBin, "--personad-bin", personadBin, "--no-update", "--parent-stdin"}
	if instance != "" {
		args = append(args, "--instance", instance)
	}
	return args
}
