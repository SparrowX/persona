package healthhost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

// validProvider returns a provider whose stable identity and generation satisfy Binding.
func validProvider() *Provider {
	return &Provider{
		Extension:              ProviderID,
		StorageKey:             "health-storage-key",
		SpaceID:                "ext-health-space",
		InstallationGeneration: 1735000000000000,
		Version:                "2.0.0",
	}
}

// propertyStatus draws every authority/installation dimension independently. The gate must fail closed for any
// combination that does not exactly match the active claimed installation and a verified owner Health conversation.
func propertyStatus(rt *rapid.T) ProviderStatus {
	authority := rapid.SampledFrom([]string{
		AuthorityClaimed, AuthorityLegacy, AuthorityFrozen, "", "unknown-authority",
	}).Draw(rt, "authority")
	matched := rapid.Bool().Draw(rt, "matched")
	enabled := rapid.Bool().Draw(rt, "enabled")
	active := rapid.Bool().Draw(rt, "active")

	var provider *Provider
	if rapid.Bool().Draw(rt, "hasProvider") {
		provider = &Provider{
			Extension:  rapid.SampledFrom([]string{ProviderID, "other-extension", ""}).Draw(rt, "extension"),
			StorageKey: rapid.SampledFrom([]string{"health-storage-key", "", "other-key"}).Draw(rt, "storageKey"),
			SpaceID: modapi.StorageSpaceID(
				rapid.SampledFrom([]string{"ext-health-space", "", "other-space"}).Draw(rt, "spaceID"),
			),
			InstallationGeneration: rapid.SampledFrom([]int64{
				1735000000000000, 1735000000999999, 0, -1, 1,
			}).Draw(rt, "generation"),
			Version: "2.0.0",
		}
	}
	return ProviderStatus{
		Authority: authority,
		Epoch:     rapid.Int64Range(0, 3).Draw(rt, "epoch"),
		Matched:   matched,
		Enabled:   enabled,
		Active:    active,
		Provider:  provider,
	}
}

func propertyEvidence(rt *rapid.T) ToolEvidence {
	return NewToolEvidence(
		rapid.Bool().Draw(rt, "assistant"),
		rapid.SampledFrom([]string{identity.SpaceHealth, "", "travel", "main"}).Draw(rt, "space"),
		rapid.Bool().Draw(rt, "spaceKnown"),
		rapid.SampledFrom([]string{"sess-1", "", "sess-other"}).Draw(rt, "sessionID"),
		rapid.Bool().Draw(rt, "guest"),
		rapid.Bool().Draw(rt, "visitor"),
	)
}

// wantAuthorize encodes the gate's documented conjunction independently of the implementation so a loosened check
// cannot satisfy the property by calling the same predicate under test.
func wantAuthorize(status ProviderStatus, ev ToolEvidence) bool {
	return status.Authority == AuthorityClaimed &&
		status.Matched && status.Enabled && status.Active &&
		status.Provider != nil &&
		status.Provider.Extension == ProviderID &&
		status.Provider.StorageKey != "" &&
		status.Provider.SpaceID != "" &&
		status.Provider.InstallationGeneration > 0 &&
		ev.Assistant() && !ev.Guest() && !ev.Visitor() &&
		ev.SpaceKnown() && ev.Space() == identity.SpaceHealth &&
		ev.SessionID() != ""
}

func wantBinding(status ProviderStatus) bool {
	return status.Authority == AuthorityClaimed &&
		status.Matched && status.Enabled &&
		status.Provider != nil &&
		status.Provider.Extension == ProviderID &&
		status.Provider.StorageKey != "" &&
		status.Provider.SpaceID != "" &&
		status.Provider.InstallationGeneration > 0
}

// nearValidStatus starts from a fully valid claimed installation and independently
// corrupts each installation dimension. Unlike the fully random generator it
// frequently reaches the allow boundary, so removing one gate is observable.
func nearValidStatus(rt *rapid.T) ProviderStatus {
	s := claimedStatus()
	if rapid.Bool().Draw(rt, "badAuthority") {
		s.Authority = rapid.SampledFrom([]string{
			AuthorityLegacy, AuthorityFrozen, "", "unknown-authority",
		}).Draw(rt, "authority")
	}
	if rapid.Bool().Draw(rt, "unmatched") {
		s.Matched = false
	}
	if rapid.Bool().Draw(rt, "disabled") {
		s.Enabled = false
	}
	if rapid.Bool().Draw(rt, "inactive") {
		s.Active = false
	}
	switch rapid.IntRange(0, 5).Draw(rt, "providerShape") {
	case 0:
		// valid provider
	case 1:
		s.Provider = nil
	case 2:
		s.Provider.Extension = rapid.SampledFrom([]string{"other-extension", ""}).Draw(rt, "extension")
	case 3:
		s.Provider.StorageKey = rapid.SampledFrom([]string{"", "other-key"}).Draw(rt, "storageKey")
	case 4:
		s.Provider.SpaceID = modapi.StorageSpaceID(
			rapid.SampledFrom([]string{"", "other-space"}).Draw(rt, "spaceID"),
		)
	case 5:
		s.Provider.InstallationGeneration = rapid.SampledFrom([]int64{0, -1, 1, 1735000000999999}).Draw(rt, "generation")
	}
	return s
}

// nearValidEvidence starts from an owner Health assistant session and independently
// corrupts each caller-evidence dimension.
func nearValidEvidence(rt *rapid.T) ToolEvidence {
	ev := healthEvidence()
	if rapid.Bool().Draw(rt, "notAssistant") {
		ev.assistant = false
	}
	if rapid.Bool().Draw(rt, "guest") {
		ev.guest = true
	}
	if rapid.Bool().Draw(rt, "visitor") {
		ev.visitor = true
	}
	if rapid.Bool().Draw(rt, "spaceUnknown") {
		ev.spaceKnown = false
	}
	if rapid.Bool().Draw(rt, "wrongSpace") {
		ev.space = rapid.SampledFrom([]string{"", "travel", "main"}).Draw(rt, "space")
	}
	if rapid.Bool().Draw(rt, "emptySession") {
		ev.sessionID = rapid.SampledFrom([]string{"", "sess-other"}).Draw(rt, "sessionID")
	}
	return ev
}

func checkAuthorizeProperty(rt *rapid.T, status ProviderStatus, ev ToolEvidence) {
	decision := AuthorizeTool(status, ev)
	if decision.Allow() != wantAuthorize(status, ev) {
		rt.Fatalf("allow=%v reason=%q for status=%+v evidence=%+v; want allow=%v",
			decision.Allow(), decision.Reason(), status, ev, wantAuthorize(status, ev))
	}

	if decision.Allow() {
		if decision.Reason() != ReasonOK {
			rt.Fatalf("allowed decision reason = %q", decision.Reason())
		}
		if decision.InstallationID() != status.Provider.StorageKey ||
			decision.Generation() != status.Provider.InstallationGeneration {
			rt.Fatalf("allowed identity = %+v", decision)
		}
		return
	}

	if decision.Reason() == "" {
		rt.Fatal("denied decision must carry a stable reason")
	}
	switch decision.Reason() {
	case ReasonAuthority, ReasonInstallation, ReasonNotAssistant, ReasonGuest,
		ReasonSpaceUnknown, ReasonWrongSpace, ReasonNoConversation:
	default:
		rt.Fatalf("unexpected denial reason %q", decision.Reason())
	}

	binding, ok := Binding(status)
	if ok != wantBinding(status) {
		rt.Fatalf("Binding ok=%v for status=%+v; want %v", ok, status, wantBinding(status))
	}
	if ok {
		if binding.Space() != identity.SpaceHealth ||
			binding.StorageKey() != status.Provider.StorageKey ||
			binding.Generation() != status.Provider.InstallationGeneration {
			rt.Fatalf("binding identity mismatch: %+v", binding)
		}
	}
}

func TestAuthorizeToolFailClosedProperty(t *testing.T) {
	// The valid baseline must be admitted, proving the property can reach allow.
	if d := AuthorizeTool(claimedStatus(), healthEvidence()); !d.Allow() {
		t.Fatalf("valid baseline denied: %+v", d)
	}
	rapid.Check(t, func(rt *rapid.T) {
		// Broad independent combinations across every drawn dimension.
		checkAuthorizeProperty(rt, propertyStatus(rt), propertyEvidence(rt))
		// Near-valid combinations: corrupt subsets of the gate dimensions.
		checkAuthorizeProperty(rt, nearValidStatus(rt), nearValidEvidence(rt))
	})
}

// TestAuthorizeToolRetainedFailOpenExamples pins minimized counterexamples the
// property search can shrink to: every one-dimension failure must deny even when
// all other dimensions are valid. These cases are the explicit regression.
func TestAuthorizeToolRetainedFailOpenExamples(t *testing.T) {
	evidence := healthEvidence()

	// freshStatus clones the provider so mutating one case never leaks into another.
	freshStatus := func(mutate func(*ProviderStatus)) ProviderStatus {
		s := claimedStatus()
		if s.Provider != nil {
			provider := *s.Provider
			s.Provider = &provider
		}
		if mutate != nil {
			mutate(&s)
		}
		return s
	}
	evidenceWith := func(assistant bool, guest, visitor, known bool, space, session string) ToolEvidence {
		return NewToolEvidence(assistant, space, known, session, guest, visitor)
	}

	cases := []struct {
		name   string
		status ProviderStatus
		ev     ToolEvidence
		reason string
	}{
		{
			name:   "non-assistant caller",
			status: claimedStatus(),
			ev:     evidenceWith(false, false, false, true, identity.SpaceHealth, evidence.SessionID()),
			reason: ReasonNotAssistant,
		},
		{
			name:   "guest caller",
			status: claimedStatus(),
			ev:     evidenceWith(true, true, false, true, identity.SpaceHealth, evidence.SessionID()),
			reason: ReasonGuest,
		},
		{
			name:   "visitor caller",
			status: claimedStatus(),
			ev:     evidenceWith(true, false, true, true, identity.SpaceHealth, evidence.SessionID()),
			reason: ReasonGuest,
		},
		{
			name:   "unknown space",
			status: claimedStatus(),
			ev:     evidenceWith(true, false, false, false, identity.SpaceHealth, evidence.SessionID()),
			reason: ReasonSpaceUnknown,
		},
		{
			name:   "wrong space",
			status: claimedStatus(),
			ev:     evidenceWith(true, false, false, true, "travel", evidence.SessionID()),
			reason: ReasonWrongSpace,
		},
		{
			name:   "missing conversation",
			status: claimedStatus(),
			ev:     evidenceWith(true, false, false, true, identity.SpaceHealth, ""),
			reason: ReasonNoConversation,
		},
		{
			name:   "disabled installation",
			status: freshStatus(func(s *ProviderStatus) { s.Enabled = false }),
			ev:     evidence, reason: ReasonAuthority,
		},
		{
			name:   "stopped process",
			status: freshStatus(func(s *ProviderStatus) { s.Active = false }),
			ev:     evidence, reason: ReasonAuthority,
		},
		{
			name: "stale generation not matched",
			status: freshStatus(func(s *ProviderStatus) {
				s.Matched = false
				s.Provider.InstallationGeneration = 1735000000999999
			}),
			ev: evidence, reason: ReasonInstallation,
		},
		{
			name: "zero generation binding",
			status: freshStatus(func(s *ProviderStatus) {
				s.Provider.InstallationGeneration = 0
			}),
			ev: evidence, reason: ReasonInstallation,
		},
		{
			name:   "legacy authority",
			status: ProviderStatus{Authority: AuthorityLegacy, Provider: validProvider()},
			ev:     evidence, reason: ReasonAuthority,
		},
		{
			name: "frozen authority",
			status: ProviderStatus{
				Authority: AuthorityFrozen, Matched: true, Enabled: true, Active: true,
				Provider: validProvider(),
			},
			ev: evidence, reason: ReasonAuthority,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision := AuthorizeTool(tc.status, tc.ev)
			if decision.Allow() {
				t.Fatalf("fail-open: expected deny for %s, got identity %+v", tc.name, decision)
			}
			if decision.Reason() != tc.reason {
				t.Fatalf("reason = %q, want %q", decision.Reason(), tc.reason)
			}
		})
	}
}
