package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
)

// codexRunHome keeps the node method used by the codex home discovery tests;
// the resolution core lives in modelpool.
func (n *Node) codexRunHome(dir string) (string, error) { return modelpool.CodexRunHome(n.dir, dir) }

// codexExecDeps supplies the node-owned process and discovery operations the
// codex preparation cores need.
func (n *Node) codexExecDeps() modelpool.CodexExecDeps {
	return modelpool.NewCodexExecDeps(codexstart.StartProgram, agentExecutableOnDisk, killGroupOnCancel)
}

// codexResolvePorts supplies the node-owned source attribution, shim rewrite
// and symlink guard operations the command-resolution core needs.
func (n *Node) codexResolvePorts(ctx context.Context) modelpool.CodexResolvePorts {
	return modelpool.NewCodexResolvePorts(
		func() []string { return modelSourceEnvironment(sourceproxy.SourceOrBackground(ctx), n.bin) },
		codexstart.StartProgram,
		guardCodexWritableSymlinks,
		codexModelSource,
	)
}

// codexRunDeps supplies the full codex run port set: command construction stays
// on the Node because it owns managed launchers, probes and shell fallback.
func (n *Node) codexRunDeps() modelpool.CodexRunDeps {
	return modelpool.NewCodexRunDeps(
		n.dir,
		n.codexExecDeps(),
		n.modelRunCodexCommand,
		checkOutput,
		func(s string) string { return clipText(redactCheck(s), 400) },
	)
}
