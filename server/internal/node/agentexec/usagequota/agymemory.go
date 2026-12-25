package usagequota

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// AgyUsageCLIRetry is how long a wrapper whose agy lacks `usage` is read through ACP alone
	// before trying again, so an upgrade is noticed within a day. A launcher whose usage-only read
	// gave no quota while its source read did is read on its source for as long.
	AgyUsageCLIRetry = 24 * time.Hour
	// agyWrapperIdentityTTL is how long a wrapper's account from GetUserStatus labels its `usage --json` readings.
	agyWrapperIdentityTTL = 6 * time.Hour
	// agyWrapperIdentityRetry is how long a failed account read waits before the next ACP start.
	agyWrapperIdentityRetry = 30 * time.Minute
)

// AgyIdentity is the signed-in Antigravity account facts attached to a usage
// sample. The account key is derived from the cleaned email so a wrapper, the
// built-in companion and a profile row merge as one account. The alias keeps
// the field shape available to the node's white-box tests without counting an
// exported-field record.
type AgyIdentity = agyIdentity

type agyIdentity struct {
	Name       string
	Plan       string
	AccountKey string
}

type agyIdentityEntry struct {
	value AgyIdentity
	ok    bool
	at    time.Time
}

// AgyWrapperMemory is what the agy wrapper probes remember between rounds,
// keyed by launcher name and path. It lives as long as the node and holds one
// entry per discovered wrapper. The TTLs are supplied by the caller so the
// node keeps its interval/backoff policy; the directory memory tracks a
// wrapper's ~/.gemini alongside its identity.
type AgyWrapperMemory struct {
	mu                  sync.Mutex
	ids                 map[string]agyIdentityEntry
	cliUnsupportedUntil map[string]time.Time
	dirs                usagedir.Memory
}

// NewAgyWrapperMemory builds an empty memory.
func NewAgyWrapperMemory() *AgyWrapperMemory { return &AgyWrapperMemory{} }

// identity returns the cached account and whether it is still fresh for the
// supplied TTL. A failed read is fresh for failedTTL, with no account, so the
// subcommand reports the quota anonymously meanwhile.
func (m *AgyWrapperMemory) identity(key string, now time.Time, freshTTL, failedTTL time.Duration) (AgyIdentity, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, seen := m.ids[key]
	if !seen {
		return AgyIdentity{}, false
	}
	ttl := freshTTL
	if !e.ok {
		ttl = failedTTL
	}
	return e.value, Fresh(e.at, now, ttl)
}

// StoreIdentity records an account read. A failed read (ok=false) stores the
// zero identity so a later successful round starts clean.
func (m *AgyWrapperMemory) StoreIdentity(key string, id AgyIdentity, ok bool, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ids == nil {
		m.ids = map[string]agyIdentityEntry{}
	}
	if !ok {
		id = AgyIdentity{}
	}
	m.ids[key] = agyIdentityEntry{value: id, ok: ok, at: now}
}

// InvalidateIdentity drops the cached identity and forgets the learned gemini
// directory for the key.
func (m *AgyWrapperMemory) InvalidateIdentity(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.ids, key)
	m.dirs.Learn(key, "")
}

// cliSupported reports whether the wrapper's `usage` subcommand is still
// believed available at now.
func (m *AgyWrapperMemory) cliSupported(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !now.Before(m.cliUnsupportedUntil[key])
}

// markCLIUnsupported remembers that the wrapper lacks `usage` until now+retry.
func (m *AgyWrapperMemory) markCLIUnsupported(key string, now time.Time, retry time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cliUnsupportedUntil == nil {
		m.cliUnsupportedUntil = map[string]time.Time{}
	}
	m.cliUnsupportedUntil[key] = now.Add(retry)
}

// reset clears identities, CLI capability and directory memory (test fixture
// isolation and a full collector reset).
func (m *AgyWrapperMemory) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ids, m.cliUnsupportedUntil = nil, nil
	m.dirs.Reset()
}

// gemini returns the learned ~/.gemini directory for key.
func (m *AgyWrapperMemory) gemini(key string) string { return m.dirs.Gemini(key) }

// UsageOnly reports whether the wrapper's usage-only directory is still fresh.
func (m *AgyWrapperMemory) UsageOnly(key string, now time.Time) bool {
	return m.dirs.UsageOnly(key, now)
}

// SourceOnly marks that the source directory must be read until until.
func (m *AgyWrapperMemory) SourceOnly(key string, until time.Time) {
	m.dirs.SourceOnly(key, until)
}

// Learn records the gemini directory for key.
func (m *AgyWrapperMemory) Learn(key, gemini string) { m.dirs.Learn(key, gemini) }

// ProbeWrapper reads one wrapper's quota using the CLI-first / ACP-identity state machine.
// agy 1.5.22 and later answer `<wrapper> usage --json` without a model request or a language
// server, so that is the usual read whenever a fresh identity is cached. When identity is unknown
// or due, ACP yields quota and identity in one start. A wrapper whose agy lacks `usage` is
// remembered for AgyUsageCLIRetry and read through ACP alone. Empty or failed reads invalidate
// cached identity so the next recovery re-verifies via ACP.
func (m *AgyWrapperMemory) ProbeWrapper(
	ctx context.Context,
	key, knownGemini string,
	now func() time.Time,
	cliProbe func(ctx context.Context, gemini string) (proto.UsageNodeAccount, int),
	acpProbe func(ctx context.Context) (proto.UsageNodeAccount, AgyIdentity, bool),
) proto.UsageNodeAccount {
	if now == nil {
		now = time.Now
	}
	at := now()
	id, idFresh := m.identity(key, at, agyWrapperIdentityTTL, agyWrapperIdentityRetry)
	gemini := knownGemini
	if gemini == "" {
		gemini = m.gemini(key)
	}
	cli := m.cliSupported(key, at)
	if cli && idFresh {
		account, status := cliProbe(ctx, gemini)
		switch status {
		case quota.CLIStatusRead:
			if len(account.Windows) == 0 {
				m.InvalidateIdentity(key)
				return account
			}
			return applyAgyWrapperIdentity(account, id.Name, id.Plan, id.AccountKey)
		case quota.CLIStatusUnsupported:
			m.markCLIUnsupported(key, at, AgyUsageCLIRetry)
		}
		if ctx.Err() != nil {
			m.InvalidateIdentity(key)
			return proto.UsageNodeAccount{}
		}
		cli = false // Tried this round: fall back to the ACP worker.
	}
	account, id, ok := acpProbe(ctx)
	if ctx.Err() != nil {
		m.InvalidateIdentity(key)
		return proto.UsageNodeAccount{}
	}
	if len(account.Windows) > 0 {
		m.StoreIdentity(key, id, ok, now())
		return account
	}
	if !cli {
		m.InvalidateIdentity(key)
		return account
	}
	cliAccount, status := cliProbe(ctx, gemini)
	if ctx.Err() != nil {
		m.InvalidateIdentity(key)
		return proto.UsageNodeAccount{}
	}
	switch status {
	case quota.CLIStatusRead:
		if len(cliAccount.Windows) > 0 {
			// The ACP worker gave no quota while the subcommand succeeded. Wait agyWrapperIdentityRetry before
			// another ACP start so an agy whose ACP worker keeps failing still reports quota meanwhile.
			m.StoreIdentity(key, AgyIdentity{}, false, now())
			return cliAccount
		}
	case quota.CLIStatusUnsupported:
		m.markCLIUnsupported(key, now(), AgyUsageCLIRetry)
	}
	m.InvalidateIdentity(key)
	return account
}
