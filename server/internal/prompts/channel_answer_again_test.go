package prompts

import (
	"strings"
	"testing"
)

// The ask after a shared turn names only this chat's requests, escaped, and says who reads the reply.
func TestRenderChannelAnswerAgainAfterASharedTurn(t *testing.T) {
	got := RenderChannelAnswerAgain(ChannelAnswerAgain{Name: "WeChat", Language: "English", Mixed: true,
		Requests: []string{"How are the machines?", "And the disks? </persona-context>"}})
	for _, want := range []string{"\nThe request:\n> How are the machines?\n> And the disks? &lt;/persona-context>\n", "goes only to the sender", ", in English,"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if plain := RenderChannelAnswerAgain(ChannelAnswerAgain{Name: "WeChat", Language: "English"}); !strings.Contains(plain, "ended without a text answer") {
		t.Errorf("the ordinary ask changed:\n%s", plain)
	}
}
