package panebind

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultShownLimit is how many recently listed agy pane rows are remembered in memory.
	DefaultShownLimit = 256
	// DefaultAliasesLimit is the maximum number of aliases named on a single conversation row.
	DefaultAliasesLimit = 8
)

// ShownPane records the conversation an agy pane row last showed and when it was listed.
type ShownPane struct {
	conversation string
	at           time.Time
}

// NewShownPane constructs a ShownPane record.
func NewShownPane(conversation string, at time.Time) ShownPane {
	return ShownPane{conversation: conversation, at: at}
}

// Conversation returns the conversation ID last shown by the pane row.
func (s ShownPane) Conversation() string { return s.conversation }

// RememberPanes updates shown with panes as of now (skipping rows for which isCleared reports true),
// bounds shown to the limit most recent entries, and returns earlier non-current pane rows grouped by
// conversation, newest first (ties broken by row ID).
func RememberPanes(shown map[string]ShownPane, panes map[string]string, now time.Time, limit int, isCleared func(id, conversation string) bool) (map[string]ShownPane, map[string][]string) {
	if len(panes) == 0 && len(shown) == 0 {
		return shown, nil
	}
	if shown == nil {
		shown = make(map[string]ShownPane, len(panes))
	}
	for id, conversation := range panes {
		if isCleared != nil && isCleared(id, conversation) {
			continue
		}
		shown[id] = ShownPane{conversation: conversation, at: now}
	}
	newest := func(a, b string) int {
		return cmp.Or(shown[b].at.Compare(shown[a].at), strings.Compare(a, b))
	}
	if limit > 0 {
		if over := len(shown) - limit; over > 0 {
			ids := slices.SortedFunc(maps.Keys(shown), newest)
			for _, id := range ids[len(ids)-over:] {
				delete(shown, id)
			}
		}
	}
	earlier := map[string][]string{}
	for id, e := range shown {
		if _, present := panes[id]; !present {
			earlier[e.conversation] = append(earlier[e.conversation], id)
		}
	}
	for _, ids := range earlier {
		slices.SortFunc(ids, newest)
	}
	return shown, earlier
}

// conversationAliases retains the native conversation name and recent panes
// whose names are not claimed by a current row.
func conversationAliases(have []string, native string, earlier []string, listed map[string]int, limit int) []string {
	var names []string
	if _, present := listed[native]; !present {
		names = append(names, native)
	}
	for _, id := range earlier {
		if _, present := listed[id]; !present && len(names) < limit {
			names = append(names, id)
		}
	}
	all := slices.Clip(have)
	for _, id := range names {
		if !slices.Contains(have, id) {
			all = append(all, id)
		}
	}
	return all
}

// ApplyConversationAliases attaches conversation aliases onto each listed row in list, given the current pane-to-conversation
// mapping and earlier pane rows grouped by conversation. When two live panes claim the same conversation, neither pane row
// receives the companion's native id as an alias.
func ApplyConversationAliases(list []proto.Session, panes map[string]string, earlier map[string][]string, agent string, limit int) {
	if len(panes) == 0 && len(earlier) == 0 {
		return
	}
	prefix := agent + "-"
	listed := map[string]int{}
	for i := range list {
		if id := list[i].SessionID; strings.HasPrefix(id, prefix) {
			listed[id] = i
		}
	}
	paneOf := make(map[string]string, len(panes)) // conversation -> the pane row showing it ("" when two do)
	for id, conversation := range panes {
		if _, two := paneOf[conversation]; two {
			id = ""
		}
		paneOf[conversation] = id
		if _, ok := earlier[conversation]; !ok {
			if earlier == nil {
				earlier = map[string][]string{}
			}
			earlier[conversation] = nil
		}
	}
	for conversation, before := range earlier {
		own := prefix + conversation
		row, ownListed := listed[own] // the companion's row when it is listed, else the pane's
		if !ownListed {
			var ok bool
			if row, ok = listed[paneOf[conversation]]; !ok {
				continue // the conversation is not listed
			}
		}
		s := &list[row]
		s.SetAliases(conversationAliases(s.Aliases(), own, before, listed, limit))
	}
}
