package nodeproto

// SessionUsage announces usage.sessions with independent per-session request identities.
const SessionUsage = "session_usage_v1"

func init() { Announced = append(Announced, SessionUsage) }
