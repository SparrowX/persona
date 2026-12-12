package upgrade

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCompiledHubPolicySource(t *testing.T) {
	for _, source := range []string{
		``, `{}`, `{"format":2}`, `{"format":1,"client":{}}`, `{"format":1,"client":null}`,
		`{"format":1,"client":{"min_client_protocol":2}}`, `{"format":1,"client":{"min_app_build":50}}`,
		`{"format":1,"hub_from_generation":1}`, `{"format":1,"config":[{"path":""}]}`,
	} {
		if _, err := compiledHubPolicy([]byte(source), Registry{}); err == nil {
			t.Errorf("accepted invalid compiled source %q", source)
		}
	}
	declaration, err := compiledHubPolicy([]byte(`{"format":1,"extensions":true,"config":[{"path":"sample"}]}`), Registry{})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := ParseHubPolicy(declaration)
	if err != nil || !policy.ReadsExtensions() || !policy.ReadsHubConfig() ||
		policy.rules.Client != (clientRule{MinAppBuild: proto.MinAppBuild, MinClientProtocol: proto.MinClientProtocol}) {
		t.Fatalf("compiled policy: %+v, %v", policy, err)
	}
}
