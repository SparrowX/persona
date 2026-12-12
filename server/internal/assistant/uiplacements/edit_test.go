package uiplacements_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

func TestClientEditsRequireAcceptedAndRecommendedHosts(t *testing.T) {
	owner := domaintest.Ok(t, uiplacements.ParseOwner("hub_public", "example-hub", "layout-manager"))
	revision := domaintest.Ok(t, uiplacements.ParseRevision("current"))
	fresh := domaintest.Ok(t, uiplacements.ParseRevision("fresh"))
	digest := domaintest.Ok(t, uiplacements.ParseDigest("recommendation"))
	region := domaintest.Ok(t, uiplacements.ParseKey("core/composer.actions"))
	meter := domaintest.Ok(t, uiplacements.ParseKey("core/composer.context-meter"))
	model := domaintest.Ok(t, uiplacements.ParseKey("core/composer.model"))
	web, ios := uiplacements.ParseLabel("web"), uiplacements.ParseLabel("ios")
	entry := func(id uiplacements.Key, hosts ...uiplacements.Label) uiplacements.Entry {
		var group uiplacements.Label
		binding := uiplacements.NewBinding(group, hosts)
		presentation := uiplacements.NewEntryPresentation(opt.Some(uiplacements.ParseVisibility("pinned")), opt.None[uiplacements.Slot](), opt.None[uiplacements.EntryVariant]())
		return uiplacements.NewEntry(id, opt.Some(binding), presentation)
	}
	sheet := func(hosts ...uiplacements.Label) uiplacements.Sheet {
		location := uiplacements.NewLocation(uiplacements.ParseScope("global"), region)
		entries := []uiplacements.Entry{entry(meter, hosts...), entry(model, web, ios)}
		var style uiplacements.Style
		bucket := domaintest.Ok(t, uiplacements.RestoreBucket(location, entries, nil, style))
		return domaintest.Ok(t, uiplacements.RestoreSheet([]uiplacements.Bucket{bucket}))
	}
	target := func(scope string, id uiplacements.Key) uiplacements.Target {
		return uiplacements.NewTarget(uiplacements.NewLocation(uiplacements.ParseScope(scope), region), opt.Some(id))
	}
	slot := domaintest.Ok(t, uiplacements.ParseSlot("inline"))
	variant := domaintest.Ok(t, uiplacements.ParseEntryVariant("ring"))
	compact := target("ios:compact", meter)
	choices := []uiplacements.EntryChoices{
		uiplacements.NewEntryChoices(compact, []uiplacements.Slot{slot}, []uiplacements.EntryVariant{variant}, nil),
	}
	decide := func(accepted, recommended uiplacements.Sheet, commands ...uiplacements.Command) outcome.Of[uiplacements.Layout, uiplacements.Fail] {
		var overrides uiplacements.Sheet
		layout := uiplacements.NewLayout(owner, revision, accepted, overrides)
		rec := domaintest.Ok(t, uiplacements.NewRecommendation(digest, recommended, nil, choices))
		return uiplacements.Decide(layout, rec, uiplacements.NewBatch(owner, revision, commands), fresh)
	}
	webOnly, both := sheet(web), sheet(web, ios)
	hide := func(target uiplacements.Target) uiplacements.Command {
		return uiplacements.NewSetVisibility(target, uiplacements.ParseVisibility("hidden"))
	}
	adopt := uiplacements.NewAdoption(revision, digest, []uiplacements.Confirmation{
		uiplacements.NewConfirmation(compact, uiplacements.ParseLeaf("binding")),
	})
	for _, test := range []struct {
		name        string
		accepted    uiplacements.Sheet
		recommended uiplacements.Sheet
		command     uiplacements.Command
		want        string
	}{
		{"not accepted", webOnly, both, hide(compact), "invalid invalid_operation visibility"},
		{"no longer offered", both, webOnly, hide(compact), "invalid invalid_operation visibility"},
		{"inapplicable move", webOnly, both, uiplacements.NewMoveBefore(compact, model), "invalid invalid_operation order"},
		{"inapplicable anchor", both, webOnly, uiplacements.NewMoveBefore(target("ios:compact", model), meter), "conflict anchor_unavailable"},
		{"inapplicable adoption", webOnly, webOnly, adopt, "invalid invalid_operation confirmation"},
		{"slot not accepted", webOnly, both, uiplacements.NewSetSlot(compact, slot), "invalid invalid_operation slot"},
		{"variant not offered on host", both, webOnly, uiplacements.NewSetEntryVariant(compact, variant), "invalid invalid_operation entryVariant"},
		{"slot for another scope", both, both, uiplacements.NewSetSlot(target("ios:regular", meter), slot), "invalid invalid_operation slot"},
		{"variant for another entry", both, both, uiplacements.NewSetEntryVariant(target("ios:compact", model), variant), "invalid invalid_operation entryVariant"},
		{"empty host set", sheet(), both, hide(target("global", meter)), "invalid invalid_operation visibility"},
		{"no shared host", sheet(ios), webOnly, hide(target("regular", meter)), "invalid invalid_operation visibility"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := domaintest.Fails(t, decide(test.accepted, test.recommended, test.command)); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
	for _, scope := range []string{"global", "regular", "compact", "web:regular"} {
		domaintest.Ok(t, decide(webOnly, both, hide(target(scope, meter))))
	}
	domaintest.Ok(t, decide(webOnly, both, adopt, hide(compact), uiplacements.NewMoveBefore(compact, model)))
	domaintest.Ok(t, decide(webOnly, both, adopt, uiplacements.NewSetSlot(compact, slot), uiplacements.NewSetEntryVariant(compact, variant)))

	t.Run("reset can remove a previously supported anchor", func(t *testing.T) {
		moved := domaintest.Ok(t, decide(both, both, uiplacements.NewMoveBefore(target("ios:compact", model), meter)))
		clearOrder := uiplacements.NewClearOverride(uiplacements.NewConfirmation(compact, uiplacements.ParseLeaf("order")))
		batch := uiplacements.NewBatch(owner, fresh, []uiplacements.Command{clearOrder})
		rec := domaintest.Ok(t, uiplacements.NewRecommendation(digest, webOnly, nil, nil))
		next := domaintest.Ok(t, uiplacements.ParseRevision("reset"))
		domaintest.Ok(t, uiplacements.Decide(moved, rec, batch, next))
	})
}
