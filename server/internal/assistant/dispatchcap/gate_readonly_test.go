package dispatchcap

import (
	"encoding/json"
	"sync"
	"testing"

	extensionlarkgate "github.com/nwverse/persona/server/extensions/lark/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

type externalTestGate struct{ extensionlarkgate.Classifier }

func (g externalTestGate) CLIBotOutbound(path string, args []string) bool {
	return (path == "/im/+messages-send" || path == "/im/+messages-reply") && g.CLIBotActor(args)
}

func (g externalTestGate) CLIBypassSafe(path, risk string, args []string) bool {
	if g.CLIRead("CLI", risk) {
		return true
	}
	if _, boundary, ok := g.ClassifyAction("CLI", path); ok && boundary != extensionlarkgate.BoundaryOrdinary {
		return boundary == extensionlarkgate.BoundaryOutbound && g.CLIBotOutbound(path, args)
	}
	return risk == "write"
}

var externalGateModuleOnce sync.Once

func wireExternalGateModule() {
	externalGateModuleOnce.Do(func() { larkgateport.Provide("lark", externalTestGate{}) })
}

func externalInspectionInput(command string) proto.Interaction {
	return externalInspectionInputAt(command, "/code/app")
}

func externalInspectionInputAt(command, cwd string) proto.Interaction {
	raw, _ := json.Marshal(map[string]string{"command": command})
	return proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Cwd: cwd, ToolInput: raw}
}

func externalGateMetadata() proto.AssistantLark {
	wireExternalGateModule()
	return proto.AssistantLark{Gates: []proto.CommandGate{{
		Command: "example-api", Script: "example/scripts/api.sh", Title: "Example",
		Env:     map[string]string{"EXAMPLE_BASE": "https://api.example.test", "EXAMPLE_TOKEN": "test-token"},
		BaseEnv: "EXAMPLE_BASE", Secret: []string{"EXAMPLE_TOKEN"}, AllowedEnv: []string{"EXAMPLE_ACCOUNT"},
		Headers: []string{"content-type", "accept"}, PathPrefix: "/api/v1",
		Rules: []proto.LarkRule{
			{Method: "GET", Path: "/denied", Action: "deny"},
			{Method: "GET", Path: "**", Action: "allow"},
			{Method: "HEAD", Path: "**", Action: "allow"},
			{Method: "POST", Path: "**", Action: "allow"},
		},
	}}}
}

// nodeExternalClassifier mirrors Gate 1 without a live node or lark-cli help lookup.
// The static known-read table is the conservative metadata available to both gates here.
func nodeExternalClassifier(cfg proto.AssistantLark) readonlycmd.ExternalClassifier {
	return func(cmd string, args []string, cwd string) (bool, bool) {
		if i := larkgate.GateOf(cfg.Gates, cmd); i >= 0 {
			return true, larkgate.ProveGateReadOnlyArgs(cfg, i, args, cwd, func(int) bool { return true })
		}
		if cmd != "lark-cli" {
			return false, false
		}
		return true, larkgate.ProveLarkCLIReadOnlyArgs(cfg, args, nil, true, false) == ""
	}
}

func externalGateDecisions(command, cwd string) (nodeAllowed, cardInspection bool) {
	ix := externalInspectionInputAt(command, cwd)
	cfg := externalGateMetadata()
	classify := nodeExternalClassifier(cfg)
	nodeAllowed = readonlycmd.EvaluateForDispatch(ix.ToolInput, ix.Cwd, classify).Allowed
	loop, read, externalRead := secgate.ReadPathsWithDispatch("Bash", ix.ToolInput, ix.Cwd, ix.Cwd, true, classify)
	cardInspection, _, _ = BashInspectionWithNodeProof(ix, loop, read, externalRead)
	return nodeAllowed, cardInspection
}

func TestBashInspectionMatchesNodeGateProof(t *testing.T) {
	cwd := t.TempDir()
	// These minimal fixed cases retain the boundaries exercised by the properties below.
	for _, tc := range []struct {
		name, command string
		want          bool
	}{
		{"lark read", `lark-cli docs +fetch --doc "https://example.test/docx/AAA"`, true},
		{"gate read", `example-api GET /me`, true},
		{"gate head", `example-api HEAD /me -m 5`, true},
		{"read formatting pipe", `example-api GET /me | head -n 1`, true},
		{"lark write", `lark-cli api POST /open-apis/im/v1/messages --data '{}'`, false},
		{"lark local write", `lark-cli config set profile other`, false},
		{"lark unknown subcommand", `lark-cli made-up +read`, false},
		{"lark output redirect", `lark-cli docs +fetch --doc "https://example.test/docx/AAA" > out.json`, false},
		{"lark write pipe", `lark-cli docs +fetch --doc "https://example.test/docx/AAA" | sh`, false},
		{"lark inline environment", `LARKSUITE_CLI_PROFILE=other lark-cli docs +fetch --doc "https://example.test/docx/AAA"`, false},
		{"gate write", `example-api POST /messages '{}'`, false},
		{"gate denied read", `example-api GET /denied`, false},
		{"gate method override", `example-api GET /me -XPOST`, false},
		{"gate write flag", `example-api GET /me --data=x`, false},
		{"gate output redirect", `example-api GET /me > out.json`, false},
		{"gate write pipe", `example-api GET /me | sh`, false},
		{"gate second write", `example-api GET /me; example-api POST /messages '{}'`, false},
		{"gate unknown subcommand", `example-api unknown-subcmd`, false},
		{"gate forged header", `example-api GET /me -H Authorization:value`, false},
		{"gate inline environment", `EXAMPLE_ACCOUNT=other example-api GET /me`, false},
		{"gate environment wrapper", `env EXAMPLE_ACCOUNT=other example-api GET /me`, false},
		{"unknown extension command", `unknown-api GET /me`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodeAllowed, cardInspection := externalGateDecisions(tc.command, cwd)
			if nodeAllowed != tc.want || cardInspection != tc.want {
				t.Fatalf("%q: node=%v card=%v, want both %v", tc.command, nodeAllowed, cardInspection, tc.want)
			}
		})
	}
}

func TestBashInspectionExternalReadNeedsNodePathProof(t *testing.T) {
	inspection, ask, unconfirmed := BashInspectionWithNodeProof(externalInspectionInput(`example-api GET /me`), false, false, true)
	if inspection || !ask || !unconfirmed {
		t.Fatalf("inspection=%v ask=%v unconfirmed=%v, want false true true", inspection, ask, unconfirmed)
	}
}

func TestBashInspectionWithoutNodeProofKeepsLegacyBehavior(t *testing.T) {
	inspection, ask, unconfirmed := BashInspection(externalInspectionInput(`git status`), false, true)
	if !inspection || ask || unconfirmed {
		t.Fatalf("ordinary inspection changed: %v %v %v", inspection, ask, unconfirmed)
	}
	inspection, _, _ = BashInspection(externalInspectionInput(`example-api GET /me`), false, true)
	if inspection {
		t.Fatal("a command gate passed without its metadata")
	}
}
