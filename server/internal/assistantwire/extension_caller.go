package assistantwire

import "context"

type extensionCallerKey struct{}

// WithExtensionCaller is transport-only identity for a generic in-process host action: the extension manager sets the
// exact runtime id after authenticating the call. Request JSON cannot assert it. Domain handlers use it to verify the
// caller owns the named domain before executing a privileged host action.
func WithExtensionCaller(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, extensionCallerKey{}, id)
}

// ExtensionCaller returns the authenticated extension id for a host action, or "".
func ExtensionCaller(ctx context.Context) string {
	id, _ := ctx.Value(extensionCallerKey{}).(string)
	return id
}
