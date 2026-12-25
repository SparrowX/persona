package repositorywire

import (
	"strings"
	"time"
)

// WorkspaceMergeProof is one terminal observation from the repository that received
// the delivery. HeadOID is the source commit and ResultOID is the merge result.
type WorkspaceMergeProof struct {
	Repository Identity  `json:"repository"`
	PRURL      string    `json:"pr_url"`
	HeadOID    CommitOID `json:"head_oid"`
	ResultOID  CommitOID `json:"result_oid"`
	MergedAt   time.Time `json:"merged_at"`
}

type CommitOID string

func FullOID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	return strings.Trim(value, "0") != "" && strings.IndexFunc(value, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) == -1
}

func (p WorkspaceMergeProof) Valid() bool {
	return p.Repository.Provider != "" && UnderRepository(p.Repository, p.PRURL) &&
		FullOID(string(p.HeadOID)) && FullOID(string(p.ResultOID)) && len(p.HeadOID) == len(p.ResultOID) && !p.MergedAt.IsZero()
}

// CanonicalDelivery restricts a terminal observation to an exact change link.
// Valid also accepts repository subpaths used by older reclaim records.
func (p WorkspaceMergeProof) CanonicalDelivery() bool {
	if !p.Valid() {
		return false
	}
	if IsCustomProvider(p.Repository.Provider) {
		// Node and extension providers own their URL layout; the hub cannot
		// infer the change number from the path (docs/extensions/repository-providers.md).
		// Valid already enforced strict repository containment and URL
		// structure. The exact stored link and number are matched against the
		// delivery repository set in ConfirmedWorkspaceDeliveryMerge.
		return true
	}
	link, err := NormalizeLink(p.Repository, LinkInput{URL: p.PRURL})
	return err == nil && link.Kind == "pull_request" && link.CanonicalURL == p.PRURL && LinkNumber(link.Number)
}

// WorkspaceReclaimPriorState is the state a claimed workspace was in, and returns to when its Node does not finish
// the attempt: one of the states a reclaim may claim from.
type WorkspaceReclaimPriorState string

const (
	WorkspaceReclaimFromReady     WorkspaceReclaimPriorState = "ready"
	WorkspaceReclaimFromCancelled WorkspaceReclaimPriorState = "cancelled"
	WorkspaceReclaimFromFailed    WorkspaceReclaimPriorState = "failed"
	WorkspaceReclaimFromCleaning  WorkspaceReclaimPriorState = "cleaning"
	// WorkspaceReclaimFromRemoved is an explicit claim's only: one that names targets of a workspace already removed.
	WorkspaceReclaimFromRemoved WorkspaceReclaimPriorState = "removed"
)

// Valid reports whether s is a state a reclaim claims from.
func (s WorkspaceReclaimPriorState) Valid() bool {
	switch s {
	case WorkspaceReclaimFromReady, WorkspaceReclaimFromCancelled, WorkspaceReclaimFromFailed,
		WorkspaceReclaimFromCleaning, WorkspaceReclaimFromRemoved:
		return true
	}
	return false
}

// WorkspaceReclaimClaim fences a closed task until the Node acknowledges this attempt.
type WorkspaceReclaimClaim struct {
	Attempt    int64                      `json:"attempt"`
	PriorState WorkspaceReclaimPriorState `json:"prior_state"`
	// An explicit claim stores its attempt as a negative value. Older Nodes
	// reject it on the automatic method even if an old Manager discards Selected.
	Selected  []StorageTarget `json:"selected,omitempty"`
	StartedAt time.Time       `json:"started_at,omitzero"`
}

type WorkspaceReclaimRequest struct {
	// Only a closed task with no pending start may reconcile launch leases.
	ReconcileLaunches bool                  `json:"reconcile_launches,omitempty"`
	Attempt           int64                 `json:"attempt"`
	Abort             bool                  `json:"abort,omitempty"`
	Merges            []WorkspaceMergeProof `json:"delivery_merges,omitempty"`
	Targets           []StorageTarget       `json:"targets,omitempty"`
}
