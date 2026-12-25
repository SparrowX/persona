package node

import (
	"cmp"
	"context"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) cliCapabilityEngine(launcher string) assistantwire.CLIEngine {
	if m, ok := n.managedLauncher(launcher); ok {
		return assistantwire.EngineForCLIName(m.AgentType())
	}
	if engine := assistantwire.EngineForCLIName(launcher); engine != "" {
		return engine
	}
	if runtime := n.runtimes.launcherRuntime(launcher); runtime != nil {
		return assistantwire.EngineForCLIName(runtime.agent())
	}
	probeCache.Lock()
	defer probeCache.Unlock()
	return assistantwire.EngineForCLIName(probeCache.got[launcher].Agent)
}

func init() {
	nodeRPC(assistantwire.DeviceCLICapabilities, func(n *Node, _ context.Context, in assistantwire.CLICapabilitiesRequest) (assistantwire.CLICapabilities, error) {
		return n.cliCapabilities(in), nil
	})
}

func (n *Node) cliCapabilities(in assistantwire.CLICapabilitiesRequest) assistantwire.CLICapabilities {
	return localext.CLICapabilities(in, n.cliCapabilityEngine(in.Launcher), n.home, n.codexHome, n.skillSelection(cmp.Or(in.Cwd, n.assistantDirOf(".persona/assistant"))))
}

// A current profile cannot reconstruct an offline session.
func (n *Node) addContextInventory(s *proto.Session, p *codexListPass) {
	if s.ContextBreakdown() == nil || s.Status == proto.StatusOffline || !filepath.IsAbs(n.home) || s.SourceInstanceID == agyRemoteRuntimeID {
		return
	}
	profile, _, tools, _ := n.contextSources(s, false)
	if p == nil {
		p = newCodexListPass()
	}
	p.inventory.Add(s, n.home, profile, tools, p.stat)
}

func (n *Node) contextSources(s *proto.Session, detail bool) (profile, transcriptPath string, tools, deferred []string) {
	if detail && (s.Agent == "codex" || s.Agent == "claude") {
		transcriptPath = n.transcriptPath(s.SessionID)
	}
	switch s.Agent {
	case "codex":
		profile = n.codexHomeOf(s.SessionID)
	case "claude":
		if dirs := n.cdirs; dirs != nil {
			dirs.mu.Lock()
			profile = dirs.bySession[s.SessionID].ConfigDir
			dirs.mu.Unlock()
		}
		if profile == "" && !s.Assistant && (n.sessionScope != nil || os.Getenv("CLAUDE_CONFIG_DIR") != "") {
			profile = n.defaultClaudeDir()
		}
		n.mu.Lock()
		if transcriptPath != "" {
			deferred = n.metas[transcriptPath].contextStats.DeferredMCPTools()
		}
		tools = n.assistantState.ctxTools[s.SessionID]
		n.mu.Unlock()
	case agyAgent:
		if detail || len(s.ContextBreakdown().MCPServers) == 0 {
			conv, _, _ := agyswarm.ExtractConversationID(s.SessionID, s.SourceInstanceID)
			if detail {
				conv = cmp.Or(conv, n.agyHandoffConversation(s.SessionID))
				transcriptPath = n.agyTranscriptFilePath(conv)
			}
			profile = n.agyRootKnownFor(conv)
		}
	}
	return profile, transcriptPath, tools, deferred
}

func (n *Node) sessionContextDetail(ctx context.Context, id string) (any, error) {
	n.mu.Lock()
	var s *proto.Session
	if !n.sessionProbeAt.IsZero() {
		s = localext.ContextSession(n.sessionProbeList, id, agyRemoteRuntimeID)
	}
	n.mu.Unlock()
	if s != nil {
		if guest, _, _, _, _ := n.guestSessionInfoFast(id, s.Cwd); !guest {
			profile, transcriptPath, tools, deferred := n.contextSources(s, true)
			assistantDir := n.assistantDirOf(".persona/assistant")
			return localext.NewContextSources(n.home, profile, transcriptPath, tools, deferred).
				InAssistant(assistantDir, n.memoryDir(cmp.Or(s.Cwd, assistantDir)), n.isVisitorSession(s.SessionID), n.canonicalAssistantSession(s.SessionID), n.discoverMCP).
				Collect(ctx, s)
		}
	}
	return nil, refusal("not_found", i18n.T(i18n.From(ctx), "assistant-conversation_segments.unavailable"), nil)
}
