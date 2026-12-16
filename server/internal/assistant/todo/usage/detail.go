package usage

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// requests is local to ONE task. A linked session may also belong to a different task in this batch.
// Merge into copies so a refresh or another reader can never change a cached session. Stable link order
// decides who gets credit for shared history, including copies from another machine.
func requests(keys []sessionKey, data map[sessionKey]sample) [][]proto.SessionUsageRow {
	out := make([][]proto.SessionUsageRow, len(keys))
	seen := make(map[string]*proto.SessionUsageRow)
	for i, k := range keys {
		session := data[k].snapshot
		if !session.Found {
			continue
		}
		out[i] = make([]proto.SessionUsageRow, 0, len(session.Rows))
		for _, r := range session.Rows {
			if r.ID != "" {
				if prev := seen[r.ID]; prev != nil {
					prev.MergeCopy(r)
					continue
				}
			}
			out[i] = append(out[i], r)
			if r.ID != "" {
				seen[r.ID] = &out[i][len(out[i])-1]
			}
		}
	}
	return out
}

func (b book) detail(id string, links taskLinks, data map[sessionKey]sample) assistantwire.TodoUsageDetail {
	keys := slices.SortedFunc(maps.Keys(links), func(a, b sessionKey) int {
		return cmp.Or(cmp.Compare(a.machine, b.machine), cmp.Compare(a.session, b.session))
	})
	d := assistantwire.TodoUsageDetail{TodoID: wireids.TodoID(id), Sessions: make([]assistantwire.TodoUsageSession, len(keys)), Models: []assistantwire.TodoUsageModel{}}
	d.Summary.Sessions = int64(len(keys))
	models := make(map[tier]int)
	for i, rows := range requests(keys, data) {
		key := keys[i]
		item := data[key]
		s := &d.Sessions[i]
		s.MachineID, s.SessionID, s.Title = key.machine, key.session, links[key]
		s.Found, s.Agent, s.Stale = item.snapshot.Found, item.snapshot.Agent, item.stale
		s.Subagents = []assistantwire.TodoUsageSubagent{}
		if s.Found {
			d.Summary.Found++
		}
		d.Summary.Stale = d.Summary.Stale || s.Stale
		subs := make(map[assistantwire.TodoUsageSubagentID]int)
		for _, r := range rows {
			r.CacheWrite1h = min(r.CacheWrite1h, r.CacheWrite)
			t := tier{strings.TrimSpace(r.Model), r.Fast}
			p := b.price(t)
			usd, source := p.estimate(r.TokenUsage)
			if source == assistantwire.TodoUsagePriceSourceOverride {
				d.Summary.Custom = true
			}
			add(&d.Summary.Usage, r.TokenUsage, usd, source)
			add(&s.Usage, r.TokenUsage, usd, source)
			if sub := assistantwire.TodoUsageSubagentID(r.Subagent); sub != "" {
				j, ok := subs[sub]
				if !ok {
					j = len(s.Subagents)
					subs[sub] = j
					s.Subagents = append(s.Subagents, assistantwire.TodoUsageSubagent{ID: sub})
				}
				add(&s.Subagents[j].Usage, r.TokenUsage, usd, source)
			}
			j, ok := models[t]
			if !ok {
				j = len(d.Models)
				models[t] = j
				d.Models = append(d.Models, assistantwire.TodoUsageModel{Model: t.model, Fast: t.fast, PriceSource: source})
			}
			if source == assistantwire.TodoUsagePriceSourceUnpriced {
				d.Models[j].PriceSource = source
			}
			add(&d.Models[j].Usage, r.TokenUsage, usd, source)
		}
	}
	d.Summary.Partial = d.Summary.Found < d.Summary.Sessions
	if d.Summary.Partial {
		d.Summary.Usage.Usd = nil
	}
	return d
}
