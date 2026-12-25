package upgrade

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ClientAppsSetting is the Hub setting that holds the last client_hello inventory (hub.client_apps). It is the same
// key the running Hub writes; the source-deploy read-only check reads it without loading the Hub.
const ClientAppsSetting = "hub.client_apps"

// ClientAppsMaxAge is how long a stored client report stays relevant. It mirrors the Hub's 180-day pruning
// (hub.clientAppsMaxAge); the read-only check applies the same cutoff in memory and never rewrites the setting.
const ClientAppsMaxAge = 180 * 24 * time.Hour

// ClientStore is the read surface ClientPreflight needs from the open Hub database handle. *db.DB satisfies it.
type ClientStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	DeviceTokens(ctx context.Context) ([]db.DeviceToken, error)
}

// clientFinding is one registered client whose last report this candidate build refuses. It stays package-private:
// callers read the verdict through Blocking, Coverage and Render rather than the per-device fields.
type clientFinding struct {
	name           string
	platform       string
	version        string
	build          string
	clientProtocol int
	lastSeen       time.Time
	reason         ClientCompatibility
	// recoverable reports that an app/build/protocol floor gap is fixed by updating the client app. A HubTooOld
	// verdict is the opposite direction (the client needs a newer server) and is not app-update recoverable.
	recoverable bool
}

// UnobservedSurface names a compatibility surface the native-device inventory cannot see. The report must name these
// explicitly: an absent observation is unknown, never proof that the surface is compatible. It carries no exported
// fields so the application package adds no exported-field record; Code reads the stable surface identifier.
type UnobservedSurface struct{ code string }

// Code returns the stable surface identifier used to select its localized wording.
func (s UnobservedSurface) Code() string { return s.code }

// ImpactCoverage is the explicit coverage accounting behind a forced-upgrade impact report. It keeps the known
// affected devices, the behind-but-recoverable / already-incompatible split, the unobserved scope and the
// last-manageable-entry lockout verdict in one read-only value shared by the source-deploy and online preflight paths.
// Fields stay unexported: cross-package construction goes through CoverageBuilder.
type ImpactCoverage struct {
	knownAffected        int
	recoverable          int
	serverMismatch       int
	newlyAffected        int
	alreadyIncompatible  int
	manageableObserved   int
	manageableRejected   int
	unobservedManageable int
	lastEntryLockout     bool
	surfaces             []UnobservedSurface
}

// KnownAffected is the number of observed clients the candidate floor rejects.
func (c ImpactCoverage) KnownAffected() int { return c.knownAffected }

// Recoverable is the subset an app update can bring back into compatibility.
func (c ImpactCoverage) Recoverable() int { return c.recoverable }

// ServerMismatch is the subset whose client requires a newer Hub protocol than this candidate provides.
func (c ImpactCoverage) ServerMismatch() int { return c.serverMismatch }

// NewlyAffected is the subset the candidate floor rejects that the baseline/current floor accepted.
func (c ImpactCoverage) NewlyAffected() int { return c.newlyAffected }

// AlreadyIncompatible is the subset the baseline/current floor already rejected.
func (c ImpactCoverage) AlreadyIncompatible() int { return c.alreadyIncompatible }

// ManageableObserved is the number of valid registered credentials with a fresh, evaluable report.
func (c ImpactCoverage) ManageableObserved() int { return c.manageableObserved }

// ManageableRejected is how many of those the candidate rejects.
func (c ImpactCoverage) ManageableRejected() int { return c.manageableRejected }

// UnobservedManageable is the number of valid registered credentials without a fresh report.
func (c ImpactCoverage) UnobservedManageable() int { return c.unobservedManageable }

// LastEntryLockout reports whether every observed manageable entry is rejected.
func (c ImpactCoverage) LastEntryLockout() bool { return c.lastEntryLockout }

// Surfaces are the inventory's blind spots (history window, Web, CLI, HTTP, extensions, ...).
func (c ImpactCoverage) Surfaces() []UnobservedSurface { return c.surfaces }

// CoverageBuilder constructs an ImpactCoverage across the upgrade/updateprogram package boundary without exposing
// mutable exported fields. Its zero value is ready to use.
type CoverageBuilder struct{ c ImpactCoverage }

// NewCoverageBuilder starts a coverage accounting value.
func NewCoverageBuilder() *CoverageBuilder { return &CoverageBuilder{} }

// KnownAffected sets the known-affected count.
func (b *CoverageBuilder) KnownAffected(n int) *CoverageBuilder { b.c.knownAffected = n; return b }

// Recoverable sets the app-update-recoverable count.
func (b *CoverageBuilder) Recoverable(n int) *CoverageBuilder { b.c.recoverable = n; return b }

// ServerMismatch sets the server-protocol-mismatch count.
func (b *CoverageBuilder) ServerMismatch(n int) *CoverageBuilder { b.c.serverMismatch = n; return b }

// NewlyAffected sets the newly-affected count.
func (b *CoverageBuilder) NewlyAffected(n int) *CoverageBuilder { b.c.newlyAffected = n; return b }

// AlreadyIncompatible sets the already-incompatible count.
func (b *CoverageBuilder) AlreadyIncompatible(n int) *CoverageBuilder {
	b.c.alreadyIncompatible = n
	return b
}

// Manageable sets the observed/rejected manageable-device counts.
func (b *CoverageBuilder) Manageable(observed, rejected int) *CoverageBuilder {
	b.c.manageableObserved, b.c.manageableRejected = observed, rejected
	return b
}

// UnobservedManageable sets the count of credentials without a fresh report.
func (b *CoverageBuilder) UnobservedManageable(n int) *CoverageBuilder {
	b.c.unobservedManageable = n
	return b
}

// Lockout sets the last-manageable-entry lockout verdict.
func (b *CoverageBuilder) Lockout(yes bool) *CoverageBuilder { b.c.lastEntryLockout = yes; return b }

// SurfaceCodes replaces the blind-spot list; an empty list keeps the default scope.
func (b *CoverageBuilder) SurfaceCodes(codes ...string) *CoverageBuilder {
	surfaces := make([]UnobservedSurface, 0, len(codes))
	for _, code := range codes {
		surfaces = append(surfaces, UnobservedSurface{code: code})
	}
	b.c.surfaces = surfaces
	return b
}

// Build returns the immutable coverage value, applying the default blind-spot list when none was supplied.
func (b *CoverageBuilder) Build() ImpactCoverage {
	if len(b.c.surfaces) == 0 {
		b.c.surfaces = DefaultUnobservedSurfaces()
	}
	return b.c
}

// ClientPreflight is the incompatible-client inventory for a source-deploy upgrade check.
type ClientPreflight struct {
	findings []clientFinding
	coverage ImpactCoverage
}

// Blocking reports whether at least one client must be updated before the candidate can start.
func (p *ClientPreflight) Blocking() bool { return p != nil && len(p.findings) > 0 }

// Coverage returns the explicit impact coverage accounting for the report.
func (p *ClientPreflight) Coverage() ImpactCoverage {
	if p == nil {
		return ImpactCoverage{}
	}
	return p.coverage
}

// LastEntryLockout reports whether every observed manageable device is rejected by the candidate floor.
func (p *ClientPreflight) LastEntryLockout() bool { return p != nil && p.coverage.lastEntryLockout }

// DefaultUnobservedSurfaces lists the compatibility surfaces the persisted native inventory does not observe. It is
// the single wording/scope source for both the terminal and online impact reports.
func DefaultUnobservedSurfaces() []UnobservedSurface {
	return []UnobservedSurface{
		{code: "history"},
		{code: "native_only"},
		{code: "web"},
		{code: "cli"},
		{code: "http"},
		{code: "extensions"},
	}
}

// CollectClientPreflight reads the persisted client inventory and registered device names from the open Hub database,
// applies the same expiry/revocation/registration filter as the online preflight, and evaluates every client against
// policy. A missing client inventory (fresh install or the setting never written) yields an empty result. A missing
// settings/device table (an unprovisioned database) is likewise empty; a corrupt inventory is returned as an error so
// the caller fails closed instead of silently allowing a start.
func CollectClientPreflight(ctx context.Context, store ClientStore, policy HubPolicy, hubProtocol int, now time.Time) (*ClientPreflight, error) {
	if now.IsZero() {
		now = time.Now()
	}
	tokens, err := store.DeviceTokens(ctx)
	if err != nil {
		if missingTable(err) {
			return &ClientPreflight{}, nil
		}
		return nil, err
	}
	names := make(map[string]string, len(tokens))
	for _, token := range tokens {
		if token.RevokedAt != nil {
			continue
		}
		if token.ExpiresAt != nil && !token.ExpiresAt.After(now) {
			continue
		}
		names[token.ID] = token.Name
	}
	var apps map[string]assistantwire.ClientApp
	ok, err := store.Setting(ctx, ClientAppsSetting, &apps)
	if err != nil {
		if missingTable(err) {
			return &ClientPreflight{}, nil
		}
		return nil, err
	}
	if !ok || len(apps) == 0 {
		// No fresh report exists for any credential, but the registered tokens still count as
		// unobserved manageable entries, matching the online collector's len(names) accounting.
		coverage := NewCoverageBuilder().UnobservedManageable(len(names)).Build()
		return &ClientPreflight{coverage: coverage}, nil
	}
	preflight := &ClientPreflight{coverage: NewCoverageBuilder().Build()}
	// observedManageable tracks registered credentials that have a fresh report; rejectedManageable is the subset
	// the candidate floor rejects. Pair tokens are not registered management entries and stay out of the lockout set.
	observedManageable := make(map[string]struct{})
	rejectedManageable := make(map[string]struct{})
	for id, app := range apps {
		if now.Sub(app.SeenAt) > ClientAppsMaxAge {
			continue
		}
		name, registered := names[id]
		// Match collectUpgradeClients: an unregistered credential is not a device, except a not-yet-traded pair token.
		if !registered && id != "" && !strings.HasPrefix(id, "pair_") {
			continue
		}
		if registered {
			observedManageable[id] = struct{}{}
		}
		build, _ := strconv.Atoi(app.Build)
		// The persisted inventory carries no channel, so the default unit is used; platform still
		// selects platform-keyed floors (e.g. "ios"). The shared identity applies the web/CLI exemption.
		reason := policy.CheckClient(hubProtocol, app.Platform, "", build, app.ClientProtocol, app.MinHubProtocol)
		if reason == ClientCompatible() {
			continue
		}
		if registered {
			rejectedManageable[id] = struct{}{}
		}
		preflight.findings = append(preflight.findings, clientFinding{
			name:           name,
			platform:       app.Platform,
			version:        app.Version,
			build:          app.Build,
			clientProtocol: app.ClientProtocol,
			lastSeen:       app.SeenAt,
			reason:         reason,
			recoverable:    reason == ClientTooOld(),
		})
	}
	// Recent activity first, then a stable name, so the operator sees the devices that matter most.
	sort.SliceStable(preflight.findings, func(i, j int) bool {
		if !preflight.findings[i].lastSeen.Equal(preflight.findings[j].lastSeen) {
			return preflight.findings[i].lastSeen.After(preflight.findings[j].lastSeen)
		}
		return preflight.findings[i].name < preflight.findings[j].name
	})
	preflight.coverage.knownAffected = len(preflight.findings)
	for _, f := range preflight.findings {
		if f.recoverable {
			preflight.coverage.recoverable++
		}
		if f.reason == HubTooOld() {
			preflight.coverage.serverMismatch++
		}
	}
	preflight.coverage.manageableObserved = len(observedManageable)
	preflight.coverage.manageableRejected = len(rejectedManageable)
	preflight.coverage.unobservedManageable = len(names) - len(observedManageable)
	if preflight.coverage.unobservedManageable < 0 {
		preflight.coverage.unobservedManageable = 0
	}
	preflight.coverage.lastEntryLockout = preflight.coverage.manageableObserved > 0 &&
		preflight.coverage.manageableRejected == preflight.coverage.manageableObserved
	return preflight, nil
}

// missingTable reports an undefined-table error (42P01): a database that has not provisioned the Hub schema yet.
func missingTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// Render prints the human-readable device summary and the explicit override guidance. It returns "" for an empty
// inventory. The caller prints it after the verdict line; every label is localized for the terminal language.
func (p *ClientPreflight) Render(lang i18n.Lang) string {
	if !p.Blocking() {
		return ""
	}
	var b strings.Builder
	// i18n.T resolves client_compat_title_one/_other from the numeric count.
	b.WriteString(i18n.T(lang, "upgrade-recovery.client_compat_title", i18n.Args{"count": len(p.findings)}))
	b.WriteByte('\n')
	for _, f := range p.findings {
		b.WriteString("  - ")
		b.WriteString(renderFinding(lang, f))
		b.WriteByte('\n')
	}
	if c := p.coverage; c.knownAffected > 0 {
		if c.recoverable > 0 {
			b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_recoverable", i18n.Args{"count": c.recoverable}))
			b.WriteByte('\n')
		}
		if c.serverMismatch > 0 {
			b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_server_mismatch", i18n.Args{"count": c.serverMismatch}))
			b.WriteByte('\n')
		}
		if c.unobservedManageable > 0 {
			b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_unobserved_devices",
				i18n.Args{"count": c.unobservedManageable}))
			b.WriteByte('\n')
		}
	}
	if surfaces := p.coverage.surfaces; len(surfaces) > 0 {
		b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_unobserved_title"))
		b.WriteByte('\n')
		for _, surface := range surfaces {
			b.WriteString("  • ")
			b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_surface_"+surface.code,
				i18n.Args{"days": int(ClientAppsMaxAge / (24 * time.Hour))}))
			b.WriteByte('\n')
		}
	}
	if p.coverage.lastEntryLockout {
		b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_lockout_title"))
		b.WriteByte('\n')
		b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_lockout_body"))
		b.WriteByte('\n')
		for _, key := range []string{"web", "local", "restore"} {
			b.WriteString("  • ")
			b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_lockout_"+key))
			b.WriteByte('\n')
		}
	}
	b.WriteString(i18n.T(lang, "upgrade-recovery.client_compat_next_step"))
	b.WriteByte('\n')
	return b.String()
}

func renderFinding(lang i18n.Lang, f clientFinding) string {
	// Device names and app-reported platform/version/build are untrusted terminal text: escape control sequences
	// (ESC, CR/LF, tabs) before they reach the operator's terminal. Inert keeps CJK/emoji and readable layout.
	name := clitext.Inert(strings.TrimSpace(f.name))
	if name == "" {
		name = i18n.T(lang, "upgrade-recovery.client_compat_unnamed")
	}
	seen := i18n.T(lang, "upgrade-recovery.client_compat_never")
	if !f.lastSeen.IsZero() {
		seen = f.lastSeen.UTC().Format("2006-01-02 15:04 MST")
	}
	build := clitext.Inert(strings.TrimSpace(f.build))
	if build == "" {
		build = "-"
	}
	reason := i18n.T(lang, "upgrade-recovery.client_compat_reason_app")
	if f.reason == HubTooOld() {
		reason = i18n.T(lang, "upgrade-recovery.client_compat_reason_hub")
	}
	fields := []string{
		i18n.T(lang, "upgrade-recovery.client_compat_field_name") + ": " + name,
		i18n.T(lang, "upgrade-recovery.client_compat_field_platform") + ": " + inertOrDash(f.platform),
		i18n.T(lang, "upgrade-recovery.client_compat_field_version") + ": " + inertOrDash(f.version),
		i18n.T(lang, "upgrade-recovery.client_compat_field_build") + ": " + build,
		i18n.T(lang, "upgrade-recovery.client_compat_field_protocol") + ": " + strconv.Itoa(f.clientProtocol),
		i18n.T(lang, "upgrade-recovery.client_compat_field_seen") + ": " + seen,
		i18n.T(lang, "upgrade-recovery.client_compat_field_reason") + ": " + reason,
	}
	return strings.Join(fields, "; ")
}

func inertOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return clitext.Inert(v)
}
