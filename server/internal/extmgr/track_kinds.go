package extmgr

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

// DomainTrackKinds returns the enabled extensions' declarative track kinds.
// The assistant validates their configurations before applying them. Disabled
// and removed contributions disappear without deleting any track records.
func (h *Manager) DomainTrackKinds(ctx context.Context) ([]extension.TrackKindItem, error) {
	var out []extension.TrackKindItem
	for _, k := range h.domainTrackKinds() {
		out = append(out, k.TrackKindItem)
	}
	return out, nil
}

// domainTrackKind is a contributed kind with the extension that contributes it: the hub's word, never the manifest's
// (TrackKindItem takes no such field), so the assistant can tell the conversations that kind's own extension opens in
// one of its spaces from those any other extension opens (assistant/track_space_md.go spaceStateRefusal).
type domainTrackKind struct {
	extension.TrackKindItem
	Extension string `json:"extension"`
	// Installation is the live installation generation the host pins when a track is created from this kind. A
	// reinstall of the same public id gets a different value and cannot inherit the space.
	Installation string `json:"installation,omitempty"`
}

func (h *Manager) domainTrackKinds() []domainTrackKind {
	if h.extensions == nil || h.extensions.reg == nil {
		return nil
	}
	var out []domainTrackKind
	for _, p := range h.extensions.reg.List() {
		if p.Record.Enabled && p.Problem == "" && p.Manifest != nil {
			installation := ""
			if !p.Record.InstalledAt.IsZero() {
				installation = db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt)
			}
			for _, item := range p.Manifest.TrackKinds() {
				out = append(out, domainTrackKind{TrackKindItem: item, Extension: p.Record.ID, Installation: installation})
			}
		}
	}
	return out
}

// DomainTrackKindsJSON is the small in-process seam used by the assistant: each kind with the extension that
// contributes it.
func (h *Manager) DomainTrackKindsJSON(context.Context) (json.RawMessage, error) {
	if !h.startedNow() {
		return nil, errAssistantOffline
	}
	return json.Marshal(h.domainTrackKinds())
}

// recordInstallationMatches verifies the binding names the exact enabled runtime and its current installation
// generation. Reinstalling the same logical id changes the scope and cannot inherit a space.
func recordInstallationMatches(record extension.Record, binding exttools.SpaceBinding) bool {
	if !binding.Valid() || record.ID != binding.Extension() || !record.Enabled || record.InstalledAt.IsZero() {
		return false
	}
	return db.ExtensionInstallationScope(record.StorageKey(), record.InstalledAt) == binding.Installation()
}

// spaceRecordAllows is the manager's single authoritative space-binding decision. The expected installation scope
// contains the stable storage identity and the exact installation generation, so uninstall/reinstall, a renamed
// package, a disabled or unhealthy runtime, a revoked spaces grant, or a removed/disabled kind fails closed.
func spaceRecordAllows(record extension.Record, binding exttools.SpaceBinding) bool {
	return recordInstallationMatches(record, binding) &&
		slices.Contains(record.Granted.Hub, extension.ScopeSpaces)
}

// hostSpaceTool reports whether the composition's domain policy binds this tool to a host-managed builtin space.
func (h *Manager) hostSpaceTool(t offeredTool) bool {
	return h.opts.HostSpaceBound != nil && t.ext != nil &&
		h.opts.HostSpaceBound(t.ext.Record.ID, string(t.item.ID))
}

// hostSpaceAllows verifies the live installation generation and delegates the domain-specific claim and caller
// decision to the composition policy. It deliberately does not require the generic spaces grant: a builtin Health
// space predates the extension and is bound by the Manager from the claimed stable identity.
func (h *Manager) hostSpaceAllows(ctx context.Context, t offeredTool, call exttools.SpaceCall, binding exttools.SpaceBinding) bool {
	if !h.hostSpaceTool(t) || !recordInstallationMatches(t.ext.Record, binding) || h.opts.HostSpaceAdmit == nil {
		return false
	}
	return h.opts.HostSpaceAdmit(ctx, t.ext.Record.ID, string(t.item.ID), call, binding)
}

// InstallationScope returns the current generation scope for an enabled extension (storage identity + installed
// microsecond), used by the assistant to synthesize a builtin-space binding. False when no live exact install.
func (h *Manager) InstallationScope(extensionID string) (string, bool) {
	if h.extensions == nil || h.extensions.reg == nil {
		return "", false
	}
	p := h.extensions.reg.SnapshotExact(extensionID)
	if p == nil || !p.Record.Enabled || p.Record.InstalledAt.IsZero() {
		return "", false
	}
	return db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt), true
}

func (h *Manager) verifiedSpaceExtension(binding exttools.SpaceBinding) (*extension.Extension, bool) {
	if h.extensions == nil || h.extensions.reg == nil || !binding.Valid() {
		return nil, false
	}
	p := h.extensions.reg.SnapshotExact(binding.Extension())
	if p == nil || p.Problem != "" || p.Manifest == nil || !spaceOfferAllows(offeredTool{ext: p}, binding) {
		return nil, false
	}
	return p, true
}

// VerifySpaceExtension verifies a host session action against the space's pinned installation.
func (h *Manager) VerifySpaceExtension(_ context.Context, binding exttools.SpaceBinding) bool {
	_, ok := h.verifiedSpaceExtension(binding)
	return ok
}

// ToolOffers resolves every tool offered to assistant conversations once, for a caller that decides a whole list.
// Offer resolution applies the contribution switch, shadowing and memory-source exclusions as every other call.
func (h *Manager) ToolOffers() exttools.Offers {
	out := exttools.Offers{}
	for _, t := range h.offeredTools(context.Background()) {
		spaceBound := len(t.ext.Manifest.TrackKinds()) > 0 || h.hostSpaceTool(t)
		out[string(t.item.ID)] = exttools.NewOffer(t.item.Access, spaceBound,
			func(ctx context.Context, call exttools.SpaceCall, binding exttools.SpaceBinding) bool {
				return spaceOfferAllows(t, binding) || h.hostSpaceAllows(ctx, t, call, binding)
			})
	}
	return out
}

func spaceOfferAllows(t offeredTool, binding exttools.SpaceBinding) bool {
	return t.ext != nil && spaceRecordAllows(t.ext.Record, binding) &&
		slices.ContainsFunc(t.ext.Manifest.TrackKinds(), func(item extension.TrackKindItem) bool {
			return item.ID == binding.Kind()
		})
}
