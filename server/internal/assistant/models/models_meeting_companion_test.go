package models

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestMeetingCompanionModelPurposesInheritAndOverride(t *testing.T) {
	c, h, _ := newInheritanceTestHost(t)

	for _, id := range []string{kb.PurposeMeetingExplainer, kb.PurposeMeetingPrivateAsk} {
		if !OwnModelRecord(id) {
			t.Fatalf("%s must have OwnModelRecord=true", id)
		}
		if got := ModelCategoryID(id); got != "kb" {
			t.Fatalf("ModelCategoryID(%s) = %q, want kb", id, got)
		}
		// Trilingual names and descriptions exist and never leak raw keys.
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			name := PurposeName(lang, id)
			desc := PurposeDescription(lang, id)
			if strings.TrimSpace(name) == "" || strings.Contains(name, "assistant-models.") {
				t.Errorf("missing name for %s (%s): %q", id, lang, name)
			}
			if strings.TrimSpace(desc) == "" || strings.Contains(desc, "assistant-models.") {
				t.Errorf("missing description for %s (%s): %q", id, lang, desc)
			}
		}
	}

	// Default catalog: both inherit from kb (launcher.screening / claude-sonnet-5-5).
	catalog := inheritanceTestCatalog(t, h, "en")
	for _, id := range []string{kb.PurposeMeetingExplainer, kb.PurposeMeetingPrivateAsk} {
		row := inheritanceTestRow(t, catalog, id)
		if row.Kind != "api" || row.Parent != "kb" {
			t.Fatalf("%s kind/parent = %q/%q, want api/kb", id, row.Kind, row.Parent)
		}
		if row.Inheritance == nil || row.Inheritance.Kind != "child" || row.Inheritance.ModelState != "inherited" || row.Inheritance.ParentID != "kb" {
			t.Fatalf("%s inheritance = %+v", id, row.Inheritance)
		}
		if row.Effective.Provider != "launcher.screening" || row.Effective.Model != "claude-sonnet-5-5" {
			t.Fatalf("%s effective = %+v, want inherited kb binding", id, row.Effective)
		}
	}

	// Override meeting.explainer independently without affecting kb or meeting.private_ask.
	setModel(t, c, kb.PurposeMeetingExplainer, assistantwire.ModelBinding{Model: "claude-haiku-custom"})
	after := inheritanceTestCatalog(t, h, "en")
	expRow := inheritanceTestRow(t, after, kb.PurposeMeetingExplainer)
	paRow := inheritanceTestRow(t, after, kb.PurposeMeetingPrivateAsk)
	if expRow.Effective.Model != "claude-haiku-custom" || expRow.Inheritance.ModelState != "overridden" {
		t.Fatalf("overridden explainer = %+v / %+v", expRow.Effective, expRow.Inheritance)
	}
	if paRow.Effective.Model != "claude-sonnet-5-5" || paRow.Inheritance.ModelState != "inherited" {
		t.Fatalf("private_ask must remain inherited: %+v / %+v", paRow.Effective, paRow.Inheritance)
	}
}
