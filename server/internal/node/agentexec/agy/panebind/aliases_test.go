package panebind_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestApplyConversationAliases(t *testing.T) {
	const (
		agent    = "agy"
		convRow  = "agy-" + migPbTestID
		otherRow = "agy-" + migPbOtherTestID
	)

	t.Run("cap_and_skip_listed_panes", func(t *testing.T) {
		var earlier []string
		for i := 20; i >= 1; i-- {
			earlier = append(earlier, fmt.Sprintf("agy-w1-p%d", i))
		}
		list := []proto.Session{
			{SessionID: convRow, Agent: agent},
			{SessionID: "agy-w1-p19", Agent: agent},
		}
		panebind.ApplyConversationAliases(list, nil, map[string][]string{migPbTestID: earlier}, agent, 8)
		want := []string{"agy-w1-p20", "agy-w1-p18", "agy-w1-p17", "agy-w1-p16", "agy-w1-p15", "agy-w1-p14", "agy-w1-p13", "agy-w1-p12"}
		if got := list[0].Aliases(); !slices.Equal(got, want) {
			t.Fatalf("aliases = %v, want %v", got, want)
		}
		if got := list[1].Aliases(); got != nil {
			t.Fatalf("listed pane row named aliases %v", got)
		}
	})

	t.Run("pane_row_names_native_and_two_panes_omit_companion_alias", func(t *testing.T) {
		list := []proto.Session{
			{SessionID: "agy-w1-p1", Agent: agent},
			{SessionID: "agy-w1-p2", Agent: agent},
			{SessionID: otherRow, Agent: agent},
		}
		panebind.ApplyConversationAliases(
			list,
			map[string]string{"agy-w1-p1": migPbTestID, "agy-w1-p2": migPbTestID},
			map[string][]string{migPbOtherTestID: {"agy-w1-p9"}},
			agent,
			8,
		)
		if got := list[0].Aliases(); got != nil {
			t.Fatalf("conflicted pane 1 got aliases %v", got)
		}
		if got := list[1].Aliases(); got != nil {
			t.Fatalf("conflicted pane 2 got aliases %v", got)
		}
		if got := list[2].Aliases(); !slices.Equal(got, []string{"agy-w1-p9"}) {
			t.Fatalf("other row aliases = %v, want [agy-w1-p9]", got)
		}
	})
}

// Migrated from server/internal/node/agyaliases_test.go (#41307 / #33387, W13-4G).
// RememberPanes keeps the DefaultShownLimit pane rows listed last, skips cleared rows, and
// ApplyConversationAliases names at most DefaultAliasesLimit recent non-listed panes in stable order.
func TestAgyAliasesNameTheRecentPanes(t *testing.T) {
	var shown map[string]panebind.ShownPane
	at := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	pane := func(i int) string { return fmt.Sprintf("agy-w1-p%d", i) }
	for i := range panebind.DefaultShownLimit + 2 {
		shown, _ = panebind.RememberPanes(shown, map[string]string{pane(i): migPbTestID}, at.Add(time.Duration(i)*time.Second), panebind.DefaultShownLimit, nil)
	}
	if len(shown) != panebind.DefaultShownLimit {
		t.Fatalf("%d panes remembered, want %d", len(shown), panebind.DefaultShownLimit)
	}
	for _, i := range []int{0, 1} {
		if _, ok := shown[pane(i)]; ok {
			t.Fatalf("the oldest pane %s was kept", pane(i))
		}
	}
	// A cleared conversation must not be recorded in shown.
	shown, _ = panebind.RememberPanes(shown, map[string]string{"agy-w1-cleared": migPbOtherTestID}, at.Add(time.Hour), panebind.DefaultShownLimit, func(id, conv string) bool {
		return id == "agy-w1-cleared" && conv == migPbOtherTestID
	})
	if _, ok := shown["agy-w1-cleared"]; ok {
		t.Fatal("cleared pane row was recorded in shown")
	}
	apply := func() []proto.Session {
		var earlier map[string][]string
		shown, earlier = panebind.RememberPanes(shown, nil, at.Add(2*time.Hour), panebind.DefaultShownLimit, nil)
		list := []proto.Session{{SessionID: "agy-" + migPbTestID, Agent: "agy"}, {SessionID: pane(panebind.DefaultShownLimit), Agent: "agy"}}
		panebind.ApplyConversationAliases(list, nil, earlier, "agy", panebind.DefaultAliasesLimit)
		return list
	}
	list := apply()
	var want []string
	for i := panebind.DefaultShownLimit + 1; len(want) < panebind.DefaultAliasesLimit; i-- {
		if i != panebind.DefaultShownLimit { // listed: its row's id, not an alias
			want = append(want, pane(i))
		}
	}
	if got := list[0].Aliases(); !slices.Equal(got, want) {
		t.Fatalf("aliases %v, want %v", got, want)
	}
	if got := list[1].Aliases(); got != nil {
		t.Fatalf("a pane listed under its own id named %v", got)
	}
	again := apply()
	if !slices.Equal(again[0].Aliases(), list[0].Aliases()) {
		t.Fatalf("repeated call changed alias order: %v vs %v", again[0].Aliases(), list[0].Aliases())
	}
}
