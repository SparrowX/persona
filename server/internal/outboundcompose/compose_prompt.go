package outboundcompose

import (
	"strings"

	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type coreComposeConfig struct {
	systemPrompt string
	imPrompt     string
	docPrompt    string
}

// CoreComposeOption configures per-call options for CoreCompose.
type CoreComposeOption func(*coreComposeConfig)

// WithSystemPrompt sets the explicit model system prompt rendered from the prompt catalog.
func WithSystemPrompt(prompt string) CoreComposeOption {
	return func(c *coreComposeConfig) {
		c.systemPrompt = strings.TrimSpace(prompt)
	}
}

// WithSurfacePrompts supplies the catalog-rendered IM and document system prompts so CoreCompose
// selects the matching surface prompt based on IsDocSurface(intent, env).
func WithSurfacePrompts(imPrompt, docPrompt string) CoreComposeOption {
	return func(c *coreComposeConfig) {
		c.imPrompt = strings.TrimSpace(imPrompt)
		c.docPrompt = strings.TrimSpace(docPrompt)
	}
}

// IsDocSurface reports whether the outbound intent or envelope targets a document write surface.
func IsDocSurface(intent OutboundIntent, env visiblewrite.Envelope) bool {
	return intent.Recipient().Audience() == AudienceDoc || env.Channel() == visiblewrite.ChannelDoc
}

func resolveCoreSystemPrompt(isDoc bool, opts []CoreComposeOption) string {
	var cfg coreComposeConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.systemPrompt != "" {
		return cfg.systemPrompt
	}
	if isDoc {
		return cfg.docPrompt
	}
	return cfg.imPrompt
}
