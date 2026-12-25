package light

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPiModelMetadata(t *testing.T) {
	image, noImage := true, false
	for _, tc := range []struct {
		name, api, id string
		known         []proto.ProviderModel
		want          Model
	}{
		{"unknown Claude", "anthropic-messages", "claude-x", nil,
			Model{ID: "claude-x", Name: "claude-x", ContextWindow: 200000, MaxTokens: 32000, Reasoning: true, Input: []string{"text", "image"}}},
		{"unknown other", "openai-responses", "other", nil,
			Model{ID: "other", Name: "other", ContextWindow: 128000, MaxTokens: 32000, Input: []string{"text"}}},
		{"reported capabilities", "openai-responses", "other", []proto.ProviderModel{{ID: "other", Name: "Other", ContextWindow: 64000, MaxOutputTokens: 24000, ImageInput: &image, AllEfforts: []string{"minimal"}}},
			Model{ID: "other", Name: "Other", ContextWindow: 64000, MaxTokens: 24000, Reasoning: true, Input: []string{"text", "image"}}},
		{"explicit no image or thinking", "anthropic-messages", "claude-x", []proto.ProviderModel{{ID: "claude-x", ImageInput: &noImage, NoEffort: true, Efforts: []string{"high"}, AllEfforts: []string{"max"}}},
			Model{ID: "claude-x", Name: "claude-x", ContextWindow: 200000, MaxTokens: 32000, Input: []string{"text"}}},
		{"output capped at window", "openai-responses", "other", []proto.ProviderModel{{ID: "other", ContextWindow: 10000, MaxOutputTokens: 20000}},
			Model{ID: "other", Name: "other", ContextWindow: 10000, MaxTokens: 10000, Input: []string{"text"}}},
		{"unknown fields retain old estimates", "anthropic-messages", "other", []proto.ProviderModel{{ID: "other", ContextWindow: 40000, Efforts: []string{"low"}}},
			Model{ID: "other", Name: "other", ContextWindow: 40000, MaxTokens: 10000, Reasoning: true, Input: []string{"text"}}},
		{"unmatched metadata", "openai-responses", "gpt-5-x", []proto.ProviderModel{{ID: "another", MaxOutputTokens: 3, ImageInput: &image, NoEffort: true}},
			Model{ID: "gpt-5-x", Name: "gpt-5-x", ContextWindow: 128000, MaxTokens: 32000, Reasoning: true, Input: []string{"text"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := modelOf(tc.api, tc.id, tc.known); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("modelOf() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Model Settings › Agents counts only when it names a provider pi has here, and a model that provider lists.
func TestPiDefaultOf(t *testing.T) {
	providers := []Provider{{ID: "persona-gw", Launcher: "gw", Model: "m1", Models: []Model{{ID: "m1"}, {ID: "m2"}}}}
	for _, c := range []struct {
		launcher, model string
		want            *Default
	}{
		{"gw", "", &Default{Provider: "persona-gw", Model: "m1"}},
		{"gw", "m2[1m]", &Default{Provider: "persona-gw", Model: "m2"}},
		{"gw", "elsewhere", nil},
		{"claude", "", nil},
	} {
		got := DefaultOf(providers, c.launcher, c.model, "")
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s/%s: %+v, want %+v", c.launcher, c.model, got, c.want)
		}
	}
}
