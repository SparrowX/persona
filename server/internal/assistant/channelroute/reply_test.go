package channelroute

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

func TestChannelAnchorKeepsNewerAdmissionAcrossRoutes(t *testing.T) {
	first := assistantwire.ChannelAnchor{Contribution: "example", ReplyTo: "first", TopicID: "topic-1", Sequence: 1}
	latest := assistantwire.ChannelAnchor{Contribution: "another", ReplyTo: "latest", TopicID: "topic-2", Sequence: 2}
	var anchors Anchors
	anchors = anchors.With("machine", "session", latest)
	anchors = anchors.With("machine", "session", first)
	if got, ok := anchors.Lookup("machine", "session"); !ok || got != latest {
		t.Fatalf("late delivery replaced the newest anchor: %+v", got)
	}
	if _, ok := anchors.Lookup("other-machine", "session"); ok {
		t.Fatal("a same-named session on a different machine received an anchor")
	}
	unbound := anchors.Without(first.Contribution)
	if got, ok := unbound.Lookup("machine", "session"); !ok || got != latest {
		t.Fatalf("unbinding a different contribution erased the latest anchor: %+v", got)
	}
	if _, ok := unbound.Without(latest.Contribution).Lookup("machine", "session"); ok {
		t.Fatal("an unbound channel kept its anchor")
	}
}

func TestChannelReplyRejectsAdditionalAndMalformedArguments(t *testing.T) {
	for _, args := range []string{
		`{"text":"ok","chat":"other"}`, `{"text":"ok","reply_to":"other"}`, `{"text":"ok","contribution":"other"}`,
		`{"text":"ok","thread":"other"}`, `{"text":"ok","ref":null}`, `{"text":"ok","ref":3}`, `{"text":"ok","ref":" "}`,
		`{"ref":"only-a-ref"}`, `{"text":" "}`, `{"text":"first","text":"second"}`, `{"Text":"ok"}`, `{} {}`,
		`{"text":"ok","anchor":null}`, `{"text":"ok","anchor":" "}`, `{"text":"ok","anchor":3}`,
	} {
		if _, _, _, err := parseReply([]byte(args)); err == nil {
			t.Errorf("accepted invalid arguments %s", args)
		}
	}
}

func TestChannelReplyScopesExplicitRefsToTheirAnchor(t *testing.T) {
	anchor := assistantwire.ChannelAnchor{Contribution: "example", ReplyTo: "message"}
	ref := replyRef(anchor, "result")
	if ref != replyRef(anchor, "result") || ref == replyRef(anchor, "another-reply") {
		t.Fatal("a ref must identify exactly one reply under an anchor")
	}
	if ref == replyRef(assistantwire.ChannelAnchor{Contribution: "another", ReplyTo: anchor.ReplyTo}, "result") ||
		ref == replyRef(assistantwire.ChannelAnchor{Contribution: anchor.Contribution, ReplyTo: "another-message"}, "result") {
		t.Fatal("a ref must be scoped to the contribution and incoming message")
	}
}

func TestChannelReplySendsUniqueAndRepeatableRefs(t *testing.T) {
	var anchors Anchors
	anchors = anchors.With("machine", "session", assistantwire.ChannelAnchor{Contribution: "example", ReplyTo: "latest", Sequence: 2})
	var refs []string
	send := func(anchor assistantwire.ChannelAnchor, id string, reply channel.SendParams) error {
		if anchor.Contribution != "example" || id != "" || reply.ReplyTo != "latest" || reply.Text != "Result" || reply.Kind != channel.OutAnswer || reply.Ref == "" {
			t.Fatalf("unexpected reply: %+v %+v", anchor, reply)
		}
		refs = append(refs, reply.Ref)
		return nil
	}
	for _, args := range []string{
		`{"text":"Result"}`, `{"text":"Result"}`, `{"text":"Result","ref":"final"}`, `{"text":"Result","ref":"final"}`,
	} {
		if _, err := anchors.SendReply("machine", "session", []byte(args), send); err != nil {
			t.Fatal(err)
		}
	}
	if len(refs) != 4 || refs[0] == refs[1] || refs[0] == refs[2] || refs[1] == refs[2] || refs[2] != refs[3] {
		t.Fatalf("wanted two independent refs and a repeatable explicit ref: %q", refs)
	}
}
