package integration_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

// The first message of a new dispatch carries every out_of_bounds entry right after the acceptance criteria, in the
// full and the slim prompt. Without any, the message is the same as before.
func TestFirstDispatchCarriesOutOfBounds(t *testing.T) {
	const criterion = "Include the test result."
	bounds := []string{"Do not change the wire schema.", "Leave the release branch alone."}
	for _, mode := range []struct {
		name     string
		slim     bool
		criteria string
	}{
		{"full", false, prompts.RenderTaskDoneWhen([]string{criterion})},
		{"slim", true, prompts.RenderSlimTaskDoneWhen([]string{criterion}, "English")},
	} {
		t.Run(mode.name, func(t *testing.T) {
			dispatch := func(outOfBounds []string) string {
				t.Helper()
				s, h := newReadonlyFollowupService(t)
				requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant?manager=assistant", map[string]any{"prompt_worker_slim": mode.slim})
				out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
					"title": "Inspect", "readonly": false, "role": "worker", "machine": "box", "cwd": "/code/app",
					"workspace": "none", "permission": "bypassPermissions", "why": "The code is on this computer",
					"user_requested": true, "prompt": "Investigate the example.",
					"done_when": []string{criterion}, "out_of_bounds": outOfBounds,
				}}})
				if err != nil {
					t.Fatalf("task_plan: %s (%v)", out, err)
				}
				waitWorkspaceCond(t, "the dispatched Agent", func() bool { return h.cleanupStarts() == 1 })
				h.wsMu.Lock()
				defer h.wsMu.Unlock()
				prompt, _ := h.backendStarts[0]["prompt"].(string)
				return prompt
			}
			got, without := dispatch(bounds), dispatch(nil)
			for _, bound := range bounds {
				if strings.Count(got, "- "+bound+"\n") != 1 {
					t.Errorf("first message should list %q once:\n%s", bound, got)
				}
			}
			if strings.Contains(without, "Out of bounds") || strings.Count(without, mode.criteria) != 1 {
				t.Fatalf("a task without bounds should only have its criteria:\n%s", without)
			}
			if want := strings.Replace(without, mode.criteria, mode.criteria+"\n\n"+prompts.RenderTaskOutOfBounds(bounds), 1); got != want {
				t.Errorf("bounds should follow the criteria and change nothing else\n--- got ---\n%s\n--- want ---\n%s", got, want)
			}
		})
	}
}
