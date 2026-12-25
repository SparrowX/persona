package agy

// Migrated from server/internal/node/agy_connectrpc_test.go (#41307 / #33387, W13-4D).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgyTerminalConnectRPC(t *testing.T) {
	fx := newInputOrchFixture(t, inputOrchTestSignIn)
	cascade := `"cascadeId":"` + inputOrchTestID + `"`
	interaction := json.RawMessage(`{"stepIndex":2,"trajectoryId":"example"}`)
	calls := []struct {
		method, body string
		call         func(context.Context) error
	}{
		{"SendUserCascadeMessage", `{` + cascade + `,"items":[{"text":"Hello"}]}`, func(ctx context.Context) error {
			return inputorchTerminalDirect(fx.deps(), ctx, inputOrchTestRow, func(ls agyinput.LS, ctx context.Context, conv string) error {
				return ls.SendCascadeMessage(ctx, conv, "Hello")
			})
		}},
		{"CancelCascadeInvocation", `{` + cascade + `}`, func(ctx context.Context) error {
			return inputorchTerminalDirect(fx.deps(), ctx, inputOrchTestRow, agyinput.LS.CancelCascadeInvocation)
		}},
		{"HandleCascadeUserInteraction", `{"conversationId":"` + inputOrchTestID + `","interaction":` + string(interaction) + `}`, func(ctx context.Context) error {
			return inputorchTerminalDirect(fx.deps(), ctx, inputOrchTestRow, func(ls agyinput.LS, ctx context.Context, conv string) error {
				return ls.HandleCascadeInteraction(ctx, conv, interaction)
			})
		}},
	}
	requests := make(chan string, len(calls))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("Connect-Protocol-Version") != "1" || r.Header.Get("X-Codeium-Csrf-Token") != "fixture" ||
			r.Header.Get("X-Antigravity-Csrf-Token") != "fixture" {
			t.Error("wrong ConnectRPC request headers")
		}
		body, _ := io.ReadAll(r.Body)
		requests <- r.URL.Path + " " + string(body)
	}))
	t.Cleanup(srv.Close)
	fx.setEnv(strings.TrimPrefix(srv.URL, "http://"), "fixture")
	for _, c := range calls {
		if err := c.call(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := <-requests; got != "/exa.language_server_pb.LanguageServerService/"+c.method+" "+c.body {
			t.Errorf("%s received %s", c.method, got)
		}
	}
	fx.companionDriving = true
	for _, c := range calls {
		var re *rpc.Error
		err := c.call(t.Context())
		if !errors.As(err, &re) || re.Code != "not_delivered" || len(requests) != 0 {
			t.Fatalf("%s reached the language server or returned the wrong refusal: %v", c.method, err)
		}
	}
}

func TestAgyTerminalPermissionModeAdvertising(t *testing.T) {
	caps := &proto.SessionCapabilities{Send: true}
	d := SwitchOrchDeps{
		AgyAgent:           "agy",
		Candidates:         func(models ...string) []string { return models },
		ShownModel:         func(_, fromTranscript string) string { return fromTranscript },
		StateLauncherModel: func(string) (string, string) { return "", "" },
		Mode:               func(string) (SwitchOrchMode, bool) { return SwitchOrchMode{}, false },
		GlobalLock:         func() {},
		GlobalUnlock:       func() {},
		GlobalGet:          func(string) (SwitchOrchEntry, bool) { return SwitchOrchEntry{}, false },
	}
	SwitchOrchPaneControls(d, &proto.Session{Capabilities: caps}, inputOrchTestRow)
	if caps.Modes == nil || !*caps.Modes || caps.PermissionModes != proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan) {
		t.Fatalf("wrong terminal permission capabilities: %+v", caps)
	}
}
