package federation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// meshGroupNewer reports whether g is a newer election than old. A higher term
// wins; ties break by the smaller center ID.
func meshGroupNewer(g, old meshGroup) bool {
	return g.Center != "" && (g.Term > old.Term || g.Term == old.Term && (old.Center == "" || g.Center < old.Center))
}

// loadGroup reads the group's center from the database (a hub that never had one is its own, term 0).
func (h *peer) loadGroup(ctx context.Context) {
	ms := h.Mesh
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	self := h.hubID()
	g := meshGroup{Center: self}
	if cs := h.centerStore(); cs != nil {
		center, term, ok, err := cs.MeshGroup(ctx, self)
		if err != nil {
			ms.Mu.Lock()
			h.groupUnread = true
			ms.Mu.Unlock()
			h.logf("mesh: load the group's center: %v", err)
			return
		}
		if ok && center != "" {
			g = meshGroup{Center: center, Term: term}
		}
	}
	ms.Mu.Lock()
	recovered := h.groupUnread
	if ms.Group != nil {
		*ms.Group = g
	}
	h.groupUnread = false
	ms.Mu.Unlock()
	if recovered {
		h.Host.GroupChanged("", g.Center)
	} else if g.Center != self {
		h.logf("mesh: a member of the group whose center is %s (term %d)", shortID(g.Center), g.Term)
	}
}

func (h *peer) group() meshGroup {
	ms := h.Mesh
	ms.Mu.Lock()
	defer ms.Mu.Unlock()
	running := ms.Running != nil && *ms.Running
	if running && h.groupUnread {
		return meshGroup{}
	}
	var g meshGroup
	if ms.Group != nil {
		g = *ms.Group
	}
	if !running || g.Center == "" {
		g.Center = h.hubID()
	}
	return g
}

func (h *peer) groupUnreadLocked() bool { return h.groupUnread }

func (h *peer) centerID() string { return h.group().Center }

func (h *peer) isCenter() bool { return h.centerID() == h.hubID() }

func (h *peer) isMember() bool { return !h.isCenter() }

// Adopt a newer remote election and remember a failed durable write for the next refresh.
func (h *peer) adoptGroup(center string, term int64, why string) bool {
	return h.adoptPeerGroup(nil, meshGroup{Center: center, Term: term}, why)
}

func (h *peer) adoptPeerGroup(from *peerLink, proposal meshGroup, why string) bool {
	return h.adoptPeerGroupInstance(from, proposal, "", why)
}

func (h *peer) adoptPeerGroupInstance(from *peerLink, proposal meshGroup, proposalInstance, why string) bool {
	peerID := ""
	if from != nil {
		peerID = from.HubID
	}
	if fence := EvaluateDRFence(h.hubID(), h.Host.DRInstance(), h.group(), h.Host.DRSelfFenced(), peerID, proposal.Center, proposal.Term, proposalInstance); fence.Action() == DRFenceSelfFence {
		h.Host.EnterDRSelfFence(context.Background(), fence.LocalTerm(), fence.ObservedTerm(), fence.ObservedFrom(), fence.Reason())
		return false
	}
	if h.Host.DRSelfFenced() {
		return false
	}
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	if from != nil && !h.activePeer(from) {
		return false
	}
	_, changed, err := h.changeGroupLocked(proposal.Center, proposal.Term, false, why)
	if err != nil {
		if meshGroupNewer(proposal, h.pendingGroup) {
			h.pendingGroup = proposal
			h.pendingPeer, h.pendingCredential = "", ""
			if from != nil {
				h.pendingPeer, h.pendingCredential = from.HubID, from.Credential
			}
		}
		h.logf("mesh: adopt group: %v", err)
	}
	return changed
}

// setGroup selects a term greater than every term this hub has seen.
func (h *peer) setGroup(center string, atLeast int64, why string) (meshGroup, error) {
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	g, _, err := h.changeGroupLocked(center, atLeast, true, why)
	return g, err
}

func (h *peer) selectPairedGroupLocked(center string, term int64, why string) (meshGroup, error) {
	cur := h.group()
	g, _, err := h.changeGroupLocked(center, term, true, why)
	if err != nil {
		h.pendingLocal = meshGroup{Center: center, Term: term}
		if g.Center == center && g.Term > cur.Term {
			// The last peer is already gone. Serve locally while persistence retries.
			h.pendingLocal = g
			h.installGroup(cur, g, why)
		}
		h.logf("mesh: set group: %v", err)
	}
	return g, err
}

func (h *peer) proposeGroupLocked(cur, g meshGroup, promote bool) (meshGroup, error) {
	if h.Host.DRSelfFenced() {
		return cur, ErrDRSelfFenced
	}
	ms := h.Mesh
	if cur.Center == "" {
		return cur, errors.New("mesh: group has not been loaded")
	}
	if g.Center == "" || !promote && !meshGroupNewer(g, cur) {
		return cur, nil
	}
	if promote {
		ms.Mu.Lock()
		g.Term = max(g.Term, cur.Term, h.pendingGroup.Term)
		if ms.Records != nil {
			for _, r := range *ms.Records {
				g.Term = max(g.Term, r.Term)
			}
		}
		ms.Mu.Unlock()
		if g.Term == math.MaxInt64 {
			return cur, errors.New("mesh: group term exhausted")
		}
		g.Term++
	}
	return g, nil
}

func (h *peer) changeGroupLocked(center string, term int64, promote bool, why string) (meshGroup, bool, error) {
	cur := h.group()
	g, err := h.proposeGroupLocked(cur, meshGroup{Center: center, Term: term}, promote)
	if err != nil || g == cur {
		return cur, false, err
	}
	durable, err := h.persistElection(g, promote)
	if err != nil {
		return g, false, err
	}
	h.pendingLocal = meshGroup{}
	h.installGroup(cur, durable, why)
	return durable, true, nil
}

func (h *peer) persistElection(g meshGroup, promote bool) (meshGroup, error) {
	cs := h.centerStore()
	if cs == nil {
		return g, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if pg, ok := cs.(*db.DB); ok {
		return persistGroup(ctx, pg.QueryRow, h.hubID(), g, promote)
	}
	return g, cs.SaveMeshGroup(ctx, h.hubID(), g.Center, g.Term)
}

func (h *peer) installGroup(cur, next meshGroup, why string) {
	ms := h.Mesh
	ms.Mu.Lock()
	if ms.Group != nil {
		*ms.Group = next
	}
	ms.Mu.Unlock()
	if cur != next {
		h.logf("mesh: the center is now %s, term %d (%s)", h.hubLabel(next.Center), next.Term, why)
		h.Host.GroupChanged(cur.Center, next.Center)
	}
}

// Concurrent writers of one identity merge by term, then by bytewise center ID.
func persistGroup(ctx context.Context, queryRow func(context.Context, string, ...any) pgx.Row, self string, proposed meshGroup, promote bool) (meshGroup, error) {
	for {
		var winner meshGroup
		err := queryRow(ctx, `INSERT INTO mesh_group (hub_id, center, term) VALUES ($1, $2, $3)
			ON CONFLICT (hub_id) DO UPDATE SET
				center = CASE WHEN EXCLUDED.term > mesh_group.term THEN EXCLUDED.center
					WHEN EXCLUDED.term < mesh_group.term THEN mesh_group.center
					ELSE LEAST(EXCLUDED.center COLLATE "C", mesh_group.center COLLATE "C") END,
				term = GREATEST(EXCLUDED.term, mesh_group.term), updated_at = now()
			RETURNING center, term`, self, proposed.Center, proposed.Term).Scan(&winner.Center, &winner.Term)
		if err != nil || !promote || winner == proposed {
			return winner, err
		}
		if winner.Term == math.MaxInt64 {
			return winner, errors.New("mesh: group term exhausted")
		}
		proposed.Term = winner.Term + 1
	}
}

func (h *peer) viewReachable(id string) bool {
	v := h.Host.View()
	return v != nil && v.Reachable(id)
}

// Promoting a new center while the current center is unreachable requires confirmation.
func (h *peer) setCenter(ctx context.Context, target string, confirm bool) (meshGroup, error) {
	if h.Host.DRSelfFenced() {
		return h.group(), ErrDRSelfFenced
	}
	g := h.group()
	if target == "" {
		target = h.hubID()
	}
	if target == g.Center {
		return g, nil
	}
	if target != h.hubID() && !h.viewReachable(target) {
		return g, i18n.Err("hub-mesh_group.target_unreachable", i18n.Args{"id": shortID(target)})
	}
	if g.Center != h.hubID() && !h.viewReachable(g.Center) && !confirm {
		return g, errCenterOffline
	}
	next, err := h.setGroup(target, g.Term, "set as center in the admin page")
	if err != nil {
		return h.group(), fmt.Errorf("%w: %w", errMeshElection, err)
	}
	return next, nil
}

func (h *peer) leftGroup() {
	if h.Host.DRSelfFenced() {
		return
	}
	ms := h.Mesh
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	ms.Mu.Lock()
	alone := ms.Peers == nil || len(*ms.Peers) == 0
	ms.Mu.Unlock()
	if !alone {
		return
	}
	cur, remote := h.group(), h.pendingGroup
	term := max(remote.Term, h.pendingLocal.Term)
	h.pendingGroup = meshGroup{}
	if cur.Center != h.hubID() || meshGroupNewer(remote, cur) {
		_, _ = h.selectPairedGroupLocked(h.hubID(), term, "no other hub is paired")
	} else if h.pendingLocal.Center != h.hubID() {
		h.pendingLocal = meshGroup{}
	}
}

func (h *peer) retryGroup() {
	h.groupMu.Lock()
	defer h.groupMu.Unlock()
	if h.Host.DRSelfFenced() {
		return
	}
	if local := h.pendingLocal; local.Center != "" {
		cur := h.group()
		if cur.Center == "" {
			return
		}
		if cur != local {
			_, _ = h.selectPairedGroupLocked(local.Center, local.Term, "retrying pairing election")
			return
		}
		durable, err := h.persistElection(cur, cur.Center == h.hubID())
		if err != nil {
			return
		}
		h.pendingLocal = meshGroup{}
		h.installGroup(cur, durable, "retrying pairing election")
	}
	g := h.pendingGroup
	if g.Center == "" {
		return
	}
	if h.pendingPeer != "" {
		p, ok := h.pairedWith(h.pendingPeer)
		if !ok || p.CredentialID != h.pendingCredential {
			h.pendingGroup = meshGroup{}
			return
		}
	}
	if _, _, err := h.changeGroupLocked(g.Center, g.Term, false, "retrying a remote election"); err == nil {
		h.pendingGroup = meshGroup{}
	}
}
