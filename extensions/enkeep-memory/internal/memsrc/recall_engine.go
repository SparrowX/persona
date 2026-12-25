package memsrc

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// RecallTrace is the deterministic selection trace surfaced in warnings/tests.
type RecallTrace struct {
	Trigger       string
	Candidates    int
	AfterDedup    int
	Selected      int
	RuleOnly      bool
	ElapsedUS     int64
	RejectReasons map[string]int
}

// SelectRecall runs the pure-rule unified pipeline. It never performs model
// calls and is deterministic for a given index/session state. injected holds
// item ids (and "lineage:<key>" markers) already delivered to this session
// (gate 1).
func SelectRecall(req RecallRequest, idx *RecallIndex, injected map[string]struct{}, now time.Time) RecallResponse {
	start := time.Now()
	resp := RecallResponse{Items: []RecallItem{}, Warnings: []string{}}
	tr := &RecallTrace{Trigger: req.Trigger, RuleOnly: true, RejectReasons: map[string]int{}}
	if idx == nil {
		resp.Warnings = append(resp.Warnings, "recall_index_unavailable")
		tr.ElapsedUS = time.Since(start).Microseconds()
		resp.TraceID = recallTraceID(req, tr)
		return resp
	}

	trigger := req.Trigger
	if !ValidRecallTrigger(trigger) {
		trigger = RecallTriggerTurnOpen
	}
	req.Trigger = trigger

	// Gate 0: domain hard wall. Health never enters automatic recall; life
	// facts require the private owner space; work requests never pull life.
	eligible := filterRecallDomain(idx.ItemsView(), req)

	// Explicit expansion path (miss_retry by ids / catalog handle). It still
	// passes anti-repeat, dedup and the miss-retry byte cap.
	if trigger == RecallTriggerMissRetry && (len(req.ItemIDs) > 0 || strings.TrimSpace(req.CatalogHandle) != "") {
		candidates := expandRecallExplicit(req, eligible)
		candidates = filterInjected(candidates, req, injected, tr)
		candidates = dedupRecallItems(candidates, tr)
		items := arbitrateRecallBudget(candidates, recallTotalCap(RecallTriggerMissRetry, req.MaxBytes), req.TensionActive, false, tr)
		resp.Items = items
		resp.TotalBytes = sumRenderBytes(items)
		tr.Selected = len(items)
		tr.ElapsedUS = time.Since(start).Microseconds()
		resp.TraceID = recallTraceID(req, tr)
		return resp
	}

	var candidates []RecallItem
	switch trigger {
	case RecallTriggerToolError:
		candidates = selectToolErrorO1(req, idx, eligible, tr)
	case RecallTriggerPhaseShift:
		candidates = rankRecallCandidates(req, eligible, injected, 12, tr)
	case RecallTriggerMissRetry:
		candidates = rankRecallCandidates(req, eligible, injected, 24, tr)
	default: // turn_open
		candidates = rankRecallCandidates(req, eligible, injected, 24, tr)
	}

	tr.Candidates = len(candidates)

	// Gate 2: lineage + bigram cross-kind dedup.
	candidates = dedupRecallItems(candidates, tr)
	tr.AfterDedup = len(candidates)

	// Gate 1: session anti-repeat (exclude_ids plus the book).
	candidates = filterInjected(candidates, req, injected, tr)

	// Budget arbitration with per-kind quotas and tension downgrade.
	totalCap := recallTotalCap(trigger, req.MaxBytes)
	items := arbitrateRecallBudget(candidates, totalCap, req.TensionActive, trigger == RecallTriggerToolError, tr)

	// tool_error enforces the hard per-antidote 256 B ceiling unconditionally.
	if trigger == RecallTriggerToolError {
		items = capToolErrorItems(items)
	}

	resp.Items = items
	resp.TotalBytes = sumRenderBytes(items)
	tr.Selected = len(items)
	tr.ElapsedUS = time.Since(start).Microseconds()
	if tr.ElapsedUS > 5000 {
		resp.Warnings = append(resp.Warnings, "recall_rule_slow")
	}
	resp.TraceID = recallTraceID(req, tr)
	return resp
}

// recallTotalCap resolves the per-trigger dynamic total ceiling.
func recallTotalCap(trigger string, override int) int {
	capBytes := RecallDefaultTotalBytes
	switch trigger {
	case RecallTriggerPhaseShift:
		capBytes = RecallPhaseShiftTotalBytes
	case RecallTriggerMissRetry:
		capBytes = RecallMissRetryTotalBytes
	case RecallTriggerToolError:
		capBytes = RecallToolErrorItemMaxBytes
	}
	if override > 0 {
		if override > RecallDefaultTotalBytes {
			override = RecallDefaultTotalBytes
		}
		if override < 128 {
			override = 128
		}
		capBytes = override
	}
	return capBytes
}

func filterRecallDomain(items []RecallItem, req RecallRequest) []RecallItem {
	domain := strings.ToLower(strings.TrimSpace(req.Domain))
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		d := strings.ToLower(strings.TrimSpace(it.Domain))
		if d == WireDomainHealth {
			continue
		}
		if d == WireDomainLife && !req.IsOwnerPrivateSpace {
			continue
		}
		if domain == WireDomainWork && d == WireDomainLife {
			continue
		}
		out = append(out, it)
	}
	return out
}

// selectToolErrorO1 performs bounded O(1) inverted-index lookups and then
// applies the domain wall to every candidate before choosing the best one. It
// never falls back to fuzzy scanning.
func selectToolErrorO1(req RecallRequest, idx *RecallIndex, eligible []RecallItem, tr *RecallTrace) []RecallItem {
	scope := normalizeToolScope(req.ToolScopes)
	sig := NormalizeErrorSignature(req.ErrorSig)
	if scope == "" || sig == "" {
		return nil
	}
	if isBlacklistedToolScope(scope) {
		tr.RejectReasons["blacklisted_tool_scope"]++
		return nil
	}
	eligibleByID := make(map[string]RecallItem, len(eligible))
	for _, it := range eligible {
		eligibleByID[it.ID] = it
	}
	cands := idx.LookupToolErrorCandidates(scope, sig)
	var best RecallItem
	bestScore := -1
	found := false
	for _, hit := range cands {
		it, ok := eligibleByID[hit.ID]
		if !ok {
			continue // domain wall excluded this candidate
		}
		score := 0
		if it.Verified {
			score += 10
		}
		if it.Rank > best.Rank {
			score += it.Rank
		}
		if !found || score > bestScore {
			best, bestScore, found = it, score, true
		}
	}
	if !found {
		return nil
	}
	return []RecallItem{best}
}

// rankRecallCandidates applies deterministic rule scoring and returns at most
// limit candidates, sorted by score desc.
func rankRecallCandidates(req RecallRequest, items []RecallItem, injected map[string]struct{}, limit int, tr *RecallTrace) []RecallItem {
	wantKinds := normalizeKindFilter(req.Kinds)
	queryTerms := tokenizeRecallQuery(req.Query)
	taskType := strings.ToLower(strings.TrimSpace(req.TaskType))
	scopes := normalizeToolScopes(req.ToolScopes)
	entities := normalizeEntities(req.Entities)
	projects := normalizeEntities(req.Projects)

	type scored struct {
		it    RecallItem
		score int
	}
	rows := make([]scored, 0, len(items))
	for _, it := range items {
		if len(wantKinds) > 0 && !containsString(wantKinds, NormalizeRecallKind(it.Kind)) {
			continue
		}
		if isBlacklistedItem(it) {
			tr.RejectReasons["blacklisted_item"]++
			continue
		}
		s := ruleScore(it, taskType, queryTerms, scopes, entities, projects)
		if s <= 0 {
			continue
		}
		rows = append(rows, scored{it: it, score: s})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].score != rows[j].score {
			return rows[i].score > rows[j].score
		}
		if rows[i].it.Rank != rows[j].it.Rank {
			return rows[i].it.Rank > rows[j].it.Rank
		}
		return rows[i].it.ID < rows[j].it.ID
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	out := make([]RecallItem, 0, len(rows))
	for _, r := range rows {
		r.it.Score = r.score
		out = append(out, r.it)
	}
	return out
}

func ruleScore(it RecallItem, taskType string, queryTerms, scopes, entities, projects []string) int {
	s := it.Rank
	if it.Verified {
		s += 20
	}
	if it.Triggers != nil {
		if taskType != "" && containsString(normalizeList(it.Triggers.TaskTypes), taskType) {
			s += 60
		}
		if taskType != "" && strings.EqualFold(it.TaskType, taskType) {
			s += 50
		}
		for _, sc := range scopes {
			if scopeMatches(it, sc) {
				s += 55
			}
		}
		for _, ent := range entities {
			if triggerContains(it.Triggers.Entities, ent) || strings.Contains(strings.ToLower(it.Text), ent) {
				s += 35
			}
		}
	}
	// Project anchors live on SourceRef / triggers and must never dereference
	// a nil Triggers pointer.
	for _, p := range projects {
		if (it.Triggers != nil && triggerContains(it.Triggers.Entities, p)) ||
			strings.Contains(strings.ToLower(it.SourceRef), p) {
			s += 25
		}
	}
	if len(queryTerms) > 0 {
		triggerText := ""
		if it.Triggers != nil {
			triggerText = it.Triggers.Text()
		}
		hay := strings.ToLower(it.Text + " " + triggerText)
		hits := 0
		for _, t := range queryTerms {
			if len(t) >= 2 && strings.Contains(hay, t) {
				hits++
			}
		}
		s += hits * 8
	}
	switch NormalizeRecallKind(it.Kind) {
	case RecallKindWorkflowCard:
		s += 12
	case RecallKindToolPitfall:
		s += 10
	case RecallKindStanceTension:
		s += 6
	}
	return s
}

// dedupRecallItems applies lineage equality first, then bigram Jaccard. When a
// duplicate is found the higher-priority kind survives as the base; the kept
// bigram set and lineage index are refreshed so later comparisons use it.
func dedupRecallItems(items []RecallItem, tr *RecallTrace) []RecallItem {
	out := make([]RecallItem, 0, len(items))
	sets := make([]norm.BigramSet, 0, len(items))
	lineageSeen := map[string]int{}

	for _, it := range items {
		cur := norm.NewBigramSet(it.Text)
		lk := strings.TrimSpace(it.LineageKey)

		// Gate 2a: lineage key. The mapping is only ever written to an index
		// that exists in out (after append or after a bigram merge), never to a
		// pre-append len(out) that a later Gate 2b merge would leave stale.
		if lk != "" {
			if prior, ok := lineageSeen[lk]; ok {
				if recallKindPriority(it.Kind) > recallKindPriority(out[prior].Kind) {
					out[prior] = mergeRecallWinner(it, out[prior])
					sets[prior] = cur
				}
				tr.RejectReasons["dup_lineage"]++
				continue
			}
		}

		// Gate 2b: bigram Jaccard against kept items.
		dup := -1
		for j := range out {
			if norm.JaccardSetsAtLeast(cur, sets[j], RecallDedupJaccard) {
				dup = j
				break
			}
		}
		if dup >= 0 {
			if recallKindPriority(it.Kind) > recallKindPriority(out[dup].Kind) {
				out[dup] = mergeRecallWinner(it, out[dup])
				sets[dup] = cur
			}
			// Bind this lineage to the surviving index so a later item sharing
			// the key merges at the right place rather than a stale index.
			if lk != "" {
				if _, recorded := lineageSeen[lk]; !recorded {
					lineageSeen[lk] = dup
				}
			}
			tr.RejectReasons["dup_bigram"]++
			continue
		}
		out = append(out, it)
		sets = append(sets, cur)
		if lk != "" {
			lineageSeen[lk] = len(out) - 1
		}
	}
	return out
}

// mergeRecallWinner returns keep as the base and fills any missing richer
// fields from drop. The caller guarantees keep is the higher-priority item.
func mergeRecallWinner(keep, drop RecallItem) RecallItem {
	if len(drop.Steps) > len(keep.Steps) {
		keep.Steps = drop.Steps
	}
	if keep.ExpandBody == "" {
		keep.ExpandBody = drop.ExpandBody
	}
	if keep.LineageKey == "" {
		keep.LineageKey = drop.LineageKey
	}
	if keep.Triggers == nil {
		keep.Triggers = drop.Triggers
	}
	if keep.DoInstead == "" {
		keep.DoInstead = drop.DoInstead
	}
	return keep
}

// recallKindPriority decides which duplicate survives. Execution steps win
// for workflow questions; value forks keep stance; hard redlines live in the
// resident nucleus and are never in this dynamic pool.
func recallKindPriority(k string) int {
	switch NormalizeRecallKind(k) {
	case RecallKindWorkflowCard:
		return 5
	case RecallKindToolPitfall:
		return 4
	case RecallKindStanceTension:
		return 4
	case RecallKindRuleScoped:
		return 3
	case RecallKindEntityFact:
		return 2
	case RecallKindPersonProfile:
		return 2
	}
	return 1
}

func filterInjected(items []RecallItem, req RecallRequest, injected map[string]struct{}, tr *RecallTrace) []RecallItem {
	exclude := map[string]struct{}{}
	for _, id := range req.ExcludeIDs {
		exclude[strings.TrimSpace(id)] = struct{}{}
	}
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		if _, ok := exclude[it.ID]; ok {
			tr.RejectReasons["excluded_request"]++
			continue
		}
		if _, ok := injected[it.ID]; ok {
			tr.RejectReasons["repeat_session"]++
			continue
		}
		if it.LineageKey != "" {
			if _, ok := injected["lineage:"+it.LineageKey]; ok {
				tr.RejectReasons["repeat_lineage"]++
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

// arbitrateRecallBudget enforces per-kind quotas and the total byte ceiling.
func arbitrateRecallBudget(items []RecallItem, totalCap int, tensionActive, toolError bool, tr *RecallTrace) []RecallItem {
	if toolError {
		return items // single precise item; hard cap applied separately
	}
	quotas := map[string]struct {
		maxItems int
		maxBytes int
	}{
		RecallKindWorkflowCard:  {RecallWorkflowMaxItems, RecallWorkflowMaxBytes},
		RecallKindToolPitfall:   {2, RecallToolOpenMaxBytes},
		RecallKindStanceTension: {2, 600},
		RecallKindRuleScoped:    {2, RecallRuleScopedMaxBytes},
		RecallKindEntityFact:    {4, RecallEntityFactMaxBytes},
		RecallKindPersonProfile: {2, RecallPersonMaxBytes},
	}
	if tensionActive {
		quotas[RecallKindWorkflowCard] = struct {
			maxItems int
			maxBytes int
		}{RecallWorkflowTensionMaxItems, RecallWorkflowTensionMaxBytes}
	}

	usedKindBytes := map[string]int{}
	usedKindItems := map[string]int{}
	totalUsed := 0
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		k := NormalizeRecallKind(it.Kind)
		q := quotas[k]
		b := renderBytes(it)
		if q.maxItems > 0 && usedKindItems[k] >= q.maxItems {
			tr.RejectReasons["kind_item_quota"]++
			continue
		}
		if q.maxBytes > 0 && usedKindBytes[k]+b > q.maxBytes {
			tr.RejectReasons["kind_byte_quota"]++
			continue
		}
		if totalUsed+b > totalCap {
			tr.RejectReasons["total_byte_cap"]++
			continue
		}
		out = append(out, it)
		usedKindBytes[k] += b
		usedKindItems[k]++
		totalUsed += b
	}
	return out
}

// capToolErrorItems unconditionally guarantees every returned tool-error card
// renders within RecallToolErrorItemMaxBytes.
func capToolErrorItems(items []RecallItem) []RecallItem {
	out := make([]RecallItem, 0, len(items))
	for _, it := range items {
		out = append(out, capToolErrorItem(it))
	}
	return out
}

func capToolErrorItem(it RecallItem) RecallItem {
	const limit = RecallToolErrorItemMaxBytes
	it.Text = truncateBytes(it.Text, 120)
	if it.DoInstead != "" {
		doMax := limit - len(it.Text) - 4 // "Do: " allowance
		if doMax < 0 {
			doMax = 0
		}
		it.DoInstead = truncateBytes(it.DoInstead, doMax)
	}
	// Final hard safety net for any accounting edge.
	for renderBytes(it) > limit {
		if len(it.DoInstead) > 0 {
			it.DoInstead = truncateBytes(it.DoInstead, len(it.DoInstead)-1)
		} else {
			it.Text = truncateBytes(it.Text, len(it.Text)-1)
		}
	}
	return it
}

// expandRecallExplicit resolves explicit item ids and catalog handles. Handles
// may be an exact id/lineage key or a value-free bucket label
// (workflow task label, tool scope family, project slug, people/stance).
func expandRecallExplicit(req RecallRequest, items []RecallItem) []RecallItem {
	byID := map[string]RecallItem{}
	for _, it := range items {
		byID[it.ID] = it
	}
	var out []RecallItem
	seen := map[string]bool{}
	add := func(it RecallItem) {
		if seen[it.ID] {
			return
		}
		seen[it.ID] = true
		if it.ExpandBody != "" {
			it.Text = it.ExpandBody
		}
		out = append(out, it)
	}
	for _, id := range req.ItemIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if it, ok := byID[id]; ok {
			add(it)
			continue
		}
		for _, it := range items {
			if strings.EqualFold(it.LineageKey, id) {
				add(it)
				break
			}
		}
	}
	if h := strings.TrimSpace(req.CatalogHandle); h != "" {
		hn := strings.ToLower(h)
		for _, it := range items {
			if strings.EqualFold(it.ID, h) || strings.EqualFold(it.LineageKey, h) {
				add(it)
				continue
			}
			if catalogHandleMatches(it, hn) {
				add(it)
			}
		}
	}
	return out
}

// catalogHandleMatches reports whether a catalog handle names this item's
// bucket without exposing any slot value.
func catalogHandleMatches(it RecallItem, handleLower string) bool {
	switch NormalizeRecallKind(it.Kind) {
	case RecallKindWorkflowCard:
		tt := strings.ToLower(strings.TrimSpace(it.TaskType))
		if tt == "" && it.Triggers != nil && len(it.Triggers.TaskTypes) > 0 {
			tt = strings.ToLower(it.Triggers.TaskTypes[0])
		}
		if tt == handleLower || catalogTaskLabel(tt) == handleLower {
			return true
		}
	case RecallKindToolPitfall:
		if it.Triggers != nil {
			for _, sc := range it.Triggers.ToolScopes {
				ns := strings.ToLower(strings.TrimSpace(sc))
				if ns == handleLower || scopeFamily(ns) == handleLower {
					return true
				}
			}
		}
	case RecallKindStanceTension:
		switch handleLower {
		case "stance", "verified-stance", "stance_tension", "tension", "deliberation":
			return true
		}
	case RecallKindEntityFact:
		if it.Triggers != nil {
			for _, e := range it.Triggers.Entities {
				e = strings.ToLower(strings.TrimSpace(e))
				if e == handleLower || strings.HasSuffix(e, ":"+handleLower) {
					return true
				}
			}
		}
	case RecallKindPersonProfile:
		switch handleLower {
		case "people", "person", "key-people", "self-profile", "profile", "person_profile":
			return true
		}
	}
	return false
}

// ---- byte / identity helpers ----

func (t *RecallTriggers) Text() string {
	if t == nil {
		return ""
	}
	parts := append(append([]string{}, t.TaskTypes...), t.ToolScopes...)
	parts = append(parts, t.ErrorSigs...)
	parts = append(parts, t.Entities...)
	parts = append(parts, t.TaskHint)
	return strings.Join(parts, " ")
}

func renderBytes(it RecallItem) int {
	// The compact one-line Text already carries the rendered steps/warning
	// chain for workflow cards; count Text plus the separate antidote field.
	n := len(it.Text)
	if it.Kind == RecallKindToolPitfall && it.DoInstead != "" {
		n += len(it.DoInstead) + 4 // "Do: " prefix allowance
	}
	return n
}

func sumRenderBytes(items []RecallItem) int {
	n := 0
	for _, it := range items {
		n += renderBytes(it)
	}
	return n
}

// RenderRecallItemBytes exports the arbitration byte accounting for session
// budget bookkeeping in the RPC layer.
func RenderRecallItemBytes(it RecallItem) int { return renderBytes(it) }

func recallTraceID(req RecallRequest, tr *RecallTrace) string {
	h := sha256.New()
	h.Write([]byte(req.SessionID))
	h.Write([]byte{0})
	h.Write([]byte(req.Trigger))
	h.Write([]byte{0})
	h.Write([]byte(req.Query))
	h.Write([]byte{0})
	h.Write([]byte(req.ErrorSig))
	h.Write([]byte{0})
	h.Write([]byte(tr.Trigger))
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(tr.Candidates)))
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(tr.Selected)))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func tokenizeRecallQuery(q string) []string {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return nil
	}
	var terms []string
	var ascii strings.Builder
	flush := func() {
		if ascii.Len() >= 2 {
			terms = append(terms, ascii.String())
		}
		ascii.Reset()
	}
	var cjk []rune
	flushCJK := func() {
		if len(cjk) >= 2 {
			for i := 0; i+1 < len(cjk) && i < 24; i++ {
				terms = append(terms, string(cjk[i:i+2]))
			}
		}
		cjk = nil
	}
	for _, r := range q {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			if len(cjk) > 0 {
				flushCJK()
			}
			ascii.WriteRune(r)
		case r >= 0x4e00 && r <= 0x9fff:
			flush()
			cjk = append(cjk, r)
		default:
			flush()
			flushCJK()
		}
	}
	flush()
	flushCJK()
	if len(terms) > 32 {
		terms = terms[:32]
	}
	return terms
}

func normalizeKindFilter(kinds []string) []string {
	var out []string
	for _, k := range kinds {
		nk := NormalizeRecallKind(k)
		if ValidRecallKind(nk) {
			out = append(out, nk)
		}
	}
	return out
}

func normalizeToolScopes(in []string) []string {
	var out []string
	for _, s := range in {
		if n := normalizeToolScope([]string{s}); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func normalizeToolScope(in []string) string {
	if len(in) == 0 {
		return ""
	}
	s := strings.ToLower(strings.TrimSpace(in[0]))
	s = strings.TrimPrefix(s, "tool:")
	return s
}

func normalizeEntities(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, e := range in {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	return out
}

func normalizeList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func scopeMatches(it RecallItem, scope string) bool {
	if scope == "" || it.Triggers == nil {
		return false
	}
	for _, s := range it.Triggers.ToolScopes {
		ns := strings.ToLower(strings.TrimSpace(s))
		if ns == "" {
			continue
		}
		if ns == scope {
			return true
		}
		if strings.HasPrefix(scope, ns) || strings.HasPrefix(ns, scope) {
			return true
		}
	}
	return false
}

func triggerContains(list []string, want string) bool {
	if want == "" {
		return false
	}
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), want) {
			return true
		}
	}
	return false
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// IsBlacklistedToolScope is the exported scope gate for adapters outside the
// memsrc package (e.g. the root state->source adapter).
func IsBlacklistedToolScope(scope string) bool { return isBlacklistedToolScope(scope) }

// isBlacklistedToolScope rejects Persona's own MCP tool protocol/parameter
// errors and bare scopes without a tool name.
func isBlacklistedToolScope(scope string) bool {
	s := strings.ToLower(strings.TrimSpace(scope))
	if s == "" {
		return true
	}
	if strings.HasPrefix(s, "mcp:persona") || strings.Contains(s, "mcp:persona") {
		return true
	}
	for _, fam := range []string{"cli:", "host:", "shell:", "runtime:"} {
		if strings.HasPrefix(s, fam) && len(s) > len(fam) {
			return false
		}
	}
	return true
}

func isBlacklistedItem(it RecallItem) bool {
	if NormalizeRecallKind(it.Kind) != RecallKindToolPitfall {
		return false
	}
	if it.Triggers == nil || len(it.Triggers.ToolScopes) == 0 {
		return true
	}
	for _, s := range it.Triggers.ToolScopes {
		if !isBlacklistedToolScope(s) {
			return false
		}
	}
	return true
}

// truncateBytes truncates on a UTF-8 boundary. For max <= 3 it returns a
// hard cut without an ellipsis so the result never exceeds max.
func truncateBytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	if max <= 3 {
		// Return the longest valid UTF-8 prefix so a multi-byte rune is never
		// split into an invalid sequence.
		n := 0
		for _, r := range s {
			rb := len(string(r))
			if n+rb > max {
				break
			}
			n += rb
		}
		return s[:n]
	}
	max -= 3
	for max > 0 && s[max]&0xC0 == 0x80 {
		max--
	}
	return s[:max] + "..."
}
