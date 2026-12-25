package taskapp

import (
	"slices"

	"github.com/nwverse/persona/server/internal/prompts"
)

// WithOutOfBounds appends to an Agent's first message what its task forbids: the task's own bounds, then those its
// to-do's brief adds (a rerun or a spawned part names none itself). inHandoff: the message opens with a context
// handoff, which lists the brief's bounds already. Without bounds the message is unchanged.
func WithOutOfBounds(message string, own, brief []string, inHandoff bool) string {
	bounds := slices.Clone(own)
	for _, bound := range brief {
		if !inHandoff && !slices.Contains(bounds, bound) {
			bounds = append(bounds, bound)
		}
	}
	if len(bounds) == 0 {
		return message
	}
	return message + "\n\n" + prompts.RenderTaskOutOfBounds(bounds)
}
