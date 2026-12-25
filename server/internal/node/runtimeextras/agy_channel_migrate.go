package runtimeextras

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type agyMigrateCtxKey struct{}

type agyMigrateRequest struct {
	present  bool
	invalid  bool
	authMode string
}

// WithAgyMigrateAuthMode extracts an optional explicit native Antigravity sign-in migration target
// (`migrate_auth_mode`) from raw JSON-RPC params and stores it on ctx (#36259). Absent, null, or empty
// strings leave ctx unchanged; non-string or unknown values are marked invalid so downstream checks fail closed.
func WithAgyMigrateAuthMode(ctx context.Context, rawParams json.RawMessage) context.Context {
	if len(rawParams) == 0 || !bytes.Contains(rawParams, []byte(`"migrate_auth_mode"`)) {
		return ctx
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(rawParams, &fields) != nil {
		return ctx
	}
	raw, ok := fields["migrate_auth_mode"]
	if !ok {
		return ctx
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ctx
	}
	var s string
	if json.Unmarshal(trimmed, &s) != nil {
		return context.WithValue(ctx, agyMigrateCtxKey{}, agyMigrateRequest{present: true, invalid: true})
	}
	if strings.TrimSpace(s) == "" {
		return ctx
	}
	canonical, valid := panebind.ParseNativeAuthMode(s)
	if !valid {
		return context.WithValue(ctx, agyMigrateCtxKey{}, agyMigrateRequest{present: true, invalid: true})
	}
	return context.WithValue(ctx, agyMigrateCtxKey{}, agyMigrateRequest{present: true, authMode: canonical})
}

// HasAgyMigrateAuthMode reports whether ctx carries an explicit migrate_auth_mode request (valid or invalid).
func HasAgyMigrateAuthMode(ctx context.Context) bool {
	req, _ := ctx.Value(agyMigrateCtxKey{}).(agyMigrateRequest)
	return req.present
}

func agyMigrateBadRequest() error {
	return &rpc.Error{
		Code:    "bad_request",
		Message: "Invalid Antigravity native auth mode for sign-in migration",
		Data:    json.RawMessage(`{"delivered":"none","retryable":false}`),
	}
}

func agyMigrateMismatch() error {
	return &rpc.Error{
		Code:    proto.CodeAgyChannelMismatch,
		Message: "Native Antigravity sign-in migration only applies to native Antigravity conversations",
		Data:    json.RawMessage(`{"delivered":"none","retryable":false}`),
	}
}

// ApplyAgyNativeMigrateFromContext applies an explicit native sign-in migration channel from ctx onto params
// for an Antigravity runtime send. Managed launchers, isolated profiles, non-Antigravity targets, and forbidden
// callers fail closed before anything reaches the companion (#36259).
func ApplyAgyNativeMigrateFromContext(ctx context.Context, isAgy, forbidden bool, params map[string]any) error {
	req, _ := ctx.Value(agyMigrateCtxKey{}).(agyMigrateRequest)
	if !req.present {
		return nil
	}
	if req.invalid {
		return agyMigrateBadRequest()
	}
	if !isAgy || forbidden || params == nil || params["channel"] != nil {
		return agyMigrateMismatch()
	}
	spec, ok := panebind.NewNativeMigrateChannelSpec(req.authMode)
	if !ok {
		return agyMigrateBadRequest()
	}
	params["channel"] = spec
	delete(params, "native_channel")
	return nil
}

// ApplyAgyAssistantChannelFromContext attaches the resolved Antigravity channel (or explicit native sign-in
// migration channel from ctx) onto an assistant runtime turn payload (#36259).
func ApplyAgyAssistantChannelFromContext(ctx context.Context, turn map[string]any, isAgy, startedNew, noOwnerData, launcherChanged bool, agyChannel *panebind.ChannelSpec) error {
	req, _ := ctx.Value(agyMigrateCtxKey{}).(agyMigrateRequest)
	if req.present {
		if req.invalid {
			return agyMigrateBadRequest()
		}
		if !isAgy || startedNew || noOwnerData || agyChannel != nil || turn == nil {
			return agyMigrateMismatch()
		}
		spec, ok := panebind.NewNativeMigrateChannelSpec(req.authMode)
		if !ok {
			return agyMigrateBadRequest()
		}
		turn["channel"] = spec
		delete(turn, "native_channel")
		return nil
	}
	if agyChannel != nil {
		turn["channel"] = agyChannel
	} else if isAgy && !startedNew && launcherChanged {
		// Omitting the channel keeps a warm worker on its previous account.
		turn["native_channel"] = true
	}
	return nil
}
