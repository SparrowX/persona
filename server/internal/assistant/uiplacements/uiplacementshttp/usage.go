package uiplacementshttp

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/usage"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// WithUsagePool selects the Manager's background pool without importing its storage implementation.
func WithUsagePool(background func(context.Context) context.Context) RouteOption {
	return func(h *handler) { h.usagePool = background }
}

const maxUsageBuckets = 64

func (h handler) serveUsage(out http.ResponseWriter, r *http.Request, owner w.UIPlacementOwnerRef, st Store) {
	db, ok := st.(usage.Database)
	if !ok {
		unavailable(out)
		return
	}
	ctx := r.Context()
	if r.Method == http.MethodPost && h.usagePool != nil {
		ctx = h.usagePool(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	invalid := func() { reject(out, w.UIPlacementRejection{Code: w.UIPlacementRejectCodeInvalidOperation}) }
	if r.URL.RawQuery != "" {
		invalid()
		return
	}
	var policy w.UIPlacementUsagePolicy
	var err error
	// ServeMux's GET pattern also matches HEAD with r.Method == HEAD; treat it as the read path so a
	// HEAD carrying a policy body can never reach the PATCH/DELETE change branch.
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		policy, err = usage.Policy(ctx, db, owner)
	} else {
		raw, readErr := io.ReadAll(http.MaxBytesReader(out, r.Body, w.UIPlacementBodyMax))
		if readErr != nil {
			reqbody.WriteErr(out, readErr, readErr)
			return
		}
		if r.Method == http.MethodPost {
			var batch w.UIPlacementUsageBatch
			if jsonv2.Unmarshal(raw, &batch, jsonv2.RejectUnknownMembers(true)) != nil || len(batch.Buckets) == 0 || len(batch.Buckets) > maxUsageBuckets || batch.Generation < 1 {
				invalid()
				return
			}
			if batch.Owner != owner {
				reject(out, w.UIPlacementRejection{Code: w.UIPlacementRejectCodeOwnerMismatch})
				return
			}
			rec := h.composerSlots
			if owner.Kind == w.UIPlacementOwnerKindAssistantPrivate {
				rec, err = privateRecommendation(ctx, st)
				if err != nil {
					unavailable(out)
					return
				}
			}
			batch.Buckets, err = acceptedUsage(owner, rec, batch.Buckets, time.Now())
			if err != nil {
				unavailable(out)
				return
			}
			if len(batch.Buckets) == 0 {
				invalid()
				return
			}
			err = usage.Record(ctx, db, batch)
			if err == nil {
				out.WriteHeader(http.StatusNoContent)
				return
			}
		} else {
			var request w.UIPlacementUsagePolicy
			var fields map[string]json.RawMessage
			if jsonv2.Unmarshal(raw, &request, jsonv2.RejectUnknownMembers(true)) != nil || request.Generation < 1 ||
				json.Unmarshal(raw, &fields) != nil || (string(fields["enabled"]) != "true" && string(fields["enabled"]) != "false") {
				invalid()
				return
			}
			if request.Owner != owner {
				reject(out, w.UIPlacementRejection{Code: w.UIPlacementRejectCodeOwnerMismatch})
				return
			}
			policy, err = usage.Change(ctx, db, request, r.Method == http.MethodDelete)
		}
	}
	if errors.Is(err, usage.ErrStale) {
		reject(out, w.UIPlacementRejection{Code: w.UIPlacementRejectCodeRevisionConflict, Reread: true})
		return
	}
	if err != nil {
		unavailable(out)
		return
	}
	apierr.WriteJSON(out, policy)
}

// Only the Web hosts ship collection in this capability. Never charge an inherited layer.
func usageScope(scope w.UIPlacementScope) bool {
	return scope == "web:compact" || scope == "web:regular"
}

// Project the full recommendation. Entries on an old, unadopted layout can still be used.
func usageTargets(owner w.UIPlacementOwnerRef, rec w.UIPlacementRecommendation, scope w.UIPlacementScope) (map[w.UIPlacementTarget]bool, error) {
	record, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, owner, "usage", rec.Baseline)
	if err != nil {
		return nil, err
	}
	record.EntryPresentation = owner.Kind == w.UIPlacementOwnerKindHubPublic
	record.ComposerSlots = record.EntryPresentation
	buckets, err := uiplacementsadapt.Project(record, rec, scope)
	if err != nil {
		return nil, err
	}
	targets := make(map[w.UIPlacementTarget]bool)
	for _, bucket := range buckets {
		bucket.Scope = scope
		for _, entry := range hosted(bucket) {
			targets[w.UIPlacementTarget{Scope: scope, RegionID: bucket.RegionID, ID: entry.ID}] = true
		}
	}
	return targets, nil
}

func acceptedUsage(owner w.UIPlacementOwnerRef, rec w.UIPlacementRecommendation, buckets []w.UIPlacementUsageBucket, now time.Time) ([]w.UIPlacementUsageBucket, error) {
	today, yesterday := now.UTC().Format(time.DateOnly), now.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	byScope := make(map[w.UIPlacementScope]map[w.UIPlacementTarget]bool)
	accepted := buckets[:0]
	for _, b := range buckets {
		if !usageScope(b.Scope) || (b.Day != today && b.Day != yesterday) ||
			b.Direct < 0 || b.Direct > 65535 || b.Overflow < 0 || b.Overflow > 65535 || b.Direct+b.Overflow == 0 {
			continue
		}
		if b.RegionID == "core/composer.status-bar" {
			b.RegionID = "core/composer.actions"
		}
		if _, ok := byScope[b.Scope]; !ok {
			targets, err := usageTargets(owner, rec, b.Scope)
			if err != nil {
				return nil, err
			}
			byScope[b.Scope] = targets
		}
		if byScope[b.Scope][w.UIPlacementTarget{Scope: b.Scope, RegionID: b.RegionID, ID: b.ID}] {
			accepted = append(accepted, b)
		}
	}
	return accepted, nil
}
