package assistant

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistantskills"
)

// InstructionsDigest is a digest of the complete instructions the agent reads in dir at start: the bounded
// CLAUDE.md / AGENTS.md entry, generated native-rule parts and managed settings guide availability.
func InstructionsDigest(dir string) string {
	if dir == "" {
		return ""
	}
	h := sha256.New()
	found := false
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			found = true
		}
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(b))
		h.Write(b)
	}
	remainder, err := AssistantInstructionRemainder(dir, false)
	if err != nil {
		fmt.Fprintf(h, "remainder error\x00%s\x00", err)
	} else {
		fmt.Fprintf(h, "remainder\x00%d\x00", len(remainder))
		h.Write([]byte(remainder))
	}
	if !found {
		return ""
	}
	if assistantskills.SettingsSkillReady(dir) {
		h.Write([]byte("persona-settings\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// InstructionsStale reports whether the instructions in the working directory changed since the process started
// (the hub wrote a new CLAUDE.md, e.g. after an upgrade with new prompts, #3235), or the no-ask rules it started
// with did (a granted skill came, changed or went, #16265): it has to resume in a fresh process to read them.
// Claude only: Codex's app-server is left as it is.
func InstructionsStale(agent, cwd, instructions, noAskSkills, noAsk string) bool {
	return agent == "claude" && cwd != "" &&
		(InstructionsDigest(cwd) != instructions ||
			noAskSkills != "" && assistantskills.NoAskKey(noAskSkills) != noAsk)
}
