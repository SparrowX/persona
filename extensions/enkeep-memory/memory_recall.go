package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

// recallSessionState is the process-local per-session anti-repeat book. It stores
// only item ids/lineage markers and byte counters, never conversation text.
type recallSessionState struct {
	mu             sync.Mutex
	injected       map[string]struct{}
	order          []string // FIFO item ids for per-session cap eviction
	toolErrorBytes int
	lastSeen       time.Time
}

const (
	recallMaxSessions           = 256
	recallSessionTTL            = 30 * time.Minute
	recallMaxInjectedPerSession = 512
	recallFeedbackFileName      = "recall-feedback.jsonl"
	recallFeedbackMaxBytes      = 256 << 10 // rotate guard for the append-only closure log
	recallFeedbackEventLimit    = 4096
)

func newRecallSessionState(now time.Time) *recallSessionState {
	return &recallSessionState{injected: map[string]struct{}{}, lastSeen: now}
}

// recallSessionFor returns the session book, sweeping expired sessions and
// evicting the least-recently-seen session when the registry is full. It never
// randomly deletes an active session.
func (a *app) recallSessionFor(id string) *recallSessionState {
	if id == "" {
		// Empty session ids are not persisted across calls; return an ephemeral book.
		return newRecallSessionState(time.Now())
	}
	a.recallSessMu.Lock()
	defer a.recallSessMu.Unlock()
	if a.recallSess == nil {
		a.recallSess = map[string]*recallSessionState{}
	}
	now := time.Now()
	for k, s := range a.recallSess {
		if now.Sub(s.lastSeen) > recallSessionTTL {
			delete(a.recallSess, k)
		}
	}
	if s, ok := a.recallSess[id]; ok {
		s.lastSeen = now
		return s
	}
	cap := a.recallMaxSessions
	if cap <= 0 {
		cap = recallMaxSessions
	}
	if len(a.recallSess) >= cap {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, s := range a.recallSess {
			if first || s.lastSeen.Before(oldest) {
				oldestKey, oldest, first = k, s.lastSeen, false
			}
		}
		delete(a.recallSess, oldestKey)
	}
	s := newRecallSessionState(now)
	a.recallSess[id] = s
	return s
}

// commitLocked records delivered ids and lineage markers and enforces the
// per-session injected-key cap. Both item ids and "lineage:<key>" markers go
// through one FIFO queue so every map key is bounded and a lineage marker can
// never outlive the cap as a permanent block. Caller holds book.mu.
func (s *recallSessionState) commitLocked(items []memsrc.RecallItem, trigger string) {
	addKey := func(k string) {
		if k == "" {
			return
		}
		if _, exists := s.injected[k]; exists {
			return
		}
		s.injected[k] = struct{}{}
		s.order = append(s.order, k)
	}
	for _, it := range items {
		addKey(it.ID)
		if it.LineageKey != "" {
			addKey("lineage:" + it.LineageKey)
		}
		if trigger == memsrc.RecallTriggerToolError {
			s.toolErrorBytes += memsrc.RenderRecallItemBytes(it)
		}
	}
	for len(s.order) > recallMaxInjectedPerSession {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.injected, oldest)
	}
}

// memoryRecall handles the read-only memory.recall method. It is pure-rule on
// the hot projection: no model call, deterministic, far below the first-token
// budget. An optional async light-model refiner is intentionally not wired in
// this slice (capacity confirmation is pending); see recall_refine.go.
func (a *app) memoryRecall(ctx context.Context, raw json.RawMessage) (any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	var req memsrc.RecallRequest
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: "invalid memory.recall parameters: " + err.Error()}
	}
	if req.Contribution != memorySourceID {
		return nil, ext.NoContribution(req.Contribution)
	}
	req.Trigger = strings.TrimSpace(req.Trigger)
	if !memsrc.ValidRecallTrigger(req.Trigger) {
		return nil, &ext.Error{Code: "invalid", Message: "trigger must be one of turn_open|phase_shift|tool_error|miss_retry"}
	}
	if len(req.SessionID) > 128 {
		return nil, &ext.Error{Code: "invalid", Message: "session_id at most 128 bytes"}
	}
	if len(req.Query) > 1024 {
		return nil, &ext.Error{Code: "invalid", Message: "query at most 1024 bytes"}
	}
	if len(req.ToolScopes) > 8 || len(req.Kinds) > 8 || len(req.ItemIDs) > 16 || len(req.ExcludeIDs) > 64 {
		return nil, &ext.Error{Code: "invalid", Message: "too many recall list items"}
	}
	if req.MaxBytes != 0 && (req.MaxBytes < 128 || req.MaxBytes > memsrc.RecallDefaultTotalBytes) {
		return nil, &ext.Error{Code: "invalid", Message: "max_bytes out of range"}
	}

	idx := a.recallIndex.Load()
	if idx == nil {
		// Lazy bounded build from the current published snapshot so the method
		// works before the first Publish worker run.
		idx = a.buildRecallIndexFromSnapshot()
		if idx != nil {
			a.recallIndex.Store(idx)
		}
	}
	if idx == nil {
		return &memsrc.RecallResponse{Items: []memsrc.RecallItem{}, Warnings: []string{"recall_not_ready"}}, nil
	}

	book := a.recallSessionFor(req.SessionID)

	// Hold the session lock across selection, the cumulative tool-error cap
	// check and commit so concurrent same-session calls cannot race the
	// anti-repeat / byte accounting. Selection is pure CPU (<5ms).
	book.mu.Lock()
	var resp memsrc.RecallResponse
	capBlocked := false
	if req.Trigger == memsrc.RecallTriggerToolError && book.toolErrorBytes >= memsrc.RecallToolErrorSessionMaxBytes {
		capBlocked = true
	} else {
		resp = memsrc.SelectRecall(req, idx, book.injected, time.Now())
		if req.Trigger == memsrc.RecallTriggerToolError && resp.TotalBytes > 0 &&
			book.toolErrorBytes+resp.TotalBytes > memsrc.RecallToolErrorSessionMaxBytes {
			resp.Items = []memsrc.RecallItem{}
			resp.TotalBytes = 0
			resp.Warnings = append(resp.Warnings, "tool_error_session_cap")
		} else if len(resp.Items) > 0 {
			book.commitLocked(resp.Items, req.Trigger)
		}
	}
	book.mu.Unlock()

	if capBlocked {
		resp = memsrc.RecallResponse{
			Items:    []memsrc.RecallItem{},
			Warnings: []string{"tool_error_session_cap"},
		}
	}

	// Miss-recall closure: record a content-free feedback event. No raw utterance
	// is stored; only a session hash, trigger, task type and item/handle hint.
	// File IO happens outside the session lock.
	if req.Trigger == memsrc.RecallTriggerMissRetry {
		fb := a.newRecallFeedback(req, resp)
		resp.Feedback = &fb
		a.appendRecallFeedback(fb)
	}

	return &resp, nil
}

func (a *app) newRecallFeedback(req memsrc.RecallRequest, resp memsrc.RecallResponse) memsrc.RecallFeedback {
	h := sha256.Sum256([]byte(req.SessionID))
	injected := make([]string, 0, len(resp.Items))
	for _, it := range resp.Items {
		injected = append(injected, it.ID)
	}
	missed := strings.TrimSpace(req.CatalogHandle)
	if missed == "" && len(req.ItemIDs) > 0 {
		missed = strings.TrimSpace(req.ItemIDs[0])
	}
	return memsrc.RecallFeedback{
		SessionHash:   hex.EncodeToString(h[:])[:16],
		Trigger:       req.Trigger,
		TaskType:      strings.TrimSpace(req.TaskType),
		MissedItemID:  missed,
		CatalogHandle: strings.TrimSpace(req.CatalogHandle),
		InjectedIDs:   injected,
		Kind:          "miss_report",
		Day:           time.Now().Format("2006-01-02"),
	}
}

// buildRecallIndexFromSnapshot projects the current published state through the
// six read-only gates. It never mutates the state or cold layer.
func (a *app) buildRecallIndexFromSnapshot() *memsrc.RecallIndex {
	if a == nil || a.c == nil || a.c.Live == nil {
		return nil
	}
	snap := a.c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		return nil
	}
	st := a.effectiveState(snap.State)
	return BuildRecallIndexFromState(st, a.sharedRejectedLineages(), memsrc.DefaultRecallIndexOptions())
}

// rebuildRecallIndexAfterPublish swaps a fresh bounded index. Called from the
// publish worker (off the store lock); failures leave the previous index.
func (a *app) rebuildRecallIndexAfterPublish(st *store.State) {
	if st == nil {
		return
	}
	idx := BuildRecallIndexFromState(st, a.sharedRejectedLineages(), memsrc.DefaultRecallIndexOptions())
	if idx != nil {
		a.recallIndex.Store(idx)
	}
}

// recallFeedbackSink serializes append-only, privacy-minimized feedback events.
type recallFeedbackSink struct {
	mu     sync.Mutex
	path   string
	bytes  int64
	events int
}

func (a *app) appendRecallFeedback(fb memsrc.RecallFeedback) {
	if a == nil || a.readOnly || a.dataDir == "" {
		return
	}
	a.recallFBmu.Lock()
	if a.recallFB == nil {
		a.recallFB = newRecallFeedbackSink(filepath.Join(a.dataDir, recallFeedbackFileName))
	}
	s := a.recallFB
	a.recallFBmu.Unlock()
	s.append(fb)
}

// newRecallFeedbackSink opens the append-only closure log and accounts for its
// existing size/event count so the rotation bounds are correct across restarts.
func newRecallFeedbackSink(path string) *recallFeedbackSink {
	s := &recallFeedbackSink{path: path}
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		s.bytes = info.Size()
		if data, err := os.ReadFile(path); err == nil {
			for _, b := range data {
				if b == '\n' {
					s.events++
				}
			}
		}
	}
	return s
}

func (s *recallFeedbackSink) append(fb memsrc.RecallFeedback) {
	if s == nil || s.path == "" {
		return
	}
	b, err := json.Marshal(fb)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.events >= recallFeedbackEventLimit || s.bytes >= recallFeedbackMaxBytes {
		// Rotate once: start a fresh log rather than growing unbounded.
		_ = os.Rename(s.path, s.path+".1")
		s.bytes = 0
		s.events = 0
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	n, _ := f.Write(append(b, '\n'))
	s.bytes += int64(n)
	s.events++
}

// ---- state -> RecallSource adapter ----

// BuildRecallIndexFromState is the thin adapter from the curated store state to
// the gate-driven projection. It is exported for tests and the publish worker.
func BuildRecallIndexFromState(st *store.State, tombstones []entry.LineageTombstone, opts memsrc.RecallIndexOptions) *memsrc.RecallIndex {
	if st == nil {
		return memsrc.BuildRecallIndex(nil, opts)
	}
	sources := make([]memsrc.RecallSource, 0, len(st.Entries))
	for _, e := range st.Entries {
		if e == nil {
			continue
		}
		src := recallSourceFromEntry(st, e)
		if e.Deleted || e.MergedInto != "" {
			src.Tombstoned = true
		}
		if len(tombstones) > 0 && matchesAnyLineageTombstone(e.LedgerRef, evidenceIDs(st, e), entryTexts(e), tombstones) {
			src.Tombstoned = true
		}
		sources = append(sources, src)
	}
	return memsrc.BuildRecallIndex(sources, opts)
}

func recallSourceFromEntry(st *store.State, e *entry.Entry) memsrc.RecallSource {
	src := memsrc.RecallSource{
		ID:           e.ID,
		Facet:        string(e.Facet),
		MemoryClass:  string(e.MemoryClassV06),
		Text:         e.Text,
		Situation:    e.Situation,
		Choice:       e.Choice,
		Fix:          e.Fix,
		Pitfall:      e.Pitfall,
		Object:       e.Object,
		Domain:       e.Domain,
		OriginSpace:  e.OriginSpace,
		TaskType:     e.TaskType,
		TaskHint:     e.TaskHint,
		WorkflowKind: e.WorkflowKind,
		Steps:        e.Steps,
		AntiPatterns: e.AntiPatterns,
		LineageKey:   e.LedgerRef,
		SourceRef:    e.OriginVersion,
		UpdatedAt:    e.Updated,
		LastDay:      e.Last,
		FirstDay:     e.First,
		ActiveDays:   e.ActiveDays,
		Sessions:     e.Sessions,
		Count:        e.Count,
		Origin:       string(e.Origin),
		Flags:        e.Flags,
		Rejected:     !e.Live(),
		CounterCount: len(e.Counters),
	}
	// Prefer the v0.6 class; fall back to the legacy MemoryClass only when the
	// v0.6 field is absent. The condition must test the projected value, not
	// the legacy field.
	if src.MemoryClass == "" {
		src.MemoryClass = string(e.MemoryClass)
	}
	if e.User != nil || e.Pinned {
		src.UserEdited = true
		src.UserCorrected = e.User != nil
		src.Confirmed = e.Pinned
	}
	for _, v := range e.Verdicts {
		if v.Mark == "right" {
			src.Confirmed = true
			if v.By == "user" {
				src.UserCorrected = true
			}
		}
		if v.Mark == "wrong" {
			src.AgainstCount++
		}
	}
	var cats []string
	for _, c := range e.Categories {
		if c.Name != "" {
			cats = append(cats, c.Name)
		}
	}
	if e.Sensitive != "" {
		cats = append(cats, e.Sensitive)
	}
	src.Categories = cats

	userEvidence, hasAgentEvidence := false, false
	var sessionClasses []string
	for _, ev := range st.EntryEvidence(e) {
		if ev.Role == "user" || ev.Who == entry.WhoSelf {
			userEvidence = true
		}
		if ev.Role == "assistant" || ev.Role == "agent" || ev.Role == "agent_draft" {
			hasAgentEvidence = true
		}
		if sc := string(ev.SessionClass); sc != "" {
			sessionClasses = append(sessionClasses, sc)
		}
	}
	src.SpeakerUser = userEvidence
	src.AssistantOnly = hasAgentEvidence && !userEvidence && e.User == nil
	// Preserve evidence session classes so the Gate 3 dispatched/meta/scheduled
	// blacklist in the projection actually sees them.
	src.SessionClasses = sessionClasses

	// Tool scope / error signature derivation for the narrowed pitfall family.
	if scope := deriveRecallToolScope(e); scope != "" {
		src.ToolScope = scope
		src.ErrorSigs = deriveRecallErrorSigs(e)
	}
	src.Entities = deriveRecallEntities(e)
	return src
}

func evidenceIDs(st *store.State, e *entry.Entry) []string {
	evs := st.EntryEvidence(e)
	out := make([]string, 0, len(evs))
	for _, ev := range evs {
		if ev.Ref != "" {
			out = append(out, ev.Ref)
		}
	}
	return out
}

func entryTexts(e *entry.Entry) []string {
	return []string{e.Text, e.Pitfall, e.Choice, e.Fix}
}

// deriveRecallToolScope normalizes an existing tool/host anchor into one of the
// four allowed families. It scans every anchor (and the pitfall text) for the
// Persona MCP blacklist first, then prefers an explicit family-prefixed scope
// and only falls back to conservative family inference. It never fabricates a
// scope for Persona's own MCP tools or for anchor-free prose.
func deriveRecallToolScope(e *entry.Entry) string {
	// Structured anchors only: free-text Pitfall must never be treated as a
	// scope token (it can contain phrases like "cli: something failed").
	structured := []string{e.Object, e.Type, e.Impact.Object}
	for _, sc := range e.Scopes {
		if sc.Kind == entry.ScopeObject {
			structured = append(structured, sc.Name)
		}
	}

	// Persona MCP blacklist is checked over structured anchors AND pitfall text
	// (a protocol error may only appear in the pitfall). This short-circuits
	// before any prefix matching so a persona error cannot synthesize a scope.
	allText := strings.ToLower(strings.Join(append(append([]string{}, structured...), e.Pitfall), " "))
	personaError := strings.Contains(allText, "mcp:persona") ||
		strings.Contains(allText, "persona_tool") ||
		strings.Contains(allText, "report_to_supervisor")
	if personaError {
		return ""
	}

	// Pass 1: explicit family-prefixed structured scopes, normalized to one token.
	for _, c := range structured {
		tok := normalizeScopeToken(c)
		if tok == "" || memsrc.IsBlacklistedToolScope(tok) {
			continue
		}
		for _, fam := range []string{"cli:", "host:", "shell:", "runtime:"} {
			if strings.HasPrefix(tok, fam) && len(tok) > len(fam) {
				return tok
			}
		}
	}

	// Pass 2: conservative family inference from structured anchors only.
	blob := strings.ToLower(strings.Join(structured, " "))
	switch {
	case strings.Contains(blob, "ssh") || strings.Contains(blob, "remote host") || strings.Contains(blob, "host-"):
		return "host:" + firstAnchorToken(structured)
	case strings.Contains(blob, "docker") || strings.Contains(blob, "container") || strings.Contains(blob, "podman"):
		return "runtime:" + firstAnchorToken(structured)
	case strings.Contains(blob, "zsh") || strings.Contains(blob, "bash") || strings.Contains(blob, "heredoc") || strings.Contains(blob, "alias"):
		return "shell:" + firstAnchorToken(structured)
	case strings.Contains(blob, "git"):
		return "cli:git"
	}
	return ""
}

// normalizeScopeToken lower-cases an anchor and collapses it to a single
// allowed token (family prefixes and [a-z0-9._:-]).
func normalizeScopeToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == ':' || r == '_' || r == '.' || r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '\t':
			b.WriteByte('-')
		default:
			// Drop punctuation / path separators that are not scope tokens.
		}
	}
	return strings.Trim(b.String(), ":-._-")
}

func firstAnchorToken(candidates []string) string {
	for _, c := range candidates {
		c = normalizeScopeToken(c)
		if c != "" && len(c) <= 48 && !strings.Contains(c, ":") {
			return c
		}
	}
	return "env"
}

func deriveRecallErrorSigs(e *entry.Entry) []string {
	raw := strings.TrimSpace(e.Pitfall)
	if raw == "" {
		raw = strings.TrimSpace(e.Text)
	}
	if raw == "" {
		return nil
	}
	sig := memsrc.NormalizeErrorSignature(raw)
	if sig == "" {
		return nil
	}
	return []string{sig}
}

func deriveRecallEntities(e *entry.Entry) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	add(e.Object)
	add(e.Subject)
	add(e.Target)
	for _, p := range e.ObservedSceneTypes {
		add(p)
	}
	return out
}
