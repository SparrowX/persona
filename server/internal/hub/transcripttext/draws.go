package transcripttext

import (
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The features a reading client declares, in client_hello or X-Persona-Features, for what it draws by itself
// (proto.FeatureToolViews is another).
const (
	FeatureCardRing         = "persona_card_ring"
	FeatureMarkdownCloseout = "closeout.markdown.v1"
	// FeatureVisualizations: the client draws a visualization item, the HTML page of a reply. A client without it is
	// told of the page in the reply's words.
	FeatureVisualizations = "visualizations"
)

// Draws is what one reading client draws by itself. ClientItems writes the rest in a form every client shows.
type Draws struct{ ring, markdownCloseout, toolViews, visualizations bool }

// DrawsOf is what a client of platform draws that declared the features has says.
func DrawsOf(platform string, has func(feature string) bool) Draws {
	return Draws{ring: has(FeatureCardRing), markdownCloseout: has(FeatureMarkdownCloseout), toolViews: has(proto.FeatureToolViews),
		// The web and HarmonyOS showed the kind before there was a feature to declare: builds without it show it too.
		visualizations: has(FeatureVisualizations) || platform == "web" || platform == "harmony"}
}

// ClientItems is items as a client that draws draws gets them. The node's slice is shared and never modified.
func ClientItems(l i18n.Lang, draws Draws, items []proto.Item) []proto.Item {
	items = ToolViewItems(draws.toolViews, CardItems(l, draws.ring, draws.markdownCloseout, items))
	if draws.visualizations {
		return items
	}
	return textfmt.PagesInWords(items, func(title string) string {
		return T(l, "visualization_elsewhere", i18n.Args{"title": i18n.Verbatim(title)})
	})
}
