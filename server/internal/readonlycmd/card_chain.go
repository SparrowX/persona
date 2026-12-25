package readonlycmd

import (
	"encoding/json"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/shellread"
)

// SafeCardWithNodeReadProof extends the remote card parse with the executing
// node's whole-command read proof.
//
// SafeCardWithExternal is deliberately filesystem-free: it cannot propagate a
// literal `cd` chain and therefore rejects every `cd` segment. When the node has
// already proved the exact command on its own filesystem (including symlink
// resolution and cd landings), the Hub may additionally run a purely lexical
// chain parse here. The Hub still parses every segment and independently rejects
// shell effects, non-literal cd forms, control-flow shapes and command
// substitutions; the node proof only supplies the physical containment the
// remote scope cannot observe. Without a node proof the strict card answer is
// returned unchanged, so older nodes and forged claims stay fail-closed.
//
// cardCwd is the card/display root; execCwd is the real directory the shell runs
// in (which can drift into a subdirectory). When execCwd is absent or does not
// resolve lexically inside cardCwd, the chain starts at cardCwd, preserving the
// strict old-node behavior.
func SafeCardWithNodeReadProof(raw json.RawMessage, cardCwd, execCwd string, loopVerified bool, external ExternalClassifier, nodeReadProven bool) bool {
	if SafeCardWithExternal(raw, cardCwd, loopVerified, external) {
		return true
	}
	if !nodeReadProven {
		return false
	}
	return scope{rootHint: cardCwd}.evaluateCardChain(raw, cardCwd, execCwd, loopVerified, external).Allowed
}

// cardChainStart chooses the lexical directory the cd chain begins from. The
// card root stays the containment boundary. A missing, relative or out-of-root
// execCwd falls back to the card root so an old node or a malformed claim never
// broadens the chain base.
func cardChainStart(root, execCwd string) string {
	start := filepath.Clean(execCwd)
	if execCwd == "" || !filepath.IsAbs(start) || !within(start, root) {
		return root
	}
	return start
}

// evaluateCardChain is the lexical, non-filesystem cd-chain evaluation used on
// the Hub. It mirrors the structural guards of the node-local evaluateCDChain
// but resolves every cd landing lexically from execCwd; the card root remains
// the containment boundary. Physical symlink and existence checks are the
// node proof's responsibility.
func (policy scope) evaluateCardChain(raw json.RawMessage, cardCwd, execCwd string, loopVerified bool, external ExternalClassifier) Verdict {
	value, ok := shellread.InputCommand(raw, false)
	var line string
	syntax := Verdict{Code: "deny_shell_syntax", Subject: "Bash"}
	if !ok || json.Unmarshal(value, &line) != nil {
		return syntax
	}
	if shellread.PersonadJSONRPCBypass(line) {
		return Verdict{Code: "deny_command_unproven", Subject: "personad"}
	}
	// Only a single sequential list of literal segments is provable. Pipes,
	// background, subshells, negation and conditional skip shapes stay denied.
	if !shellread.SequentialChain(line) {
		return Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	groups, ok := shellread.SequentialChainGroups(line)
	if !ok {
		return Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	if cdFollowedByStatement(groups) {
		return Verdict{Code: "deny_cd_chain", Subject: "cd"}
	}
	segments, ok := shellread.CheckedPipelineWithOptions(line, stdinStage, func(string) bool { return loopVerified }, nil, false)
	if !ok {
		return syntax
	}
	root := filepath.Clean(cardCwd)
	start := cardChainStart(root, execCwd)
	physCwd := start
	logicCwd := start
	for _, w := range segments {
		if w[0] == "cd" {
			// cd is a shell builtin: always validate its literal landing. An
			// external classifier may only deny it; it never owns the directory
			// propagation, mirroring the node-local evaluateCDChain.
			if external != nil {
				if handled, allowed := external(w[0], w[1:], physCwd); handled && !allowed {
					return Verdict{Code: "deny_gate_not_readonly", Subject: w[0]}
				}
			}
			dir, _, ok := parseLiteralCD(w[1:])
			if !ok {
				return Verdict{Code: "deny_cd_chain", Subject: "cd"}
			}
			nextLogic := lexicalJoin(logicCwd, dir)
			next := filepath.Clean(nextLogic)
			// Lexical subtree bound against the card root. A landing that leaves
			// the root cannot be repaired by the node proof; reject it here too.
			if !within(next, root) {
				return Verdict{Code: "deny_cd_chain", Subject: "cd"}
			}
			physCwd = next
			logicCwd = nextLogic
			continue
		}
		if external != nil {
			if handled, allowed := external(w[0], w[1:], physCwd); handled {
				if !allowed {
					return Verdict{Code: "deny_gate_not_readonly", Subject: w[0]}
				}
				continue
			}
		}
		denied := false
		policy.denied = &denied
		if !policy.safeReadonlySegment(w, physCwd) {
			code := "deny_command_unproven"
			if denied {
				code = "deny_protected_path"
			}
			return Verdict{Code: code, Subject: w[0]}
		}
	}
	return Verdict{Allowed: true}
}
