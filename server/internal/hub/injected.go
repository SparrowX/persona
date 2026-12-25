package hub

import (
	"github.com/nwverse/persona/server/internal/hub/transcripttext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// withInjected marks Persona-authored user lines before items leave the hub. The projection lives in its own
// component because the hub root package has a no-growth line ratchet.
func (h *Hub) withInjected(items []proto.Item) []proto.Item {
	return transcripttext.Project(items, h.userLang(), h.taskByTitle)
}

// injectedLine keeps existing root tests on the same localized projection.
func injectedLine(l i18n.Lang, in *proto.Injected) string {
	return transcripttext.Line(l, in)
}

// taskByTitle is the open task titled title; "" when none or several.
func (h *Hub) taskByTitle(title string) string {
	tl := &h.todoLinks
	tl.mu.RLock()
	defer tl.mu.RUnlock()
	id := ""
	for _, l := range tl.links {
		if !l.Task || l.Title != title {
			continue
		}
		if id != "" && id != l.TodoID {
			return ""
		}
		id = l.TodoID
	}
	return id
}
