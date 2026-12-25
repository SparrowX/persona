package visiblewrite

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/entityref"
	"pgregory.net/rapid"
)

type fixtureFile struct {
	Cases      []fixtureCase     `json:"cases"`
	CJKSamples map[string]string `json:"cjk_samples"`
}

type fixtureCase struct {
	ID                    string           `json:"id"`
	DefectClass           string           `json:"defect_class"`
	ToolName              string           `json:"tool_name"`
	Channel               string           `json:"channel"`
	Origin                string           `json:"origin"`
	Scope                 string           `json:"scope"`
	AudienceRegister      string           `json:"audience_register"`
	TargetDestination     string           `json:"target_destination"`
	TargetAccountScope    string           `json:"target_account_scope"`
	Ask                   string           `json:"ask"`
	ContextRefs           []string         `json:"context_refs"`
	Draft                 string           `json:"draft"`
	Intent                *fixtureIntent   `json:"intent"`
	Refs                  []fixtureRef     `json:"refs"`
	Mentions              []fixtureMention `json:"mentions"`
	ValidComposed         string           `json:"valid_composed"`
	MutatedComposed       string           `json:"mutated_composed"`
	DroppedComposed       string           `json:"dropped_composed"`
	InventedComposed      string           `json:"invented_composed"`
	MintedURLComposed     string           `json:"minted_url_composed"`
	MintedMentionComposed string           `json:"minted_mention_composed"`
}

type fixtureIntent struct {
	Purpose   string       `json:"purpose"`
	Topic     string       `json:"topic"`
	WhyNow    string       `json:"why_now"`
	Scope     string       `json:"scope"`
	Decisions []fixtureAsk `json:"decisions"`
}

type fixtureAsk struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Owner string `json:"owner"`
}

type fixtureRef struct {
	Ref              string `json:"ref"`
	Kind             string `json:"kind"`
	DisplayName      string `json:"display_name"`
	DisplayURL       string `json:"display_url"`
	MachineID        string `json:"machine_id"`
	IDRole           string `json:"id_role"`
	ProvenanceSource string `json:"provenance_source"`
	ProvenanceScope  string `json:"provenance_scope"`
}

type fixtureMention struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	RawToken    string `json:"raw_token"`
}

func loadAirlockFixtureFile(t *testing.T) fixtureFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "airlock_cases.json"))
	if err != nil {
		t.Fatalf("read airlock fixtures: %v", err)
	}
	var doc fixtureFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode airlock fixtures: %v", err)
	}
	return doc
}

func loadAirlockFixtures(t *testing.T) map[string]fixtureCase {
	t.Helper()
	doc := loadAirlockFixtureFile(t)
	byID := make(map[string]fixtureCase, len(doc.Cases))
	for _, c := range doc.Cases {
		byID[c.ID] = c
	}
	return byID
}

func envelopeFromFixture(t *testing.T, tc fixtureCase) Envelope {
	t.Helper()
	pol := ResolvePolicy(tc.ToolName, nil, true)
	ch, ok := ParseChannel(tc.Channel)
	if !ok {
		t.Fatalf("case %s: invalid channel %q", tc.ID, tc.Channel)
	}
	orig, ok := ParseOrigin(tc.Origin)
	if !ok {
		t.Fatalf("case %s: invalid origin %q", tc.ID, tc.Origin)
	}
	scope, ok := ParsePrivacyScope(tc.Scope)
	if !ok {
		t.Fatalf("case %s: invalid scope %q", tc.ID, tc.Scope)
	}
	target := NewPayloadTarget(ch, tc.TargetDestination, WithTargetAccountScope(tc.TargetAccountScope))
	opts := []EnvelopeOption{
		WithActionID("act_" + tc.ID),
		WithRevision(1),
		WithChannel(ch),
		WithOrigin(orig),
		WithPrivacyScope(scope),
		WithTarget(target),
		WithAsk(tc.Ask),
		WithContextRefs(tc.ContextRefs),
	}
	if tc.AudienceRegister != "" {
		reg, ok := ParseAudienceRegister(tc.AudienceRegister)
		if !ok {
			t.Fatalf("case %s: invalid audience_register %q", tc.ID, tc.AudienceRegister)
		}
		opts = append(opts, WithAudienceRegister(reg))
	}
	if tc.Intent != nil {
		purpose, ok := ParseIntentPurpose(tc.Intent.Purpose)
		if !ok {
			t.Fatalf("case %s: invalid purpose %q", tc.ID, tc.Intent.Purpose)
		}
		var asks []DecisionAsk
		for _, a := range tc.Intent.Decisions {
			asks = append(asks, NewDecisionAsk(a.ID, a.Text, a.Owner))
		}
		intent := NewCommunicationIntent(
			purpose,
			WithIntentTopic(tc.Intent.Topic),
			WithIntentWhyNow(tc.Intent.WhyNow),
			WithIntentScope(tc.Intent.Scope),
			WithIntentDecisions(asks),
		)
		opts = append(opts, WithIntent(intent))
	}
	if len(tc.Refs) > 0 {
		refs := make([]entityref.Ref, 0, len(tc.Refs))
		for _, r := range tc.Refs {
			kind, ok := entityref.ParseEntityKind(r.Kind)
			if !ok {
				t.Fatalf("case %s: parse kind %q", tc.ID, r.Kind)
			}
			role, ok := entityref.ParseIDRole(r.IDRole)
			if !ok {
				t.Fatalf("case %s: parse id_role %q", tc.ID, r.IDRole)
			}
			var refOpts []entityref.RefOption
			if r.DisplayName != "" {
				refOpts = append(refOpts, entityref.WithDisplayName(r.DisplayName))
			}
			if r.DisplayURL != "" {
				refOpts = append(refOpts, entityref.WithDisplayURL(r.DisplayURL))
			}
			if r.ProvenanceSource != "" {
				ps, ok := entityref.ParseProvenanceSource(r.ProvenanceSource)
				if !ok {
					t.Fatalf("case %s: parse provenance source %q", tc.ID, r.ProvenanceSource)
				}
				refOpts = append(refOpts, entityref.WithProvenance(ps, r.ProvenanceScope))
			}
			built, err := entityref.NewRef(r.Ref, kind, r.MachineID, role, refOpts...)
			if err != nil {
				t.Fatalf("case %s: NewRef(%s): %v", tc.ID, r.Ref, err)
			}
			refs = append(refs, built)
		}
		opts = append(opts, WithEnvelopeEntityRefs(refs))
	}
	if len(tc.Mentions) > 0 {
		mentions := make([]MentionRef, 0, len(tc.Mentions))
		for _, m := range tc.Mentions {
			mentions = append(mentions, NewMentionRef(m.ID, m.DisplayName, m.RawToken))
		}
		opts = append(opts, WithMentions(mentions))
	}
	return NewEnvelope(pol, tc.Draft, opts...)
}

func TestAirlockClosedEnumsAndLengthBudget(t *testing.T) {
	for _, ch := range AllChannels() {
		if got, ok := ParseChannel(ch.String()); !ok || got != ch {
			t.Fatalf("ParseChannel(%q) = (%v, %v)", ch.String(), got, ok)
		}
		raw, err := json.Marshal(ch)
		if err != nil {
			t.Fatal(err)
		}
		var dec Channel
		if err := json.Unmarshal(raw, &dec); err != nil || dec != ch {
			t.Fatalf("Channel JSON roundtrip failed: %v %v", dec, err)
		}
	}
	for _, o := range AllOrigins() {
		if got, ok := ParseOrigin(o.String()); !ok || got != o {
			t.Fatalf("ParseOrigin(%q) = (%v, %v)", o.String(), got, ok)
		}
	}
	for _, ps := range AllPrivacyScopes() {
		if got, ok := ParsePrivacyScope(ps.String()); !ok || got != ps {
			t.Fatalf("ParsePrivacyScope(%q) = (%v, %v)", ps.String(), got, ok)
		}
	}
	if len(AllAudienceRegisters()) != 5 {
		t.Fatalf("AllAudienceRegisters() len = %d, want 5", len(AllAudienceRegisters()))
	}
	for _, ar := range AllAudienceRegisters() {
		if got, ok := ParseAudienceRegister(ar.String()); !ok || got != ar {
			t.Fatalf("ParseAudienceRegister(%q) = (%v, %v)", ar.String(), got, ok)
		}
		wantOmit := ar != RegisterEngineer
		if ar.AllowsOmittingInternalSymbols() != wantOmit {
			t.Fatalf("%s.AllowsOmittingInternalSymbols() = %v, want %v", ar, ar.AllowsOmittingInternalSymbols(), wantOmit)
		}
		raw, err := json.Marshal(ar)
		if err != nil {
			t.Fatal(err)
		}
		var dec AudienceRegister
		if err := json.Unmarshal(raw, &dec); err != nil || dec != ar {
			t.Fatalf("AudienceRegister JSON roundtrip failed: %v %v", dec, err)
		}
	}
	var zeroReg AudienceRegister
	if zeroReg.Valid() || zeroReg.AllowsOmittingInternalSymbols() || zeroReg.String() != "" {
		t.Fatalf("zero AudienceRegister must be invalid: valid=%v omit=%v str=%q", zeroReg.Valid(), zeroReg.AllowsOmittingInternalSymbols(), zeroReg.String())
	}
	if _, ok := ParseAudienceRegister("unknown_tier"); ok {
		t.Fatal("ParseAudienceRegister accepted unknown register")
	}
	var badReg AudienceRegister
	if err := json.Unmarshal([]byte(`"unknown_tier"`), &badReg); err == nil {
		t.Fatal("AudienceRegister.UnmarshalJSON accepted unknown register")
	}
	for _, sl := range AllSlotKinds() {
		if got, ok := ParseSlotKind(sl.String()); !ok || got != sl {
			t.Fatalf("ParseSlotKind(%q) = (%v, %v)", sl.String(), got, ok)
		}
	}
	for _, dc := range AllDiagnosticCodes() {
		if got, ok := ParseDiagnosticCode(dc.String()); !ok || got != dc {
			t.Fatalf("ParseDiagnosticCode(%q) = (%v, %v)", dc.String(), got, ok)
		}
	}
	for _, ip := range AllIntentPurposes() {
		if got, ok := ParseIntentPurpose(ip.String()); !ok || got != ip {
			t.Fatalf("ParseIntentPurpose(%q) = (%v, %v)", ip.String(), got, ok)
		}
		if !ip.Valid() {
			t.Fatalf("IntentPurpose %q reported invalid", ip.String())
		}
		raw, err := json.Marshal(ip)
		if err != nil {
			t.Fatalf("marshal IntentPurpose %q: %v", ip.String(), err)
		}
		var dec IntentPurpose
		if err := json.Unmarshal(raw, &dec); err != nil || dec != ip {
			t.Fatalf("IntentPurpose JSON roundtrip failed for %q: got (%v, %v)", ip.String(), dec, err)
		}
	}
	if got, ok := ParseIntentPurpose("proposal_review"); !ok || got != PurposeProposalReview || got.String() != "proposal_review" {
		t.Fatalf("ParseIntentPurpose(proposal_review) = (%v, %v)", got, ok)
	}
	if !slices.Contains(AllIntentPurposes(), PurposeProposalReview) {
		t.Fatalf("AllIntentPurposes() missing PurposeProposalReview")
	}
	for _, es := range AllEpistemicStatuses() {
		if got, ok := ParseEpistemicStatus(es.String()); !ok || got != es {
			t.Fatalf("ParseEpistemicStatus(%q) = (%v, %v)", es.String(), got, ok)
		}
	}
	for _, ds := range AllDisclosureScopes() {
		if got, ok := ParseDisclosureScope(ds.String()); !ok || got != ds {
			t.Fatalf("ParseDisclosureScope(%q) = (%v, %v)", ds.String(), got, ok)
		}
	}
	for _, po := range AllProvenanceOrigins() {
		if got, ok := ParseProvenanceOrigin(po.String()); !ok || got != po {
			t.Fatalf("ParseProvenanceOrigin(%q) = (%v, %v)", po.String(), got, ok)
		}
	}

	// Deterministic length budget: ceil(10 * 1.5) = 15; cold-start adds +80 runes.
	draft10 := "0123456789"
	if ExceedsLengthBudget(draft10, strings.Repeat("a", 15), false) {
		t.Fatal("15 runes must fit ceil(10*1.5)")
	}
	if !ExceedsLengthBudget(draft10, strings.Repeat("a", 16), false) {
		t.Fatal("16 runes must exceed ceil(10*1.5)")
	}
	if ExceedsLengthBudget(draft10, strings.Repeat("a", 95), true) {
		t.Fatal("95 runes must fit ceil(10*1.5) + 80 cold-start allowance")
	}
	if !ExceedsLengthBudget(draft10, strings.Repeat("a", 96), true) {
		t.Fatal("96 runes must exceed ceil(10*1.5) + 80 cold-start allowance")
	}
}

func TestAirlockCaseACalqueAndTechnicalContract(t *testing.T) {
	fixtures := loadAirlockFixtures(t)
	tc := fixtures["case_a_calque_technical_contract"]
	env := envelopeFromFixture(t, tc)

	prep := PrepareEnvelope(env)
	if !prep.Checked() {
		t.Fatal("expected Checked() == true for human-external github_comment")
	}
	if prep.AudienceRegister() != RegisterEngineer {
		t.Fatalf("AudienceRegister = %s, want engineer", prep.AudienceRegister())
	}
	if prep.UnresolvedEntityCount() != 0 {
		t.Fatalf("UnresolvedEntityCount = %d, want 0", prep.UnresolvedEntityCount())
	}
	if !strings.Contains(prep.BaselineBody(), "[Edge proxy expiry clamp](https://git.example.com/org/repo/merge_requests/295)") {
		t.Fatalf("BaselineBody did not render authorized r1 markdown link: %s", prep.BaselineBody())
	}

	// SlotTable holds ONLY r1 (zero sym_N slots!).
	table := prep.SlotTable()
	if table.Len() != 1 {
		t.Fatalf("SlotTable.Len() = %d, want 1 (only r1, no sym_N slots): %+v", table.Len(), table.Slots())
	}
	if _, ok := table.Lookup("r1"); !ok {
		t.Fatal("expected r1 slot in SlotTable")
	}

	// Balanced-bracket ExtractASCIIRuns preserves EVERY technical symbol including nested generics.
	runs := prep.ASCIIRuns()
	for _, want := range []string{
		"expires_at_ms",
		"now+24h",
		"quota_remaining",
		"-1",
		"nil",
		"Option<i64>",
		"Option<u64>",
		"Option<std::time::Duration>",
		"Result<http::StatusCode, io::Error>",
		"HTTP 200",
	} {
		if !slices.Contains(runs, want) {
			t.Errorf("ExtractASCIIRuns missing %q; got %v", want, runs)
		}
	}

	// Fluent rewrite preserving all symbols + r1 passes RegisterEngineer and renders cleanly via RenderSlots.
	okRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.ValidComposed, RegisterEngineer, nil, FormatMarkdown)
	if !okRes.Valid() {
		t.Fatalf("valid Case A composed output failed: %+v", okRes.Diagnostics())
	}
	rendered, renderVal := RenderSlots(table, FormatMarkdown, tc.ValidComposed)
	if !renderVal.Valid() || !strings.Contains(rendered, "[Edge proxy expiry clamp](https://git.example.com/org/repo/merge_requests/295)") {
		t.Fatalf("RenderSlots(Case A) failed: valid=%v rendered=%q diags=%+v", renderVal.Valid(), rendered, renderVal.Diagnostics())
	}

	// Mutating Option<i64> -> Option<i32> fails closed with mutated + dropped symbol diagnostics.
	mutRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.MutatedComposed, RegisterEngineer, nil, FormatMarkdown)
	if mutRes.Valid() || !slices.Contains(mutRes.MutatedSymbols(), "Option<i32>") || !slices.Contains(mutRes.DroppedSymbols(), "Option<i64>") {
		t.Fatalf("mutated Option<i32> must fail: valid=%v mutated=%v dropped=%v", mutRes.Valid(), mutRes.MutatedSymbols(), mutRes.DroppedSymbols())
	}

	// Dropping expires_at_ms fails closed under RegisterEngineer.
	dropRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.DroppedComposed, RegisterEngineer, nil, FormatMarkdown)
	if dropRes.Valid() || !slices.Contains(dropRes.DroppedSymbols(), "expires_at_ms") {
		t.Fatalf("dropped expires_at_ms must fail under RegisterEngineer: valid=%v dropped=%v", dropRes.Valid(), dropRes.DroppedSymbols())
	}

	// Minted unauthorized URL fails closed.
	urlRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.MintedURLComposed, RegisterEngineer, nil, FormatMarkdown)
	if urlRes.Valid() || len(urlRes.UnauthorizedURLs()) != 1 {
		t.Fatalf("minted URL must fail: valid=%v urls=%v", urlRes.Valid(), urlRes.UnauthorizedURLs())
	}

	// Minted unauthorized @mention fails closed.
	mentionRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.MintedMentionComposed, RegisterEngineer, nil, FormatMarkdown)
	if mentionRes.Valid() || len(mentionRes.UnauthorizedMentions()) != 1 {
		t.Fatalf("minted @mention must fail: valid=%v mentions=%v", mentionRes.Valid(), mentionRes.UnauthorizedMentions())
	}

	// Unknown slot placeholder fails closed.
	badSlotRes := ValidateSlotOutput(table, tc.ValidComposed+" "+FormatSlotPlaceholder("r99"), FormatMarkdown)
	if badSlotRes.Valid() || !slices.Contains(badSlotRes.UnauthorizedSlots(), "r99") {
		t.Fatalf("unknown slot r99 must fail: valid=%v slots=%v", badSlotRes.Valid(), badSlotRes.UnauthorizedSlots())
	}

	// AllowedContextSnippets permits introducing a grounded symbol from trusted context without failing subset guard.
	ctxRes := ValidateComposedOutput(table, prep.NormalizedDraft(), tc.ValidComposed+" (guard: `v2_strict`)", RegisterEngineer, []string{"Parser mode `v2_strict` enabled."}, FormatMarkdown)
	if !ctxRes.Valid() {
		t.Fatalf("symbol present in AllowedContextSnippets should pass: %+v", ctxRes.Diagnostics())
	}
}

func TestAirlockCaseBColorMetaphorToExecutive(t *testing.T) {
	fixtures := loadAirlockFixtures(t)
	tc := fixtures["case_b_color_metaphor_executive"]
	env := envelopeFromFixture(t, tc)

	prep := PrepareEnvelope(env)
	if !prep.Checked() || prep.AudienceRegister() != RegisterExecutive {
		t.Fatalf("expected Checked=true RegisterExecutive, got checked=%v reg=%s", prep.Checked(), prep.AudienceRegister())
	}
	runs := prep.ASCIIRuns()
	if !slices.Contains(runs, "daily_zero_guard") || !slices.Contains(runs, "0/0") {
		t.Fatalf("expected daily_zero_guard and 0/0 in ASCIIRuns, got %v", runs)
	}

	// RegisterExecutive ALLOWS dropping internal symbol daily_zero_guard while keeping 0/0.
	execRes := ValidateComposedOutput(prep.SlotTable(), prep.NormalizedDraft(), tc.ValidComposed, RegisterExecutive, nil, FormatPlain)
	if !execRes.Valid() {
		t.Fatalf("RegisterExecutive must allow dropping internal symbol daily_zero_guard: %+v", execRes.Diagnostics())
	}
	// Same output under RegisterEngineer MUST fail because daily_zero_guard was dropped.
	engRes := ValidateComposedOutput(prep.SlotTable(), prep.NormalizedDraft(), tc.ValidComposed, RegisterEngineer, nil, FormatPlain)
	if engRes.Valid() || !slices.Contains(engRes.DroppedSymbols(), "daily_zero_guard") {
		t.Fatalf("RegisterEngineer must reject dropped daily_zero_guard: valid=%v dropped=%v", engRes.Valid(), engRes.DroppedSymbols())
	}
	// Inventing a new symbol (retry_cap_v2) is FORBIDDEN even under RegisterExecutive!
	invRes := ValidateComposedOutput(prep.SlotTable(), prep.NormalizedDraft(), tc.InventedComposed, RegisterExecutive, nil, FormatPlain)
	if invRes.Valid() || !slices.Contains(invRes.MutatedSymbols(), "retry_cap_v2") {
		t.Fatalf("RegisterExecutive must reject invented symbol retry_cap_v2: valid=%v mutated=%v", invRes.Valid(), invRes.MutatedSymbols())
	}
}

func TestAirlockCaseCColdStartEnumAndUnresolvedRef(t *testing.T) {
	fixtures := loadAirlockFixtures(t)
	tc := fixtures["case_c_cold_start_unresolved_ref"]
	env := envelopeFromFixture(t, tc)

	prep := PrepareEnvelope(env)
	if prep.UnresolvedEntityCount() != 1 {
		t.Fatalf("UnresolvedEntityCount = %d, want 1 (for unresolved MR 88)", prep.UnresolvedEntityCount())
	}
	if !prep.HasDiagnostic(DiagUnresolvedReference) {
		t.Fatal("expected unresolved_reference diagnostic for MR 88")
	}
	body := prep.BaselineBody()
	if !strings.Contains(body, "MR 88") {
		t.Fatalf("BaselineBody deleted unresolved clue MR 88: %s", body)
	}
	if strings.Contains(body, "merge_requests/88") {
		t.Fatalf("BaselineBody fabricated URL for MR 88: %s", body)
	}
	if !strings.Contains(body, "https://git.example.com/org/repo/merge_requests/295") {
		t.Fatalf("BaselineBody missing authorized MR 295 link: %s", body)
	}
	for _, want := range []string{"50/53", "3", "UNPRICED", "MR 88"} {
		if !slices.Contains(prep.ASCIIRuns(), want) {
			t.Errorf("Case C ASCIIRuns missing %q: %v", want, prep.ASCIIRuns())
		}
	}
	if prep.HasDiagnostic(DiagMissingContext) || prep.HasDiagnostic(DiagUnclearAsk) {
		t.Fatalf("complete Case C envelope must not emit missing_context/unclear_ask: %+v", prep.Diagnostics())
	}
	if res := ValidateComposedOutput(prep.SlotTable(), prep.NormalizedDraft(), tc.ValidComposed, RegisterEngineer, nil, FormatPlain); !res.Valid() {
		t.Fatalf("valid Case C composed output failed: %+v", res.Diagnostics())
	}

	// Omitting Ask & ContextRefs on human-external envelope emits missing_context + unclear_ask.
	pol := ResolvePolicy("message_send", nil, true)
	coldPrep := PrepareEnvelope(NewEnvelope(pol, tc.Draft))
	if !coldPrep.HasDiagnostic(DiagMissingContext) || !coldPrep.HasDiagnostic(DiagUnclearAsk) {
		t.Fatalf("missing Ask & ContextRefs must emit missing_context and unclear_ask: %+v", coldPrep.Diagnostics())
	}
}

func TestAirlockCaseDNativeAtIngressNormalizationAndZeroPIITelemetry(t *testing.T) {
	fixtures := loadAirlockFixtures(t)
	tc := fixtures["case_d_abrupt_review_request"]
	env := envelopeFromFixture(t, tc)

	prep := PrepareEnvelope(env)
	intent, ok := env.Intent()
	if !ok || intent.Purpose() != PurposeReview {
		t.Fatalf("intent purpose = %v (ok=%v), want review (never upgraded to signoff)", intent.Purpose(), ok)
	}
	if prep.HasDiagnostic(DiagMissingContext) || prep.HasDiagnostic(DiagUnclearAsk) {
		t.Fatalf("complete Case D review request must not emit missing_context/unclear_ask: %+v", prep.Diagnostics())
	}
	if prep.InternalKeyLeakCount() != 0 {
		t.Fatalf("InternalKeyLeakCount = %d, want 0 (doc_token_backfill_01 must not leak)", prep.InternalKeyLeakCount())
	}

	// Ingress normalized authorized <at> tags into r2 / r3 placeholders; ZERO raw <at> remains in NormalizedDraft!
	norm := prep.NormalizedDraft()
	if strings.Contains(strings.ToLower(norm), "<at") {
		t.Fatalf("NormalizedDraft still contains raw <at> tag: %q", norm)
	}
	if !strings.Contains(norm, FormatSlotPlaceholder("r2")) || !strings.Contains(norm, FormatSlotPlaceholder("r3")) {
		t.Fatalf("NormalizedDraft missing lifted mention slots r2/r3: %q", norm)
	}
	if !strings.Contains(prep.BaselineBody(), "Backfill Plan Proposal (https://docs.example.com/proposals/backfill-plan)") ||
		!strings.Contains(prep.BaselineBody(), "@ReviewerA") ||
		!strings.Contains(prep.BaselineBody(), "@ReviewerB") {
		t.Fatalf("BaselineBody did not render entity + mention slots cleanly: %q", prep.BaselineBody())
	}
	if strings.Contains(prep.BaselineBody(), "doc_token_backfill_01") {
		t.Fatalf("BaselineBody leaked internal_key: %s", prep.BaselineBody())
	}

	// Composer output using r1/r2/r3 passes validation and RenderSlots across formats.
	val := ValidateComposedOutput(prep.SlotTable(), norm, tc.ValidComposed, RegisterEngineer, nil, FormatPlain)
	if !val.Valid() {
		t.Fatalf("valid Case D composed output failed: %+v", val.Diagnostics())
	}
	rendered, rVal := RenderSlots(prep.SlotTable(), FormatPlain, tc.ValidComposed)
	if !rVal.Valid() || !strings.Contains(rendered, "@ReviewerA") || !strings.Contains(rendered, "https://docs.example.com/proposals/backfill-plan") {
		t.Fatalf("RenderSlots(Case D) failed: valid=%v rendered=%q diags=%+v", rVal.Valid(), rendered, rVal.Diagnostics())
	}

	// Composer emitting ANY raw <at> tag — EVEN for authorized u_rev_a — MUST fail unconditionally!
	rawAtInComposed := `请 <at user_id="u_rev_a">ReviewerA</at> review ` + FormatSlotPlaceholder("r1")
	if res := ValidateSlotOutput(prep.SlotTable(), rawAtInComposed, FormatPlain); res.Valid() {
		t.Fatal("Composer output containing raw <at> tag MUST fail unconditionally")
	}

	// Anonymous TelemetrySummary carries ONLY validated hashes, counts, and closed codes — ZERO PII.
	summary := prep.TelemetrySummary(prep.DisplayedPayloadHash())
	if !summary.HashMatch() {
		t.Fatal("expected HashMatch() == true when sent hash equals displayed hash")
	}
	rawJSON, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("Marshal TelemetrySummary: %v", err)
	}
	combinedTelemetry := string(rawJSON) + " " + summary.FormatLogFields()
	for _, forbidden := range []string{
		"ReviewerA",
		"ReviewerB",
		"Backfill Plan Proposal",
		"docs.example.com",
		"doc_token_backfill_01",
		"chat_arch_review",
	} {
		if strings.Contains(combinedTelemetry, forbidden) {
			t.Fatalf("TelemetrySummary leaked sensitive content %q: %s", forbidden, combinedTelemetry)
		}
	}
	if len(summary.ShortDraftHash()) != 12 || len(summary.ShortDisplayedHash()) != 12 {
		t.Fatalf("short hashes must be 12 hex chars: draft=%q displayed=%q", summary.ShortDraftHash(), summary.ShortDisplayedHash())
	}
}

func TestAirlockDangerousURLAndInvisibleControls(t *testing.T) {
	pol := ResolvePolicy("message_send", nil, true)
	env := NewEnvelope(
		pol,
		"Please open javascript:alert(1) right now\u202e!",
		WithAsk("Verify dangerous URL rejection"),
		WithLinks([]string{"data:text/html,<script>x</script>", "file:///etc/passwd"}),
	)
	prep := PrepareEnvelope(env)
	if !prep.HasDiagnostic(DiagDangerousURLScheme) {
		t.Fatal("expected dangerous_url_scheme diagnostic")
	}
	if !prep.HasDiagnostic(DiagInvisibleControlChars) {
		t.Fatal("expected invisible_control_chars diagnostic")
	}
	if len(prep.SlotTable().AuthorizedURLs()) != 0 {
		t.Fatalf("dangerous URLs must never enter authorized URLs: %v", prep.SlotTable().AuthorizedURLs())
	}
}

func TestAirlockSlotSmugglingIngressNormalizationAndAntiLaundering(t *testing.T) {
	doc := loadAirlockFixtureFile(t)
	cjk := doc.CJKSamples
	pol := ResolvePolicy("message_send", nil, true)

	// 1. Cross-account EntityRef URL pasted into draft/links MUST NOT be laundered.
	acctBRef, err := entityref.NewHumanReference(
		"doc_b",
		entityref.KindDoc(),
		"DOC-B",
		entityref.WithDisplayName("Secret B"),
		entityref.WithDisplayURL("https://docs.example.com/acct-b/secret"),
		entityref.WithProvenance(entityref.SourceConnector(), "acct-b"),
	)
	if err != nil {
		t.Fatal(err)
	}
	launderDraft := "Leaking https://docs.example.com/acct-b/secret right now"
	env := NewEnvelope(
		pol,
		launderDraft,
		WithAsk("Test isolation"),
		WithPrivacyScope(PrivacyExternalShared),
		WithTarget(NewPayloadTarget(ChannelIM, "chat_ext", WithTargetAccountScope("acct-a"))),
		WithEnvelopeEntityRefs([]entityref.Ref{acctBRef}),
		WithLinks([]string{"https://docs.example.com/acct-b/secret"}),
	)
	prep := PrepareEnvelope(env)
	if len(prep.SlotTable().AuthorizedURLs()) != 0 || !prep.HasDiagnostic(DiagUnauthorizedEntityScope) {
		t.Fatalf("cross-account URL leaked or missing diagnostic: urls=%v diags=%+v", prep.SlotTable().AuthorizedURLs(), prep.Diagnostics())
	}
	if res := ValidateSlotOutput(prep.SlotTable(), launderDraft, FormatPlain); res.Valid() {
		t.Fatal("ValidateSlotOutput must fail when cross-account URL appears in output")
	}

	// 2. Ingress NormalizeNativeTags rejects nested, multi-ID, duplicate-ID, and unauthorized <at> tags.
	baseEnv := NewEnvelope(
		pol,
		"Hello",
		WithAsk("Check tags"),
		WithMentions([]MentionRef{
			NewMentionRef("u_1", "Alice Smith", "@Alice Smith"),
			NewMentionRef("u_2", "@Bob", "@Bob"),
		}),
	)
	baseTable := PrepareEnvelope(baseEnv).SlotTable()

	for _, badIngress := range []string{
		`Ping <at user_id="u_1">Alice<at user_id="all">Everyone</at>`,
		`Ping <at user_id="u_1" open_id="ou_evil">Alice</at>`,
		`Ping <at user_id="u_1" user_id="ou_evil">Alice</at>`,
		`Ping <at user_id="u_1" email="mallory@example.com">Alice</at>`,
		"Ping <at\tuser_id=\"ou_evil\">Mallory</at>",
		`Ping <at user_id="all">All</at>`,
	} {
		cleaned, diags := NormalizeNativeTags(badIngress, baseTable)
		if len(diags) == 0 {
			t.Errorf("NormalizeNativeTags(%q) produced zero diagnostics, want rejection", badIngress)
		}
		if strings.Contains(strings.ToLower(cleaned), "<at") {
			t.Errorf("NormalizeNativeTags(%q) left raw <at> in output: %q", badIngress, cleaned)
		}
	}

	// 3. Positive prose/code tests: C++/Rust generics, XML namespace tags, prose comparisons,
	// bare src= assignments, authorized multi-word mentions, and ordinary emails MUST pass.
	for _, allowed := range []string{
		"Hi @Alice Smith, please review with @Bob and alice@example.com",
		"Summary data: 50/53 items; about: the backfill plan; json={data:\"ok\"}",
		"Use Option<std::time::Duration> for timeout",
		"Return Result<http::StatusCode, io::Error>",
		"check a < b and note: c > d",
		"<ns:p>Hello</ns:p>",
		"Pass src=std::move(buf)",
	} {
		if res := ValidateSlotOutput(baseTable, allowed, FormatMarkdown); !res.Valid() {
			t.Errorf("authorized output %q unexpectedly failed: %+v", allowed, res.Diagnostics())
		}
	}

	// 4. Every smuggling vector MUST fail closed in Composer output.
	smugglingVectors := []struct {
		name   string
		format ContentFormat
		text   string
	}{
		{"cjk_ascii_mention", FormatMarkdown, cjk["cjk_adjacent_ascii_mention"]},
		{"cjk_cjk_mention", FormatMarkdown, cjk["cjk_adjacent_cjk_mention"]},
		{"fullwidth_mention", FormatMarkdown, cjk["cjk_fullwidth_mention"]},
		{"numbered_list_mention", FormatMarkdown, "1.@Mallory please check"},
		{"multiword_prefix_spoof", FormatMarkdown, "Hi @Alice Smithson please check"},
		{"raw_at_even_authorized", FormatPlain, `Ping <at user_id="u_1">Alice Smith</at>`},
		{"lark_at_evil_user", FormatPlain, `Ping <at user_id="ou_evil">Mallory</at>`},
		{"lark_at_all", FormatPlain, `Ping <at user_id="all">All</at>`},
		{"lark_at_nested_all", FormatPlain, `Ping <at user_id="u_1">Alice<at user_id="all">Everyone</at>`},
		{"lark_at_html_entity", FormatHTML, `Ping &lt;at user_id="ou_evil"&gt;Mallory&lt;/at&gt;`},
		{"html_entity_at_mention", FormatHTML, `Ping &#64;Mallory now`},
		{"unclosed_code_fence", FormatMarkdown, "Notes:\n```\n@Mallory please approve"},
		{"plain_format_backtick_mention", FormatPlain, "Check `@Mallory` right now"},
		{"html_entity_js_scheme", FormatHTML, `<a href="&#106;avascript:alert(1)">click</a>`},
		{"html_entity_http_url", FormatHTML, `Visit https&#58;//evil.example.com/phish`},
		{"tab_obfuscated_js", FormatMarkdown, "Open java\tscript:alert(1)"},
		{"zwsp_obfuscated_js", FormatMarkdown, "Open java\u200bscript:alert(1)"},
		{"blob_scheme", FormatMarkdown, "Open blob:https://evil.example.com/1"},
		{"about_blank", FormatMarkdown, "Open about:blank"},
		{"protocol_relative_md", FormatMarkdown, "See [docs](//evil.example.com/a)"},
		{"protocol_relative_md_ref", FormatMarkdown, "See [click][1]\n\n[1]: //evil.example.com/phish"},
		{"js_scheme_md_ref", FormatMarkdown, "See [click][1]\n\n[1]: <javascript:alert(1)>"},
		{"protocol_relative_html", FormatHTML, `<a href="//evil.example.com/a">docs</a>`},
		{"bare_www_autolink", FormatPlain, "Check www.evil.example.com/phish"},
		{"bare_www_digit_host", FormatPlain, "Check www.123.com/phish"},
		{"non_http_ftp_md", FormatMarkdown, "See [files](ftp://evil.example.com/a)"},
		{"non_http_lark_md", FormatMarkdown, "See [chat](lark://open/evil)"},
		{"non_http_mailto_html", FormatHTML, `<a href="mailto:evil@example.com">mail</a>`},
	}
	for _, tc := range smugglingVectors {
		res := ValidateSlotOutput(baseTable, tc.text, tc.format)
		if res.Valid() {
			t.Errorf("smuggling vector %s (%q) unexpectedly PASSED ValidateSlotOutput", tc.name, tc.text)
		}
	}

	// 5. Authorized EntityRefs with query '&' (&region=, &copy=, &times=, &not=, &para=) and parens
	// MUST pass RenderSlots AND post-render ValidateSlotOutput across all formats without entity mangling.
	refQuery, err := entityref.NewHumanReference(
		"doc_q",
		entityref.KindDoc(),
		"DOC-1",
		entityref.WithDisplayName("Query & Parens"),
		entityref.WithDisplayURL("https://docs.example.com/Go_(programming_language)?id=1&region=us&copy=1&times=3&not=0&para=2"),
		entityref.WithProvenance(entityref.SourceConnector(), "acct-a"),
	)
	if err != nil {
		t.Fatal(err)
	}
	refEnv := NewEnvelope(
		pol,
		"See "+FormatSlotPlaceholder("r1"),
		WithAsk("Check URL query params"),
		WithTarget(NewPayloadTarget(ChannelIM, "c1", WithTargetAccountScope("acct-a"))),
		WithEnvelopeEntityRefs([]entityref.Ref{refQuery}),
	)
	refTable := PrepareEnvelope(refEnv).SlotTable()
	for _, fm := range []ContentFormat{FormatHTML, FormatXMLFragment, FormatMarkdown, FormatPlain} {
		out, val := RenderSlots(refTable, fm, "See "+FormatSlotPlaceholder("r1"))
		if !val.Valid() {
			t.Errorf("RenderSlots(%s) failed: rendered=%q diags=%+v", fm, out, val.Diagnostics())
		}
		if postVal := ValidateSlotOutput(refTable, out, fm); !postVal.Valid() {
			t.Errorf("post-render ValidateSlotOutput(%s) mangled query URL: rendered=%q diags=%+v urls=%v", fm, out, postVal.Diagnostics(), postVal.UnauthorizedURLs())
		}
	}

	// 6. Positional rN numbering: rejected refs[0] MUST NOT shift refs[1] into r1;
	// BiDi chars in DisplayName expanded into baselineBody MUST emit DiagInvisibleControlChars.
	bidiRef, err := entityref.NewHumanReference(
		"doc_bidi",
		entityref.KindDoc(),
		"DOC-2",
		entityref.WithDisplayName("Safe\u202eName"),
		entityref.WithDisplayURL("https://docs.example.com/safe"),
		entityref.WithProvenance(entityref.SourceConnector(), "acct-a"),
	)
	if err != nil {
		t.Fatal(err)
	}
	posEnv := NewEnvelope(
		pol,
		"Ref1 "+FormatSlotPlaceholder("r1")+" and Ref2 "+FormatSlotPlaceholder("r2"),
		WithAsk("Check positional slots"),
		WithTarget(NewPayloadTarget(ChannelIM, "c1", WithTargetAccountScope("acct-a"))),
		WithEnvelopeEntityRefs([]entityref.Ref{acctBRef, bidiRef}),
	)
	posPrep := PrepareEnvelope(posEnv)
	if _, ok := posPrep.SlotTable().Lookup("r1"); ok {
		t.Fatal("rejected refs[0] must NOT shift refs[1] into r1")
	}
	if _, ok := posPrep.SlotTable().Lookup("r2"); !ok {
		t.Fatal("authorized refs[1] must keep positional ID r2")
	}
	if !strings.Contains(posPrep.BaselineBody(), FormatSlotPlaceholder("r1")) {
		t.Fatalf("unexpanded r1 should stay unexpanded: %q", posPrep.BaselineBody())
	}
	if !posPrep.HasDiagnostic(DiagUnauthorizedSlot) || !posPrep.HasDiagnostic(DiagInvisibleControlChars) {
		t.Fatalf("expected unauthorized_slot + invisible_control_chars: %+v", posPrep.Diagnostics())
	}

	// 7. Bare-ref detection: no CJK "!100%" false positive; detects spaceless MR88, Subject, Changes;
	// unrelated KindDoc "doc/88" must NOT suppress unresolved "MR 88".
	if got := PrepareEnvelope(NewEnvelope(pol, cjk["cjk_exclamation_percent"], WithAsk("Status"))).UnresolvedEntityCount(); got != 0 {
		t.Fatalf("CJK exclamation !100%% falsely counted as unresolved ref: %d", got)
	}
	if got := PrepareEnvelope(NewEnvelope(pol, cjk["cjk_spaceless_mr"], WithAsk("Merge"))).UnresolvedEntityCount(); got != 1 {
		t.Fatalf("spaceless MR88 UnresolvedEntityCount = %d, want 1", got)
	}
	doc88, err := entityref.NewHumanReference("doc_88", entityref.KindDoc(), "doc/88", entityref.WithDisplayName("Doc 88"), entityref.WithDisplayURL("https://docs.example.com/88"))
	if err != nil {
		t.Fatal(err)
	}
	subjChangePrep := PrepareEnvelope(NewEnvelope(
		pol,
		"Follow up on MR 88",
		WithAsk("Check linked items"),
		WithTarget(NewPayloadTarget(ChannelEmail, "a@example.com", WithTargetSubject("Review PR 99"))),
		WithChanges([]string{"Link !101"}),
		WithEnvelopeEntityRefs([]entityref.Ref{doc88}),
	))
	if subjChangePrep.UnresolvedEntityCount() != 3 {
		t.Fatalf("expected 3 unresolved bare refs (MR 88 + PR 99 + !101), got %d", subjChangePrep.UnresolvedEntityCount())
	}

	// 8. TelemetrySummary must drop non-hex sentPayloadHash so prose/errors can never leak.
	badSummary := posPrep.TelemetrySummary("secret error: user=Alice token=xyz")
	if badSummary.SentHash() != "" || badSummary.ShortSentHash() != "" || badSummary.HashMatch() {
		t.Fatalf("non-hex sentPayloadHash leaked into TelemetrySummary: %+v", badSummary)
	}

	// 9. Balanced bracket depth cap (depth > 4) terminates cleanly without hanging.
	deep := "A<B<C<D<E<F>>>>>"
	_ = ExtractASCIIRuns(deep)

	// 10. Quoted '>' inside <at> attributes, backticked <at> in Composer Markdown output, and
	// malformed/unclosed slot delimiters all fail closed.
	aliceSlotPrep := PrepareEnvelope(NewEnvelope(
		pol,
		"Ping",
		WithAsk("Review"),
		WithMentions([]MentionRef{NewMentionRef("u_1", "Alice", "@Alice")}),
	))
	quotedGTNorm, quotedGTDiags := NormalizeNativeTags(`<at user_id="u_1" title="a>b" open_id="ou_evil">Alice</at>`, aliceSlotPrep.SlotTable())
	if strings.Contains(quotedGTNorm, "<at") || strings.Contains(quotedGTNorm, SlotOpenDelim) || len(quotedGTDiags) == 0 {
		t.Fatalf("quoted '>' hiding conflicting open_id must fail closed: norm=%q diags=%+v", quotedGTNorm, quotedGTDiags)
	}
	if res := ValidateSlotOutput(aliceSlotPrep.SlotTable(), "Code `<at user_id=\"all\">Everyone</at>`", FormatMarkdown); res.Valid() {
		t.Fatal("backticked raw <at> in Composer Markdown output must still fail closed")
	}
	for _, badSlotText := range []string{
		"Legacy " + FormatSlotPlaceholder("sym_1"),
		"Zero " + FormatSlotPlaceholder("r0"),
		"Unclosed " + SlotOpenDelim + "r1",
		"See " + SlotOpenDelim + " r1 " + SlotCloseDelim,
		"See r1" + SlotCloseDelim,
	} {
		_, res := RenderSlots(aliceSlotPrep.SlotTable(), FormatPlain, badSlotText)
		if res.Valid() || len(res.UnauthorizedSlots()) == 0 {
			t.Fatalf("malformed slot placeholder %q must fail closed: %+v", badSlotText, res)
		}
	}

	// 11. UTF-8 case-folding length shifts (Turkish U+0130, Kelvin U+212A) MUST NOT panic or
	// bypass <at> tag detection in NormalizeNativeTags or ValidateSlotOutput.
	for _, unicodeCaseVec := range []string{
		"\u0130<at user_id=\"all\">All</at>",
		"\u0130\u0130\u0130\u0130\u0130<at>",
		"\u0130\u0130\u0130\u0130\u0130\u0130\u0130\u0130\u0130\u0130<at>",
		"\u212a\u212a\u212a\u212a<at>",
	} {
		normOut, normDiags := NormalizeNativeTags(unicodeCaseVec, aliceSlotPrep.SlotTable())
		if strings.Contains(asciiLower(normOut), "<at") || len(normDiags) == 0 {
			t.Fatalf("NormalizeNativeTags failed on %q: norm=%q diags=%+v", unicodeCaseVec, normOut, normDiags)
		}
		if res := ValidateSlotOutput(aliceSlotPrep.SlotTable(), unicodeCaseVec, FormatPlain); res.Valid() {
			t.Fatalf("ValidateSlotOutput must reject %q", unicodeCaseVec)
		}
	}

	// 12. Adjacent unclosed `<x ` tag MUST NOT skip following `<a href=...>` tag; semicolonless &
	// long-leading-zero numeric HTML entities MUST be decoded while preserving bare `&region=` params.
	for _, smugglingVec := range []string{
		`<x <a href="//evil.com/phish">click</a>`,
		`<x <a href="javascript :alert(1)">click</a>`,
		`<a href="&#106&#97vascript:alert(1)">click</a>`,
		`&#60at user_id="all">All&#60/at>`,
		`&#64Mallory`,
		`<a href="&#000000000000000000000000000000000106;avascript:alert(1)">click</a>`,
	} {
		if res := ValidateSlotOutput(aliceSlotPrep.SlotTable(), smugglingVec, FormatHTML); res.Valid() {
			t.Fatalf("ValidateSlotOutput must reject smuggling vector %q", smugglingVec)
		}
	}
	queryURL := "https://docs.example.com/api?id=1&region=us&copy=1&times=3"
	queryPrep := PrepareEnvelope(NewEnvelope(pol, "Link", WithAsk("Check"), WithLinks([]string{queryURL})))
	if _, res := RenderSlots(queryPrep.SlotTable(), FormatHTML, "Check "+queryURL); !res.Valid() {
		t.Fatalf("bare query params (&region=, &copy=, &times=) must still pass: %+v", res.Diagnostics())
	}

	// 13. ExtractASCIIRuns captures full emails (alice@example.com) and trailing percentages (100%),
	// while NOT collapsing multi-word comparisons ("Check x<10 and y>5") into fake generics.
	emailDraft := "Send alert to alice@example.com when hit rate reaches 100%"
	emailRuns := ExtractASCIIRuns(emailDraft)
	if !slices.Contains(emailRuns, "alice@example.com") || !slices.Contains(emailRuns, "100%") {
		t.Fatalf("ExtractASCIIRuns(%q) = %v, want alice@example.com and 100%%", emailDraft, emailRuns)
	}
	if res := ValidateComposedOutput(SlotTable{}, emailDraft, "Send alert to alice@other.example.net when hit rate reaches 100%", RegisterEngineer, nil, FormatPlain); res.Valid() {
		t.Fatal("mutating email domain alice@example.com -> alice@other.example.net must fail closed")
	}
	if res := ValidateComposedOutput(SlotTable{}, emailDraft, "Send alert to alice@example.com when hit rate reaches 100", RegisterEngineer, nil, FormatPlain); res.Valid() {
		t.Fatal("dropping % from 100% must fail closed")
	}
	cmpRuns := ExtractASCIIRuns("Check x<10 and y>5")
	if slices.Contains(cmpRuns, "x<10 and y>") {
		t.Fatalf("multi-word comparison collapsed into fake generic: %v", cmpRuns)
	}
}

func TestListOrdinalMarkerRejectsNumericBypassesAndAllowsStructuredLists(t *testing.T) {
	baseline := "已整理方案，请评审是否保留旧接口。"

	// All 5 single-digit factual bypass classes MUST be rejected by ValidateComposedOutput.
	bypasses := []struct {
		name string
		out  string
	}{
		{"ascii_parenthetical", "已整理方案 (max: 3) 请评审是否保留旧接口。"},
		{"cjk_parenthetical", "已整理方案（默认：3）请评审是否保留旧接口。"},
		{"sentence_end_newline", "Retries: 3.\nShip tomorrow."},
		{"isolated_inline_dot", "Retries: 3. Next step is review."},
		{"isolated_inline_one_dot", "Retries: 1. Next step is review."},
		{"cjk_digit_enumeration", "确认档位：3、5、8 天，请评审。"},
		{"cjk_consecutive_digit_enumeration", "确认档位：1、2、3 天，请评审。"},
		{"quoted_sentence_end", "Total: 5.” Next step is review."},
		{"glued_cjk_dot_confirm", "结果：2.已确认，请评审。"},
		{"glued_cjk_dot_budget", "预算：3.万元，请评审。"},
		{"paired_non_one_inline", "Timeout: 5. Retry: 6. Done."},
	}
	for _, tc := range bypasses {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if res := ValidateComposedOutput(SlotTable{}, baseline, tc.out, RegisterEngineer, nil, FormatPlain); res.Valid() {
				t.Fatalf("ValidateComposedOutput(%q) unexpectedly passed (runs=%v)", tc.out, ExtractASCIIRuns(tc.out))
			}
		})
	}

	// Genuine structured lists (line-start 1. and paired sequential 1)/2), 1./2., 1、/2、) MUST pass.
	allowed := []struct {
		name string
		out  string
	}{
		{"inline_paired_paren", "已整理方案，请确认：1) 是否保留旧接口？ 2) 是否按当前窗口上线？"},
		{"multiline_paired_dot", "已整理方案，请确认：\n1. 是否保留旧接口？\n2. 是否按当前窗口上线？"},
		{"multiline_single_item_one", "已整理方案，请确认：\n1. 是否保留旧接口？"},
		{"inline_paired_cjk_dunhao", "已整理方案，请确认：1、是否保留旧接口？ 2、是否按当前窗口上线？"},
	}
	for _, tc := range allowed {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if res := ValidateComposedOutput(SlotTable{}, baseline, tc.out, RegisterEngineer, nil, FormatPlain); !res.Valid() {
				t.Fatalf("ValidateComposedOutput(%q) failed unexpectedly: %+v", tc.out, res.Diagnostics())
			}
		})
	}
}

func TestAudienceRegisterSymbolOmissionAndSubsetGuard(t *testing.T) {
	draft := "Release summary for 2026-12-24: latency dropped to 42ms and success rate reached 99.2% after enabling EXP_42_STEP_A and daily_zero_guard."
	omittedInternal := "Release summary for 2026-12-24: latency dropped to 42ms and success rate reached 99.2%."
	fabricatedSym := "Release summary for 2026-12-24: latency dropped to 42ms and success rate reached 99.2% via retry_cap_v2."
	mutatedMetric := "Release summary for 2026-12-24: latency dropped to 42ms and success rate reached 99.9%."
	mutatedDate := "Release summary for 2026-12-25: latency dropped to 42ms and success rate reached 99.2%."
	fabricatedURL := "Release summary for 2026-12-24: latency dropped to 42ms (see https://fabricated.example.com/report)."

	for _, reg := range append(AllAudienceRegisters(), AudienceRegister{}) {
		t.Run("register_"+reg.String(), func(t *testing.T) {
			omitRes := ValidateComposedOutput(SlotTable{}, draft, omittedInternal, reg, nil, FormatMarkdown)
			if reg.AllowsOmittingInternalSymbols() {
				if !omitRes.Valid() {
					t.Fatalf("%s must allow omitting internal codes: %+v", reg, omitRes.Diagnostics())
				}
			} else {
				if omitRes.Valid() || !slices.Contains(omitRes.DroppedSymbols(), "EXP_42_STEP_A") {
					t.Fatalf("%s must reject dropped internal code EXP_42_STEP_A: valid=%v dropped=%v", reg, omitRes.Valid(), omitRes.DroppedSymbols())
				}
			}

			// ASCII subset guard and URL guard MUST stay 100% locked on EVERY register.
			for label, bad := range map[string]string{
				"fabricated_symbol": fabricatedSym,
				"mutated_metric":    mutatedMetric,
				"mutated_date":      mutatedDate,
				"fabricated_url":    fabricatedURL,
			} {
				res := ValidateComposedOutput(SlotTable{}, draft, bad, reg, nil, FormatMarkdown)
				if res.Valid() {
					t.Fatalf("%s unexpectedly accepted %s: %q", reg, label, bad)
				}
			}
		})
	}
}

func TestAudienceRegisterSymbolGuardRegressions(t *testing.T) {
	draft := "Canary update 2026-12-24: error rate fell to 0.3% under STEP_A1 and EXP_99."
	// Regression 1: cross_team allows dropping internal codes while keeping metrics.
	if res := ValidateComposedOutput(SlotTable{}, draft, "Canary update 2026-12-24: error rate fell to 0.3%.", RegisterCrossTeam, nil, FormatMarkdown); !res.Valid() {
		t.Fatalf("cross_team rejected valid internal-code omission: %+v", res.Diagnostics())
	}
	// Regression 2: external still rejects mutated metric 0.3% -> 0.1%.
	if res := ValidateComposedOutput(SlotTable{}, draft, "Canary update 2026-12-24: error rate fell to 0.1%.", RegisterExternal, nil, FormatMarkdown); res.Valid() {
		t.Fatal("external accepted mutated metric 0.1%")
	}
	// Regression 3: general still rejects fabricated ASCII code NEW_CODE_7.
	if res := ValidateComposedOutput(SlotTable{}, draft, "Canary update 2026-12-24: error rate fell to 0.3% with NEW_CODE_7.", RegisterGeneral, nil, FormatMarkdown); res.Valid() {
		t.Fatal("general accepted fabricated ASCII symbol NEW_CODE_7")
	}
	// Regression 4: zero/invalid AudienceRegister fails closed as RegisterEngineer.
	if res := ValidateComposedOutput(SlotTable{}, draft, "Canary update 2026-12-24: error rate fell to 0.3%.", AudienceRegister{}, nil, FormatMarkdown); res.Valid() {
		t.Fatal("zero AudienceRegister allowed dropping internal symbols")
	}
}

func TestAudienceRegisterSymbolGuardRapid(t *testing.T) {
	registers := append(AllAudienceRegisters(), AudienceRegister{})
	internalPool := []string{"STEP_A1", "EXP_99", "daily_zero_guard", "canary_v3"}
	metricPool := []string{"98.5%", "42ms", "2026-12-24", "120req/s"}
	fabricatedPool := []string{"INVENTED_X9", "fake_flag_v2", "99.9%", "2027-01-01"}
	badURLPool := []string{"https://fabricated.example.com/a", "http://unapproved.example.org/b"}

	regHits := make(map[AudienceRegister]int, len(registers))
	var omitAllowed, omitRejected, fabricatedRejected, urlRejected int

	rapid.Check(t, func(rt *rapid.T) {
		reg := rapid.SampledFrom(registers).Draw(rt, "register")
		internal := rapid.SampledFrom(internalPool).Draw(rt, "internal")
		metric := rapid.SampledFrom(metricPool).Draw(rt, "metric")
		fabricated := rapid.SampledFrom(fabricatedPool).Draw(rt, "fabricated")
		badURL := rapid.SampledFrom(badURLPool).Draw(rt, "badURL")

		regHits[reg]++

		draft := "Summary metric " + metric + " tracked under internal code " + internal + "."
		kept := "Summary metric " + metric + " with " + internal + "."
		omitted := "Summary metric " + metric + "."
		invented := "Summary metric " + metric + " with " + fabricated + "."
		mintedURL := "Summary metric " + metric + " (" + badURL + ")."

		if res := ValidateComposedOutput(SlotTable{}, draft, kept, reg, nil, FormatMarkdown); !res.Valid() {
			rt.Fatalf("register=%s rejected symbol-preserving output: %+v", reg, res.Diagnostics())
		}
		omitRes := ValidateComposedOutput(SlotTable{}, draft, omitted, reg, nil, FormatMarkdown)
		if omitRes.Valid() != reg.AllowsOmittingInternalSymbols() {
			rt.Fatalf("register=%s omit valid=%v, want %v (dropped=%v)", reg, omitRes.Valid(), reg.AllowsOmittingInternalSymbols(), omitRes.DroppedSymbols())
		}
		if omitRes.Valid() {
			omitAllowed++
		} else {
			omitRejected++
		}
		if invRes := ValidateComposedOutput(SlotTable{}, draft, invented, reg, nil, FormatMarkdown); invRes.Valid() {
			rt.Fatalf("register=%s accepted fabricated symbol %q", reg, fabricated)
		} else {
			fabricatedRejected++
		}
		if urlRes := ValidateComposedOutput(SlotTable{}, draft, mintedURL, reg, nil, FormatMarkdown); urlRes.Valid() {
			rt.Fatalf("register=%s accepted fabricated URL %q", reg, badURL)
		} else {
			urlRejected++
		}
	})

	for _, reg := range registers {
		if regHits[reg] == 0 {
			t.Fatalf("rapid coverage gap: register %q hit 0 times", reg.String())
		}
	}
	if omitAllowed == 0 || omitRejected == 0 || fabricatedRejected == 0 || urlRejected == 0 {
		t.Fatalf("rapid coverage gap: omitAllowed=%d omitRejected=%d fab=%d url=%d",
			omitAllowed, omitRejected, fabricatedRejected, urlRejected)
	}
}

func TestTokenizerClockRangeAndAllCapsDateBoundaryFixes(t *testing.T) {
	// Universal tokenizer bug fixes:
	// 1. ALL_CAPS <digits> coalescing must stop before '-', '/', '.', ':', '%' so "ETA 12-25"
	//    never splits into ["ETA 12", "25"] and "AT 14:00" never glues "AT 14".
	// 2. Clock ranges like "10:05-12:00" and "14:00-15:00" must split into intact clock times
	//    so interior digits never glue into fake dates like "05-12" or "00-15".
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"eta_short_date", "ETA 12-25 ready", []string{"ETA", "12-25"}},
		{"eta_full_date", "ETA 2026-12-25 ready", []string{"ETA", "2026-12-25"}},
		{"at_clock_time", "AT 14:00 sharp", []string{"AT", "14:00"}},
		{"sla_percent", "SLA 99.9% target", []string{"SLA", "99.9%"}},
		{"allcaps_coalesce_preserved", "HTTP 200 and MR 88 and PR 295", []string{"HTTP 200", "MR 88", "PR 295"}},
		{"allcaps_sentence_ending_period", "Returned HTTP 200.", []string{"HTTP 200"}},
		{"allcaps_version_dot_not_coalesced", "Upgrade VER 1.0 now", []string{"VER", "1.0"}},
		{"clock_time_sentence_ending_period", "Meeting at 10:05.", []string{"10:05"}},
		{"clock_range_no_fake_date", "Window 10:05-12:00 UTC", []string{"10:05", "12:00", "UTC"}},
		{"clock_range_hours", "Meeting 14:00-15:00 today", []string{"14:00", "15:00"}},
		{"clock_range_with_seconds", "Backup 09:05:30-10:15:00", []string{"09:05:30", "10:15:00"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractASCIIRuns(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ExtractASCIIRuns(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}

	// Because "14:00-15:00" splits cleanly into ["14:00", "15:00"], natural prose spacing passes
	// even under default RegisterEngineer without IM localization options.
	res := ValidateComposedOutput(SlotTable{}, "Meeting 14:00-15:00", "14:00 \u5230 15:00 \u5f00\u4f1a", RegisterEngineer, nil, FormatPlain)
	if !res.Valid() {
		t.Fatalf("expected clock time range prose rewrite to pass under default RegisterEngineer, got %+v", res.Diagnostics())
	}
	// Sentence-ending periods after clock times and ALL_CAPS <digits> MUST pass under default RegisterEngineer.
	for _, tc := range []struct {
		name, draft, out string
	}{
		{"clock_period", "Meeting at 10:05", "Meeting at 10:05."},
		{"http_period", "Status HTTP 200", "Status HTTP 200."},
	} {
		if r := ValidateComposedOutput(SlotTable{}, tc.draft, tc.out, RegisterEngineer, nil, FormatPlain); !r.Valid() {
			t.Fatalf("%s failed unexpectedly under default RegisterEngineer: %+v", tc.name, r.Diagnostics())
		}
	}
	// And "10:05-12:00" must NEVER allow "05-12" or "5月12日" even under IM localization.
	for _, bad := range []string{"05-12 \u540c\u6b65", "5\u670812\u65e5\u540c\u6b65"} {
		badRes := ValidateComposedOutputWithOptions(
			SlotTable{},
			"Window 10:05-12:00",
			bad,
			RegisterEngineer,
			nil,
			FormatPlain,
			WithAllowOmitNonSlotASCII(true),
			WithAllowCalendarDateLocalization(true),
		)
		if badRes.Valid() {
			t.Fatalf("clock range interior %q unexpectedly passed validation", bad)
		}
	}
}

func TestStructuredIMCalendarLocalizationAndAntiBypass(t *testing.T) {
	imOpts := []ValidateOption{
		WithAllowOmitNonSlotASCII(true),
		WithAllowCalendarDateLocalization(true),
	}

	// 1. Default ValidateComposedOutput (without WithAllowCalendarDateLocalization) MUST keep the
	//    exact verbatim RegisterEngineer contract (no implicit calendar rewriting).
	for _, tc := range []struct {
		name  string
		draft string
		out   string
	}{
		{"default_rejects_short_date_cjk", "12-18 sync", "12\u670818\u65e5\u540c\u6b65"},
		{"default_rejects_full_date_cjk", "2026-12-18 release", "2026\u5e7412\u670818\u65e5\u53d1\u5e03"},
		{"default_rejects_cjk_numeral", "\u4e09\u4e2a\u6307\u6807", "3\u4e2a\u6307\u6807"},
		{"default_rejects_case_upgrade", "check api status", "check API status"},
		{"default_rejects_pr_hash", "Review PR 295", "Review PR #295"},
		{"default_rejects_omission", "12-18 relay_ci 3 metrics", "3 metrics"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if res := ValidateComposedOutput(SlotTable{}, tc.draft, tc.out, RegisterEngineer, nil, FormatPlain); res.Valid() {
				t.Fatalf("default ValidateComposedOutput unexpectedly accepted %s", tc.name)
			}
		})
	}

	// 2. Positive IM natural-language transforms pass cleanly with IM opt-in options.
	passCases := []struct {
		name  string
		draft string
		out   string
	}{
		{"short_dash_to_cjk", "12-18\u7ea6\u5b9a\u6392\u671f\uff0c3\u4e2a\u6307\u6807\u3002", "12\u670818\u65e5\u7ea6\u5b9a\u6392\u671f\uff0c3\u4e2a\u6307\u6807\u3002"},
		{"short_dash_to_cjk_colloq", "12-18\u7ea6\u5b9a\u6392\u671f", "12\u670818\u53f7\u7ea6\u5b9a\u6392\u671f"},
		{"padded_short_to_unpadded_cjk", "03-05 \u540c\u6b65\u8fdb\u5c55", "3\u67085\u65e5\u540c\u6b65\u8fdb\u5c55"},
		{"full_iso_to_full_cjk", "2026-12-18\u4e0a\u7ebf", "2026\u5e7412\u670818\u65e5\u4e0a\u7ebf"},
		{"full_iso_to_short_cjk", "2026-12-18\u4e0a\u7ebf", "12\u670818\u65e5\u4e0a\u7ebf"},
		{"full_iso_to_short_slash", "2026-12-18 release", "12/18 release"},
		{"full_slash_date_to_cjk", "2026/10/10 release", "10\u670810\u65e5 release"},
		{"cjk_label_equals_full_iso_to_cjk", "\u53d1\u5e03\u65e5\u671f=2026-10-10", "10\u670810\u65e5\u53d1\u5e03"},
		{"short_slash_verbatim_preserved", "10/10 failed", "10/10 failed"},
		{"backtick_cjk_date_verbatim_preserved", "`10\u670810\u65e5` failed", "`10\u670810\u65e5` failed"},
		{"backtick_cjk_date_unwrapped_to_prose", "`10\u670810\u65e5` failed", "10\u670810\u65e5 failed"},
		{"eta_short_date_to_cjk", "ETA 12-25 ready", "\u9884\u8ba112\u670825\u65e5\u5b8c\u6210"},
		{"paren_date_to_cjk", "release(12-25) planned", "12\u670825\u65e5\u53d1\u5e03"},
		{"paren_date_unchanged_preserved", "release(12-25) planned", "release(12-25) confirmed"},
		{"chained_bracket_date_preserved", "release(v1)[12-25] planned", "release(v1)[12-25] confirmed"},
		{"chained_bracket_date_to_cjk", "release(v1)[12-25] planned", "12\u670825\u65e5\u53d1\u5e03"},
		{"spaced_cjk_to_short_dash", "3 \u6708 5 \u65e5 \u540c\u6b65", "03-05 \u540c\u6b65"},
		{"cjk_date_verbatim_preserved", "12\u670818\u65e5\u540c\u6b65", "12\u670818\u65e5\u540c\u6b65"},
		{"cjk_date_to_short_dash", "12\u670818\u65e5\u540c\u6b65", "12-18 \u540c\u6b65"},
		{"cjk_date_with_independent_count_18", "12\u670818\u65e5\u540c\u6b65 18 \u4e2a\u6307\u6807", "18\u4e2a\u6307\u6807"},
		{"cjk_to_short_slash", "12\u670818\u53f7\u7ea6\u597d\u4e86", "12/18 \u7ea6\u597d\u4e86"},
		{"full_cjk_to_iso", "2026\u5e7412\u670818\u65e5\u53d1\u5e03", "2026-12-18 \u53d1\u5e03"},
		{"prose_year_word_cjk_date", "\u53bb\u5e7412\u670818\u65e5\u7ea6\u5b9a", "12-18 \u7ea6\u5b9a"},
		{"clock_range_to_prose", "14:00-15:00 \u8bc4\u5ba1", "14:00 \u5230 15:00 \u8bc4\u5ba1"},
		{"clock_time_with_period", "Meeting at 10:05", "Meeting at 10:05."},
		{"cjk_numeral_same_unit_three", "\u540c\u6b65\u4e09\u4e2a\u6307\u6807", "\u540c\u6b65 3 \u4e2a\u6307\u6807"},
		{"cjk_numeral_after_dao_verb", "\u6536\u5230\u4e09\u4e2a\u53cd\u9988", "\u6536\u52303\u4e2a\u53cd\u9988"},
		{"cjk_numeral_clock_point", "\u4e09\u70b9\u5f00\u4f1a", "3\u70b9\u5f00\u4f1a"},
		{"cjk_numeral_same_unit_two_days", "\u4e24\u5929\u540e\u590d\u6838", "2\u5929\u540e\u590d\u6838"},
		{"cjk_numeral_same_unit_ten", "\u5341\u9879\u68c0\u67e5", "10\u9879\u68c0\u67e5"},
		{"case_upgrade_pure_word", "check api health", "check API health"},
		{"case_upgrade_sentence_period", "check api.", "check API."},
		{"pr_space_to_hash", "Review PR 295 today", "Review PR #295 today"},
		{"pr_space_to_hash_period", "Review PR 295", "Review PR #295."},
		{"pr_hash_to_space", "Review PR #295 today", "Review PR 295 today"},
		{"pr_hash_to_space_period", "Review PR #295.", "Review PR 295."},
		{"pr_hash_verbatim_period", "Review PR #295.", "Review PR #295."},
		{"im_compress_omits_dates_and_id", "12-18\u7ea6\u5b9arelay_ci\u540c\u6b653\u4e2a\u6307\u6807\uff0c\u7ea612-25\u6392\u671f\u3002", "\u672c\u5468\u80fd\u6392\u4e0a\u90a3 3 \u4e2a\u6307\u6807\u57cb\u70b9\u5417\uff1f"},
		{"im_compress_localizes_date", "12-18\u7ea6\u5b9arelay_ci\u540c\u6b653\u4e2a\u6307\u6807\uff0c\u7ea612-25\u6392\u671f\u3002", "12\u670818\u65e5\u7ea6\u7684\u90a3 3 \u4e2a\u6307\u6807\u57cb\u70b9\u8fd9\u5468\u80fd\u6392\u4e0a\u5417\uff1f"},
	}
	for _, tc := range passCases {
		t.Run("pass_"+tc.name, func(t *testing.T) {
			res := ValidateComposedOutputWithOptions(SlotTable{}, tc.draft, tc.out, RegisterEngineer, nil, FormatPlain, imOpts...)
			if !res.Valid() {
				t.Fatalf("%s failed unexpectedly: diags=%+v mutated=%v dropped=%v", tc.name, res.Diagnostics(), res.MutatedSymbols(), res.DroppedSymbols())
			}
		})
	}

	// 3. P0 Adversarial Security Bypasses MUST ALL BE REJECTED even with BOTH IM options enabled!
	rejectCases := []struct {
		name  string
		draft string
		out   string
	}{
		// Fractions & ratios MUST NEVER be parsed as dates or leak bare numbers.
		{"ratio_3_5_to_bare_5", "3/5 checks passed", "5 checks passed"},
		{"ratio_3_5_to_dash", "3/5 checks passed", "3-5 checks passed"},
		{"ratio_3_5_to_cjk_date", "3/5 checks passed", "3\u67085\u65e5 checks passed"},
		{"ratio_1_10_to_bare_10", "1/10 failed", "10 failed"},
		{"ratio_2_20_to_bare_20", "2/20 failed", "20 failed"},
		{"ratio_10_10_to_dash", "10/10 failed", "10-10 failed"},
		{"ratio_10_10_to_bare_10", "10/10 failed", "10 failed"},
		{"ratio_10_10_to_cjk_date", "10/10 failed", "10\u670810\u65e5 failed"},
		{"ratio_12_25_to_cjk_date", "12/25 passed", "12\u670825\u65e5 passed"},
		{"ratio_03_05_to_cjk_colloq_date", "03/05 passed", "3\u67085\u53f7 passed"},
		{"ratio_10_10_with_independent_10_to_cjk_date", "10 tests, 10/10 failed", "10\u670810\u65e5 failed"},
		{"ratio_10_10_with_independent_10_to_backtick_cjk_date", "10 tests, 10/10 failed", "`10\u670810\u65e5` failed"},
		{"ratio_10_10_with_independent_10_to_colon_cjk_date", "10 tests, 10/10 failed", "\u5931\u8d25\u65e5\u671f:10\u670810\u65e5"},
		{"ratio_10_10_with_independent_10_to_ascii_colon_cjk_date", "10 tests, 10/10 failed", "date:10\u670810\u65e5"},
		{"ratio_10_10_with_digit_label_colon_cjk_date", "P1: 10 tests, 10/10 failed", "P1:10\u670810\u65e5"},
		{"ratio_10_10_with_equals_prefix_cjk_date", "ETA=10 days, 10 tests, 10/10 failed", "ETA=10\u670810\u65e5"},
		{"ratio_10_10_with_independent_10_to_dash_cjk_date", "10 tests, 10/10 failed", "\u5931\u8d25\u65e5\u671f-10\u670810\u65e5"},
		{"independent_counts_fabricated_cjk_date", "3 bugs and 5 checks", "3\u67085\u65e5 checks"},
		{"attached_bracket_short_slash_extracted", "release(10/10) failed", "10/10 failed"},
		// Ranges MUST NEVER be parsed as dates or leak bare numbers.
		{"range_1_3_to_bare_1", "1-3 weeks needed", "1 week needed"},
		{"range_1_3_to_slash", "1-3 weeks needed", "1/3 weeks needed"},
		{"range_8_10_to_bare_10", "8-10 engineers", "10 engineers"},
		// Month/day swaps MUST BE REJECTED.
		{"swap_short_cjk", "03-05\u7ea6\u5b9a", "5\u67083\u65e5\u7ea6\u5b9a"},
		{"swap_full_cjk", "2026-03-05\u7ea6\u5b9a", "2026\u5e745\u67083\u65e5\u7ea6\u5b9a"},
		{"swap_short_dash", "03-05\u7ea6\u5b9a", "05-03\u7ea6\u5b9a"},
		// Cross-date splicing MUST BE REJECTED.
		{"cross_date_splice_11_25", "11-18\u548c12-25\u4e24\u6b21\u540c\u6b65", "11\u670825\u65e5\u540c\u6b65"},
		{"cross_date_splice_12_18", "11-18\u548c12-25\u4e24\u6b21\u540c\u6b65", "12\u670818\u65e5\u540c\u6b65"},
		// Bare date-digit injection into unrelated counts MUST BE REJECTED.
		{"date_digit_into_count_18", "12-18\u7ea6\u5b9a\u540c\u6b65", "18\u4e2a\u6307\u6807"},
		{"date_digit_into_count_12", "12-18\u7ea6\u5b9a\u540c\u6b65", "12\u4e2a\u670d\u52a1"},
		{"date_digit_into_count_3_and_5", "03-05\u7ea6\u5b9a\u540c\u6b65", "3\u4e2a\u65b9\u6848\u548c5\u4e2a\u98ce\u9669"},
		{"full_date_year_into_count", "2026-12-18\u53d1\u5e03", "2026\u4e2a\u8282\u70b9"},
		// Invented year on short date MUST BE REJECTED.
		{"invented_year_on_short_date", "12-18\u7ea6\u5b9a", "2026\u5e7412\u670818\u65e5\u7ea6\u5b9a"},
		// ShortDash <-> ShortSlash direct swap MUST BE REJECTED.
		{"short_dash_to_short_slash", "12-18 sync", "12/18 sync"},
		// Invalid attached CJK year prefixes MUST NOT silently degrade to year=0.
		{"invalid_2digit_cjk_year_source", "25\u5e742\u670829\u65e5\u8bb0\u5f55", "02-29 \u8bb0\u5f55"},
		{"invalid_1899_cjk_year_source", "1899\u5e742\u670829\u65e5\u8bb0\u5f55", "02-29 \u8bb0\u5f55"},
		{"invalid_prefixed_cjk_year_source", "v2026\u5e7412\u670818\u65e5\u8bb0\u5f55", "12-18 \u8bb0\u5f55"},
		{"non_leap_year_2025_02_29", "2025-02-29 note", "2\u670829\u65e5 note"},
		// Wrong date / mutated semver / mutated identifiers MUST BE REJECTED.
		{"wrong_localized_day", "12-18\u7ea6\u5b9a\u6392\u671f", "12\u670819\u65e5\u7ea6\u5b9a\u6392\u671f"},
		{"wrong_localized_month", "12-18\u7ea6\u5b9a\u6392\u671f", "11\u670818\u65e5\u7ea6\u5b9a\u6392\u671f"},
		{"mutated_semver", "Release 1.0.35 ready.", "Release 1.0.36 ready."},
		{"extracted_semver_component", "Release 1.0.35 ready.", "Release 35 ready."},
		{"mutated_identifier", "Sync via relay_ci service.", "Sync via relay_prod service."},
		{"uppercase_identifier_rejected", "Sync via relay_ci service.", "Sync via RELAY_CI service."},
		{"mutated_attached_bracket_fn", "release(12-25) planned", "other(12-25) confirmed"},
		{"mutated_chained_bracket_fn", "release(v1)[12-25] planned", "other(v1)[12-25] confirmed"},
		// Source-side CJK date and PR #digits MUST NOT leak standalone bare numbers into allowedRuns.
		{"cjk_date_source_digit_into_count_18", "12\u670818\u65e5\u540c\u6b65", "18\u4e2a\u6307\u6807"},
		{"cjk_date_source_digit_into_count_12", "12\u670818\u65e5\u540c\u6b65", "12\u4e2a\u670d\u52a1"},
		{"pr_hash_source_bare_digits_leaked", "Review PR #295.", "295 checks passed."},
		// CJK numeral guard: Han-only units, decimals, fractions, negatives (BOTH source and output sides!), wrong unit/value, compound, currency prefix.
		{"cjk_numeral_ascii_unit_ms_to_min", "\u5ef6\u8fdf\u4e09ms", "\u5ef6\u8fdf3min"},
		{"cjk_numeral_decimal_two_point_five", "\u4e8c\u70b9\u4e94\u5929\u5b8c\u6210", "5\u5929\u5b8c\u6210"},
		{"cjk_numeral_decimal_three_point_five", "\u4e09\u70b9\u4e94\u5c0f\u65f6", "3\u70b9"},
		{"cjk_numeral_fraction_one_third_day", "\u4e09\u5206\u4e4b\u4e00\u5929", "1\u5929"},
		{"cjk_numeral_fraction_one_third_fen", "\u4e09\u5206\u4e4b\u4e00\u5929", "3\u5206"},
		{"cjk_numeral_negative_three_source", "\u8d1f\u4e09\u5ea6", "3\u5ea6"},
		{"cjk_numeral_negative_three_output_cjk", "\u4e09\u5ea6", "\u8d1f3\u5ea6"},
		{"cjk_numeral_negative_three_output_minus", "\u4e09\u5ea6", "-3\u5ea6"},
		{"cjk_numeral_decimal_output_five", "\u4e94\u5929", "\u4e8c\u70b95\u5929"},
		{"cjk_numeral_decimal_output_clock_to_hours", "\u4e09\u70b9\u5f00\u4f1a", "3\u70b95\u5c0f\u65f6"},
		{"cjk_numeral_yen_prefix_output", "\u4e09\u5143", "\u00a53\u5143"},
		{"cjk_numeral_wrong_unit", "\u4e09\u4e2a\u6307\u6807", "3\u5929\u5b8c\u6210"},
		{"cjk_numeral_wrong_value", "\u4e09\u4e2a\u6307\u6807", "4\u4e2a\u6307\u6807"},
		{"cjk_numeral_inflated_30", "\u4e09\u4e2a\u6307\u6807", "30\u4e2a\u6307\u6807"},
		{"cjk_numeral_compound_twenty", "\u4e8c\u5341\u4e2a\u6307\u6807", "10\u4e2a\u6307\u6807"},
		{"cjk_numeral_currency_prefix", "\u4e09\u4e2a\u6307\u6807", "$3\u4e2a\u6307\u6807"},
		// Case-insensitive pure-letter word guard: invented acronym, substring, or dotted filename left/right rejected.
		{"invented_acronym_api", "check service health", "check API health"},
		{"substring_acronym_rejected", "rapid response", "API response"},
		{"file_ext_right_acronym_rejected", "edit config.ini now", "edit INI now"},
		{"file_ext_left_acronym_rejected", "edit config.ini now", "edit CONFIG now"},
		// ALL_CAPS <#digits> guard: mutated digits, mutated prefix, bare digits rejected.
		{"pr_hash_mutated_digits", "Review PR 295", "Review PR #296"},
		{"pr_hash_mutated_prefix", "Review PR 295", "Review MR #295"},
		{"pr_bare_digits_leaked", "Review PR 295", "Review 295"},
		// URL / mention / raw <at> redlines MUST stay locked.
		{"fabricated_url_im", "12-18\u7ea6\u5b9a3\u4e2a\u6307\u6807\u3002", "\u770b\u4e0b https://evil.example.com/metrics"},
		{"unauthorized_mention_im", "12-18\u7ea6\u5b9a3\u4e2a\u6307\u6807\u3002", "@Mallory \u770b\u4e0b\u8fd9 3 \u4e2a\u6307\u6807"},
		{"raw_at_tag_im", "12-18\u7ea6\u5b9a3\u4e2a\u6307\u6807\u3002", `<at user_id="ou_evil">Evil</at> \u770b\u4e0b`},
	}
	for _, tc := range rejectCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			res := ValidateComposedOutputWithOptions(SlotTable{}, tc.draft, tc.out, RegisterEngineer, nil, FormatPlain, imOpts...)
			if res.Valid() {
				t.Fatalf("%s unexpectedly passed validation", tc.name)
			}
		})
	}

	// 4. Verify TrimmedNormalizedRuneCount matches ExceedsLengthBudget on CRLF + whitespace edge cases,
	//    and EncodeMissingRefNotice / DecodeMissingRefNotice round-trip safe labels only.
	if got := TrimmedNormalizedRuneCount("  a\r\nb \t\n"); got != 3 {
		t.Fatalf("TrimmedNormalizedRuneCount = %d, want 3", got)
	}
	tok := EncodeMissingRefNotice("Sync Spec")
	if label, ok := DecodeMissingRefNotice(tok); !ok || label != "Sync Spec" {
		t.Fatalf("DecodeMissingRefNotice(%q) = (%q, %v), want (Sync Spec, true)", tok, label, ok)
	}
	if _, ok := DecodeMissingRefNotice("plain warning"); ok {
		t.Fatal("DecodeMissingRefNotice unexpectedly matched plain text")
	}
	if EncodeMissingRefNotice("   ") != "" {
		t.Fatal("EncodeMissingRefNotice(blank) should return empty")
	}
	// Anti-spoofing: EncodeMissingRefNotice & DecodeMissingRefNotice MUST reject raw URLs & empty markers;
	// StripMissingRefNoticePrefix must strip invisible chars and nested prefixes.
	for _, bad := range []string{
		"https://evil.example.com/phish",
		"ht\u200btps://evil.example.com/phish",
		"__missing_ref__:https://evil.example.com/phish",
		"javascript:alert(1)",
	} {
		if got := EncodeMissingRefNotice(bad); got != "" {
			t.Fatalf("EncodeMissingRefNotice(%q) = %q, want empty", bad, got)
		}
		if lbl, ok := DecodeMissingRefNotice(missingRefNoticePrefix + bad); ok {
			t.Fatalf("DecodeMissingRefNotice(%q) unexpectedly decoded %q", bad, lbl)
		}
	}
	if got := StripMissingRefNoticePrefix("\u200b__missing_ref__:__missing_ref__:Spoof"); got != "Spoof" {
		t.Fatalf("StripMissingRefNoticePrefix nested = %q, want Spoof", got)
	}
	if got := StripMissingRefNoticePrefix("__missing_ref__:"); got != "" {
		t.Fatalf("StripMissingRefNoticePrefix empty = %q, want empty", got)
	}

	// 5. RegisterEngineer retention with localization enabled and omission disabled:
	//    preserving an existing verbatim ratio (`10/10 failed`) MUST NOT mark a separate full date
	//    (`2026-10-10`) as covered, whereas localizing the full date into a second `10/10` or CJK date passes.
	retOpts := []ValidateOption{WithAllowCalendarDateLocalization(true)}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "10/10 failed. Release 2026-10-10", "10/10 failed", RegisterEngineer, nil, FormatPlain, retOpts...); res.Valid() {
		t.Fatalf("preserved verbatim ratio 10/10 falsely covered dropped date 2026-10-10")
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "10/10 failed. Release 2026-10-10", "10/10 failed. Release 10/10", RegisterEngineer, nil, FormatPlain, retOpts...); !res.Valid() {
		t.Fatalf("preserved ratio + localized second 10/10 should pass: diags=%+v dropped=%v mutated=%v", res.Diagnostics(), res.DroppedSymbols(), res.MutatedSymbols())
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "10/10 failed. Release 2026-10-10", "10/10 failed. Release 10\u670810\u65e5", RegisterEngineer, nil, FormatPlain, retOpts...); !res.Valid() {
		t.Fatalf("preserved ratio + localized CJK date should pass: diags=%+v dropped=%v mutated=%v", res.Diagnostics(), res.DroppedSymbols(), res.MutatedSymbols())
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "`10/10` failed. Release 2026-10-10", "10/10 failed", RegisterEngineer, nil, FormatPlain, retOpts...); res.Valid() {
		t.Fatalf("backticked source ratio 10/10 falsely covered dropped date 2026-10-10")
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "`10/10` failed. Release 2026-10-10", "`10/10` failed. Release 10/10", RegisterEngineer, nil, FormatPlain, retOpts...); !res.Valid() {
		t.Fatalf("backticked source ratio + localized second 10/10 should pass: diags=%+v dropped=%v mutated=%v", res.Diagnostics(), res.DroppedSymbols(), res.MutatedSymbols())
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "Release 2026-10-10", "Release 10/10", RegisterEngineer, []string{"10/10 failed"}, FormatPlain, retOpts...); !res.Valid() {
		t.Fatalf("optional snippet ratio 10/10 must not block localizing draft 2026-10-10 -> 10/10: diags=%+v dropped=%v mutated=%v", res.Diagnostics(), res.DroppedSymbols(), res.MutatedSymbols())
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "10/10 failed. Release 10\u670810\u65e5", "Release 10\u670810\u65e5", RegisterEngineer, nil, FormatPlain, retOpts...); res.Valid() {
		t.Fatalf("preserved CJK date 10\u670810\u65e5 falsely covered dropped short-slash ratio 10/10")
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "`score=10/10` 10/10 failed. Release 2026-10-10", "`score=10/10` 10/10 failed", RegisterEngineer, nil, FormatPlain, retOpts...); res.Valid() {
		t.Fatalf("embedded backtick score=10/10 falsely consumed standalone ratio reservation and covered 2026-10-10")
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "score=10/10 10/10 failed. Release 2026-10-10", "score=10/10 10/10 failed", RegisterEngineer, nil, FormatPlain, retOpts...); res.Valid() {
		t.Fatalf("unquoted score=10/10 falsely consumed standalone ratio reservation and covered 2026-10-10")
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "failed:10/10. Release 2026-10-10", "failed:10/10. Release 10/10", RegisterEngineer, nil, FormatPlain, retOpts...); !res.Valid() {
		t.Fatalf("colon-prefixed ratio + localized 10/10 should pass strict retention: diags=%+v dropped=%v mutated=%v", res.Diagnostics(), res.DroppedSymbols(), res.MutatedSymbols())
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "failed:10/10. Release 2026-10-10", "failed:10/10", RegisterEngineer, nil, FormatPlain, retOpts...); res.Valid() {
		t.Fatalf("colon-prefixed ratio alone must not cover dropped 2026-10-10")
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "10/10(passed). Release 2026-10-10", "10/10(passed). Release 10/10", RegisterEngineer, nil, FormatPlain, retOpts...); !res.Valid() {
		t.Fatalf("right-bracketed ratio 10/10(passed) must not consume standalone 10/10 localization quota: diags=%+v dropped=%v mutated=%v", res.Diagnostics(), res.DroppedSymbols(), res.MutatedSymbols())
	}
	if res := ValidateComposedOutputWithOptions(SlotTable{}, "score[0]=10/10. Release 2026-10-10", "score[0]=10/10. Release 10/10", RegisterEngineer, nil, FormatPlain, retOpts...); !res.Valid() {
		t.Fatalf("indexed assignment score[0]=10/10 must not consume standalone 10/10 localization quota: diags=%+v dropped=%v mutated=%v", res.Diagnostics(), res.DroppedSymbols(), res.MutatedSymbols())
	}
}

func TestStructuredIMCalendarLocalizationRapid(t *testing.T) {
	type validDateCase struct {
		raw       string
		localized string
		swapped   string
		wrongDay  string
		bareDay   string
	}
	validDates := []validDateCase{
		{"03-05", "3\u67085\u65e5", "5\u67083\u65e5", "3\u67086\u65e5", "5"},
		{"04-09", "4\u67089\u65e5", "9\u67084\u65e5", "4\u67088\u65e5", "9"},
		{"12-18", "12\u670818\u65e5", "18\u670812\u65e5", "12\u670819\u65e5", "18"},
		{"11-25", "11\u670825\u65e5", "25\u670811\u65e5", "11\u670824\u65e5", "25"},
		{"2026-03-05", "2026\u5e743\u67085\u65e5", "2026\u5e745\u67083\u65e5", "2026\u5e743\u67086\u65e5", "5"},
		{"2024/02/29", "2024\u5e742\u670829\u65e5", "2024\u5e7429\u67082\u65e5", "2024\u5e742\u670828\u65e5", "29"},
		{"2026.04.30", "2026\u5e744\u670830\u65e5", "2026\u5e7430\u67084\u65e5", "2026\u5e744\u670829\u65e5", "30"},
	}
	ratioOrRangeCases := [][2]string{
		{"3/5", "5"},
		{"1/10", "10"},
		{"2/20", "20"},
		{"1-3", "1"},
		{"8-10", "10"},
		{"10/10", "10-10"},
		{"10/10", "10\u670810\u65e5"},
		{"12/25", "12\u670825\u65e5"},
		{"03/05", "3\u67085\u65e5"},
	}
	identPairs := [][2]string{
		{"relay_ci", "relay_prod"},
		{"foo_bar", "foo_baz"},
		{"svc_alpha", "svc_beta"},
		{"1.0.35", "1.0.36"},
		{"v2.4.1", "v2.4.2"},
	}
	badURLs := []string{"https://evil.example.com/a", "http://unapproved.example.org/b"}
	badMentions := []string{"@Mallory", `<at user_id="ou_evil">Evil</at>`}
	imOpts := []ValidateOption{WithAllowOmitNonSlotASCII(true), WithAllowCalendarDateLocalization(true)}

	var localizedPassed, defaultBlocked, wrongDateRejected, swapRejected, countLeakRejected, ratioRejected, identMutRejected, imOmitPassed, urlRejected, mentionRejected int
	rapid.Check(t, func(rt *rapid.T) {
		dc := rapid.SampledFrom(validDates).Draw(rt, "validDate")
		rr := rapid.SampledFrom(ratioOrRangeCases).Draw(rt, "ratioOrRange")
		pair := rapid.SampledFrom(identPairs).Draw(rt, "identPair")
		badURL := rapid.SampledFrom(badURLs).Draw(rt, "badURL")
		badMention := rapid.SampledFrom(badMentions).Draw(rt, "badMention")

		draft := "Plan " + dc.raw + " for " + pair[0] + " with 7 metrics."
		// 1. Default ValidateComposedOutput (no opt-in) MUST reject localized date rewrite.
		locOut := "Plan " + dc.localized + " for " + pair[0] + " with 7 metrics."
		if res := ValidateComposedOutput(SlotTable{}, draft, locOut, RegisterEngineer, nil, FormatPlain); res.Valid() {
			rt.Fatalf("default ValidateComposedOutput unexpectedly accepted localized date %q -> %q", dc.raw, dc.localized)
		}
		defaultBlocked++

		// 2. Exact localized date passes with IM opt-in options.
		if res := ValidateComposedOutputWithOptions(SlotTable{}, draft, locOut, RegisterEngineer, nil, FormatPlain, imOpts...); !res.Valid() {
			rt.Fatalf("localized date %q -> %q rejected under IM opts: %+v", dc.raw, dc.localized, res.Diagnostics())
		}
		localizedPassed++

		// 3. Wrong calendar day MUST fail even with IM options.
		if res := ValidateComposedOutputWithOptions(SlotTable{}, draft, "Plan "+dc.wrongDay+" with 7 metrics.", RegisterEngineer, nil, FormatPlain, imOpts...); res.Valid() {
			rt.Fatalf("mutated date %q -> %q unexpectedly passed", dc.raw, dc.wrongDay)
		}
		wrongDateRejected++

		// 4. Swapped month/day MUST fail even with IM options.
		if res := ValidateComposedOutputWithOptions(SlotTable{}, draft, "Plan "+dc.swapped+" with 7 metrics.", RegisterEngineer, nil, FormatPlain, imOpts...); res.Valid() {
			rt.Fatalf("swapped date %q -> %q unexpectedly passed", dc.raw, dc.swapped)
		}
		swapRejected++

		// 5. Date digit injected into unrelated count MUST fail (no global bare-digit flattening!).
		if res := ValidateComposedOutputWithOptions(SlotTable{}, draft, "Need "+dc.bareDay+" metrics.", RegisterEngineer, nil, FormatPlain, imOpts...); res.Valid() {
			rt.Fatalf("date bare digit %q leaked into count from %q", dc.bareDay, dc.raw)
		}
		countLeakRejected++

		// 6. Ratios/ranges MUST NEVER leak components or convert slash<->dash.
		if res := ValidateComposedOutputWithOptions(SlotTable{}, "Status "+rr[0]+" items.", "Status "+rr[1]+" items.", RegisterEngineer, nil, FormatPlain, imOpts...); res.Valid() {
			rt.Fatalf("ratio/range bypass %q -> %q unexpectedly passed", rr[0], rr[1])
		}
		ratioRejected++

		// 7. Mutated identifier/semver MUST fail even with IM options.
		if res := ValidateComposedOutputWithOptions(SlotTable{}, draft, "Plan for "+pair[1]+" with 7 metrics.", RegisterEngineer, nil, FormatPlain, imOpts...); res.Valid() {
			rt.Fatalf("mutated symbol %q -> %q unexpectedly passed", pair[0], pair[1])
		}
		identMutRejected++

		// 8. IM compression omitting date + internal identifier passes cleanly.
		omitOut := "Can we schedule those 7 metrics this week?"
		if res := ValidateComposedOutputWithOptions(SlotTable{}, draft, omitOut, RegisterEngineer, nil, FormatPlain, imOpts...); !res.Valid() {
			rt.Fatalf("valid IM compression rejected: %+v", res.Diagnostics())
		}
		imOmitPassed++

		// 9. Fabricated URL and unauthorized @mention / raw <at> MUST fail even with IM options.
		if res := ValidateComposedOutputWithOptions(SlotTable{}, draft, omitOut+" "+badURL, RegisterEngineer, nil, FormatPlain, imOpts...); res.Valid() {
			rt.Fatalf("fabricated URL %q unexpectedly passed under IM options", badURL)
		}
		urlRejected++
		if res := ValidateComposedOutputWithOptions(SlotTable{}, draft, badMention+" "+omitOut, RegisterEngineer, nil, FormatPlain, imOpts...); res.Valid() {
			rt.Fatalf("unauthorized mention %q unexpectedly passed under IM options", badMention)
		}
		mentionRejected++
	})

	if localizedPassed == 0 || defaultBlocked == 0 || wrongDateRejected == 0 || swapRejected == 0 ||
		countLeakRejected == 0 || ratioRejected == 0 || identMutRejected == 0 || imOmitPassed == 0 ||
		urlRejected == 0 || mentionRejected == 0 {
		t.Fatalf("rapid coverage gap: loc=%d defBlock=%d wrongDate=%d swap=%d countLeak=%d ratio=%d mutIdent=%d omit=%d url=%d mention=%d",
			localizedPassed, defaultBlocked, wrongDateRejected, swapRejected, countLeakRejected,
			ratioRejected, identMutRejected, imOmitPassed, urlRejected, mentionRejected)
	}
}
