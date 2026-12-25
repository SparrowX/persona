package repositorywire

import (
	"strings"
	"testing"
	"time"
)

func mergeProofForTest(provider, path string) WorkspaceMergeProof {
	canonical := "https://code.example.test/" + path
	return WorkspaceMergeProof{
		Repository: Identity{
			Provider:     provider,
			InstanceURL:  "https://code.example.test",
			Path:         path,
			CanonicalURL: canonical,
		},
		PRURL:     canonical + "/pull/12",
		HeadOID:   CommitOID(strings.Repeat("a", 40)),
		ResultOID: CommitOID(strings.Repeat("b", 40)),
		MergedAt:  time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC),
	}
}

func TestWorkspaceMergeProofCanonicalDeliveryBuiltin(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider string
		path     string
		prSuffix string
		want     bool
	}{
		{name: "github pull", provider: "github", path: "team/app", prSuffix: "/pull/12", want: true},
		{name: "gitlab merge request", provider: "gitlab", path: "team/app", prSuffix: "/-/merge_requests/12", want: true},
		{name: "issue is not delivery", provider: "github", path: "team/app", prSuffix: "/issues/12", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := mergeProofForTest(tc.provider, tc.path)
			proof.PRURL = proof.Repository.CanonicalURL + tc.prSuffix
			if got := proof.CanonicalDelivery(); got != tc.want {
				t.Fatalf("CanonicalDelivery() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestWorkspaceMergeProofCanonicalDeliveryCustomProviders(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider string
		suffix   string
	}{
		{name: "node adapter", provider: "node:acme-code", suffix: "/reviews/12"},
		{name: "extension contribution", provider: "ext:acme/code", suffix: "/-/merge_requests/7"},
		{name: "node adapter pull layout", provider: "node:acme-code", suffix: "/pull/42"},
		// Custom layouts are opaque: the hub must not infer the change number
		// from the URL tail, and provider-owned canonical URLs may end with a
		// slash or add page segments after the number.
		{name: "number followed by page suffix", provider: "node:acme-code", suffix: "/reviews/12/overview"},
		{name: "trailing slash", provider: "node:acme-code", suffix: "/reviews/12/"},
		{name: "non numeric opaque segment", provider: "ext:acme/code", suffix: "/changes/abc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := mergeProofForTest(tc.provider, "team/app")
			proof.PRURL = proof.Repository.CanonicalURL + tc.suffix
			if !proof.CanonicalDelivery() {
				t.Fatalf("custom-provider proof %q rejected: %+v", proof.PRURL, proof.Repository)
			}
		})
	}
}

func TestWorkspaceMergeProofCanonicalDeliveryRejectsInvalidCustomLinks(t *testing.T) {
	base := mergeProofForTest("node:acme-code", "team/app")
	for _, tc := range []struct {
		name string
		mut  func(*WorkspaceMergeProof)
	}{
		{name: "repository root without change path", mut: func(p *WorkspaceMergeProof) {
			p.PRURL = p.Repository.CanonicalURL + "/"
		}},
		{name: "sibling repository", mut: func(p *WorkspaceMergeProof) {
			p.PRURL = "https://code.example.test/team/other/reviews/12"
		}},
		{name: "query string", mut: func(p *WorkspaceMergeProof) {
			p.PRURL = p.Repository.CanonicalURL + "/reviews/12?token=secret"
		}},
		{name: "fragment", mut: func(p *WorkspaceMergeProof) {
			p.PRURL = p.Repository.CanonicalURL + "/reviews/12#section"
		}},
		{name: "different host", mut: func(p *WorkspaceMergeProof) {
			p.PRURL = "https://code.other.test/team/app/reviews/12"
		}},
		{name: "short head oid", mut: func(p *WorkspaceMergeProof) {
			p.HeadOID = CommitOID(strings.Repeat("a", 7))
		}},
		{name: "missing merge time", mut: func(p *WorkspaceMergeProof) {
			p.MergedAt = time.Time{}
		}},
		{name: "oid length mismatch", mut: func(p *WorkspaceMergeProof) {
			p.ResultOID = CommitOID(strings.Repeat("b", 64))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := base
			tc.mut(&proof)
			if proof.CanonicalDelivery() {
				t.Fatalf("invalid custom proof accepted: %+v", proof)
			}
		})
	}
}
