package dispatchcap

import (
	"testing"

	"pgregory.net/rapid"
)

var externalReadCommands = []string{
	`lark-cli docs +fetch --doc "https://example.test/docx/AAA"`,
	`example-api GET /me`,
}

func TestRapidExternalGateAgreement(t *testing.T) {
	cwd := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		base := rapid.SampledFrom(externalReadCommands).Draw(t, "base")
		suffix := rapid.SampledFrom([]string{
			"", " | head -n 1", " | sh", " | tee out.json", " > out.json", " >> out.json",
			"; example-api POST /messages '{}'", " && unknown-api GET /me",
		}).Draw(t, "suffix")
		command := base + suffix
		nodeAllowed, cardInspection := externalGateDecisions(command, cwd)
		if nodeAllowed != cardInspection {
			t.Fatalf("gate disagreement for %q: node=%v card=%v", command, nodeAllowed, cardInspection)
		}
	})
}

func TestRapidExternalGateShellEffectsStayDenied(t *testing.T) {
	cwd := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		base := rapid.SampledFrom(externalReadCommands).Draw(t, "base")
		effect := rapid.SampledFrom([]string{
			" > out.json", " >> out.json", " | sh", " | tee out.json",
			"; example-api POST /messages '{}'", "; lark-cli api POST /open-apis/im/v1/messages --data '{}'",
		}).Draw(t, "effect")
		command := base + effect
		nodeAllowed, cardInspection := externalGateDecisions(command, cwd)
		if nodeAllowed || cardInspection {
			t.Fatalf("shell effect accepted for %q: node=%v card=%v", command, nodeAllowed, cardInspection)
		}
	})
}

func TestRapidExternalGateEnvironmentStaysDenied(t *testing.T) {
	cwd := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		base := rapid.SampledFrom(externalReadCommands).Draw(t, "base")
		prefix := rapid.SampledFrom([]string{
			"EXAMPLE_ACCOUNT=other ", "LARKSUITE_CLI_PROFILE=other ", "env EXAMPLE_ACCOUNT=other ", "env LARKSUITE_CLI_PROFILE=other ",
		}).Draw(t, "prefix")
		command := prefix + base
		nodeAllowed, cardInspection := externalGateDecisions(command, cwd)
		if nodeAllowed || cardInspection {
			t.Fatalf("environment override accepted for %q: node=%v card=%v", command, nodeAllowed, cardInspection)
		}
	})
}
