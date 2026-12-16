package nodekit

import "context"

// OnceID identifies a retried relay independently of a transcript message.
type OnceID string

type onceIDKey struct{}

// WithOnceID attaches an independent relay once_id to ctx so runtimes can deduplicate retries
// without setting client_msg_id on transcript items or owner-authored send tracking.
func WithOnceID(ctx context.Context, id OnceID) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, onceIDKey{}, string(id))
}

// OnceIDFrom returns the relay once_id carried on ctx, or "" when absent.
func OnceIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(onceIDKey{}).(string)
	return id
}

// ApplyRuntimeSendIDs populates runtime session.send deduplication fields.
// client_msg_id is forwarded only when explicitly supplied for an owner/logical message;
// once_id is forwarded independently and never borrowed as client_msg_id (#33163).
func ApplyRuntimeSendIDs(ctx context.Context, params map[string]any, clientMsgID string) {
	if clientMsgID != "" {
		params["client_msg_id"] = clientMsgID
	}
	if onceID := OnceIDFrom(ctx); onceID != "" {
		params["once_id"] = onceID
	}
}

// ResolveAssistantDedupKey returns the node deduplication key for an assistant.send call,
// preferring once_id over client_msg_id.
func ResolveAssistantDedupKey(onceID OnceID, clientMsgID string) string {
	if onceID != "" {
		return string(onceID)
	}
	return clientMsgID
}
