package lark

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/proto"
)

// A question card closed into the ended cards in a topic (#5461) is read once: free words written there after it are
// not taken as its answer, and the card is forgotten whatever the words were. (The words starting a turn and nothing
// being resolved is the assistant's TestTypedFreeAnswerInTopic.)
func TestEndedCardIsReadOnce(t *testing.T) {
	s := newTestService(t, newFakeHub())
	ctx := context.Background()
	free := proto.Interaction{ID: "ix_free", MachineID: "server", SessionID: "m1", Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "为什么？"}}}
	card := botCard{MessageID: "om_ix_free", Thread: "om_topic", Ix: free, At: time.Unix(1000, 0)}
	s.chat().book(ctx, func(b chatBook) {
		b.KeepCard(free.ID, &card)
		b.KeepCard(free.ID, nil) // it ended elsewhere: its card is closed (feishuInteractionEnded)
		b.NoteEnded(card)
	})
	c := s.chat()
	if _, ok := c.fbot().ended["ix_free"]; !ok {
		t.Fatal("the ended card was not kept for a late answer")
	}
	if c.botAnswerQuestion(ctx, "om_in3", "帮我看看别的", "oa_1", "om_topic", "") {
		t.Fatal("free words were taken as the ended card's answer")
	}
	if _, left := c.fbot().ended["ix_free"]; left {
		t.Fatal("the ended card was not forgotten after reading it once")
	}
}

func topicMessageRaw(chatID, threadID, rootID, parentID, msgID, text string, mentions []botcard.Mention) json.RawMessage {
	var ev botcard.MessageEvent
	ev.Sender.SenderType = "user"
	ev.Sender.SenderID.OpenID = "ou_owner"
	ev.Message.ChatType = "group"
	ev.Message.ChatID = chatID
	ev.Message.ThreadID = threadID
	ev.Message.RootID = rootID
	ev.Message.ParentID = parentID
	ev.Message.MessageID = msgID
	ev.Message.MessageType = "text"
	content, _ := json.Marshal(map[string]string{"text": text})
	ev.Message.Content = string(content)
	ev.Message.Mentions = mentions
	raw, _ := json.Marshal(ev)
	return raw
}

func newTopicAnswerEnv(t *testing.T, chats []string) (*Service, *fakeHub, *[]map[string]any, *map[string]proto.Interaction) {
	t.Helper()
	f, posts := feishuHub("ou_owner", time.Unix(100, 0))
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{
			Ready:    true,
			Enabled:  true,
			Owner:    "ou_owner",
			PairedAt: time.Unix(100, 0),
			Chats:    append([]string{"oc_dm"}, chats...),
			Features: FeishuFeatures{Main: true, Agents: true, Cards: true},
		}, nil
	})
	live := map[string]proto.Interaction{}
	f.answerApp(assistantwire.AppInteractions, InteractionsGet, func(p json.RawMessage) (any, error) {
		var req struct {
			ID string `json:"interaction_id"`
		}
		_ = json.Unmarshal(p, &req)
		if ix, ok := live[req.ID]; ok {
			return map[string]any{"ok": true, "interaction": ix}, nil
		}
		return map[string]any{"ok": false, "status": "expired"}, nil
	})
	s := newTestService(t, f)
	s.ch().main = "m1"
	s.ch().sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "m1"}}
	return s, f, posts, &live
}

func TestTopicTypedReplySettlesPendingQuestionCard(t *testing.T) {
	optionIx := func(id string) proto.Interaction {
		return proto.Interaction{
			ID: id, MachineID: "server", SessionID: "m1", Kind: proto.IxQuestion,
			CreatedAt: time.Unix(200, 0),
			Questions: []proto.Question{{
				Question: "Which database?",
				Options: []proto.QuestionOption{
					{Label: "SQLite"},
					{Label: "PostgreSQL"},
				},
			}},
		}
	}
	freeIx := func(id string) proto.Interaction {
		return proto.Interaction{
			ID: id, MachineID: "server", SessionID: "m1", Kind: proto.IxQuestion,
			CreatedAt: time.Unix(200, 0),
			Questions: []proto.Question{{Question: "Why change it?"}},
		}
	}

	cases := []struct {
		name       string
		ix         proto.Interaction
		replyText  string
		mentions   []botcard.Mention
		from       string
		wantAnswer string
		followUp   bool
	}{
		{
			name:       "option number in topic without mention (answer-only)",
			ix:         optionIx("ix_num"),
			replyText:  "2",
			from:       assistantwire.FeishuFromTopicAnswer,
			wantAnswer: "PostgreSQL",
		},
		{
			name:      "option name with leading @bot mention",
			ix:        optionIx("ix_label"),
			replyText: "@_user_1 SQLite",
			mentions: []botcard.Mention{{
				Key: "@_user_1", Name: "Persona", ID: botcard.UserID{OpenID: "ou_bot"},
			}},
			wantAnswer: "SQLite",
		},
		{
			name:       "free text for option question Other in topic",
			ix:         optionIx("ix_other"),
			replyText:  "Use DuckDB for local analytics",
			from:       assistantwire.FeishuFromTopicAnswer,
			wantAnswer: "Use DuckDB for local analytics",
		},
		{
			name:       "free text for open-ended question in topic",
			ix:         freeIx("ix_free"),
			replyText:  "To reduce latency",
			from:       assistantwire.FeishuFromTopicAnswer,
			wantAnswer: "To reduce latency",
		},
		{
			name:       "card posted under follow-up run anchor matches topic reply by thread_id",
			ix:         optionIx("ix_followup"),
			replyText:  "1",
			from:       assistantwire.FeishuFromTopicAnswer,
			wantAnswer: "SQLite",
			followUp:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, posts, live := newTopicAnswerEnv(t, []string{"oc_group_a"})
			ctx := context.Background()
			(*live)[tc.ix.ID] = tc.ix
			replyAnchor := "om_root_1"
			if tc.followUp {
				replyAnchor = "om_msg_2"
				s.chat().rememberTopicMessage(ctx, "oc_group_a", "omt_1", replyAnchor)
			}
			s.ch().route = func(proto.Interaction) assistantwire.AskRoute {
				return assistantwire.AskRoute{
					Driven: true,
					Topic:  &assistantwire.AskRun{ReplyTo: replyAnchor, To: feishuTarget{ChatID: "oc_group_a", InThread: true}},
				}
			}
			if err := s.chat().postInteractionCard(ctx, tc.ix); err != nil {
				t.Fatalf("postInteractionCard: %v", err)
			}

			raw := topicMessageRaw("oc_group_a", "omt_1", "om_root_1", "om_root_1", "om_reply_1", tc.replyText, tc.mentions)
			if err := s.layer.Message(ctx, FeishuMessage{Event: raw, Action: "oa_topic_1", From: tc.from}); err != nil {
				t.Fatalf("Message: %v", err)
			}
			s.layer.Wait(ctx)

			if len(s.ch().started) != 0 {
				t.Fatalf("typed answer started a turn: %+v", s.ch().started)
			}
			if len(s.ch().resolved) != 1 {
				t.Fatalf("resolved %+v, want 1", s.ch().resolved)
			}
			res := s.ch().resolved[0]
			if res.id != tc.ix.ID || res.action != "oa_topic_1" || res.r.Answers[tc.ix.Questions[0].Question] != tc.wantAnswer {
				t.Fatalf("resolved %+v, want id=%s answer=%q", res, tc.ix.ID, tc.wantAnswer)
			}
			updated := false
			for _, p := range *posts {
				if p["update"] == true && strings.Contains(p["card"].(string), tc.wantAnswer) {
					updated = true
				}
			}
			if !updated {
				t.Fatalf("question card was not updated with %q: %+v", tc.wantAnswer, *posts)
			}
		})
	}
}

func TestTopicAnswerOnlySilentDropWhenNoPendingOrEndedCard(t *testing.T) {
	t.Run("no waiting card drops silently without turn or note", func(t *testing.T) {
		s, f, _, _ := newTopicAnswerEnv(t, []string{"oc_strict"})
		ctx := context.Background()
		raw := topicMessageRaw("oc_strict", "omt_1", "om_root_1", "om_root_1", "om_casual_1", "sounds good", nil)
		if err := s.layer.Message(ctx, FeishuMessage{Event: raw, Action: "oa_1", From: assistantwire.FeishuFromTopicAnswer}); err != nil {
			t.Fatalf("Message: %v", err)
		}
		s.layer.Wait(ctx)
		if len(s.ch().started) != 0 || len(s.ch().resolved) != 0 || len(f.appParams(AppFeishu, FeishuText)) != 0 {
			t.Fatalf("unmatched answer-only had side effects: started=%+v resolved=%+v notes=%+v",
				s.ch().started, s.ch().resolved, f.appParams(AppFeishu, FeishuText))
		}
		if got := s.chat().topicMessage(ctx, "oc_strict", "omt_1"); got != "" {
			t.Fatalf("unmatched answer-only recorded topic anchor %q", got)
		}
	})

	t.Run("already ended card in ended ledger drops silently", func(t *testing.T) {
		s, f, _, _ := newTopicAnswerEnv(t, []string{"oc_strict"})
		ctx := context.Background()
		ix := proto.Interaction{
			ID: "ix_done", MachineID: "server", SessionID: "m1", Kind: proto.IxQuestion,
			Questions: []proto.Question{{Question: "Ship?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
		}
		card := botCard{MessageID: "om_card_done", Thread: "omt_1", ChatID: "oc_strict", Ix: ix, At: time.Unix(1000, 0)}
		s.chat().book(ctx, func(b chatBook) { b.NoteEnded(card) })

		raw := topicMessageRaw("oc_strict", "omt_1", "om_root_1", "om_root_1", "om_late_1", "1", nil)
		if err := s.layer.Message(ctx, FeishuMessage{Event: raw, Action: "oa_2", From: assistantwire.FeishuFromTopicAnswer}); err != nil {
			t.Fatalf("Message: %v", err)
		}
		s.layer.Wait(ctx)
		if len(s.ch().started) != 0 || len(s.ch().resolved) != 0 || len(f.appParams(AppFeishu, FeishuText)) != 0 {
			t.Fatalf("ended card answer-only had side effects: started=%+v resolved=%+v notes=%+v",
				s.ch().started, s.ch().resolved, f.appParams(AppFeishu, FeishuText))
		}
	})

	t.Run("expired card on hub closes silently with no reply note or turn", func(t *testing.T) {
		s, f, posts, _ := newTopicAnswerEnv(t, []string{"oc_strict"})
		ctx := context.Background()
		ix := proto.Interaction{
			ID: "ix_expired", MachineID: "server", SessionID: "m1", Kind: proto.IxQuestion,
			Questions: []proto.Question{{Question: "Ship?", Options: []proto.QuestionOption{{Label: "Yes"}}}},
		}
		// Keep in b.cards but omit from live map so InteractionsGet reports expired.
		s.chat().book(ctx, func(b chatBook) {
			b.KeepCard(ix.ID, &botCard{MessageID: "om_card_exp", Thread: "omt_1", ChatID: "oc_strict", Ix: ix, At: time.Unix(1000, 0)})
		})

		raw := topicMessageRaw("oc_strict", "omt_1", "om_root_1", "om_root_1", "om_exp_reply", "1", nil)
		if err := s.layer.Message(ctx, FeishuMessage{Event: raw, Action: "oa_3", From: assistantwire.FeishuFromTopicAnswer}); err != nil {
			t.Fatalf("Message: %v", err)
		}
		s.layer.Wait(ctx)
		if len(s.ch().started) != 0 || len(s.ch().resolved) != 0 || len(f.appParams(AppFeishu, FeishuText)) != 0 {
			t.Fatalf("expired card answer-only had side effects: started=%+v resolved=%+v notes=%+v",
				s.ch().started, s.ch().resolved, f.appParams(AppFeishu, FeishuText))
		}
		if len(*posts) != 1 || (*posts)[0]["update"] != true || (*posts)[0]["message_id"] != "om_card_exp" {
			t.Fatalf("stale card was not silently closed: %+v", *posts)
		}
	})
}

func TestTopicTypedReplyStrictIsolationAcrossChatsAndTopics(t *testing.T) {
	s, _, _, live := newTopicAnswerEnv(t, []string{"oc_group_a", "oc_group_b"})
	ctx := context.Background()
	ix := proto.Interaction{
		ID: "ix_iso", MachineID: "server", SessionID: "m1", Kind: proto.IxQuestion,
		CreatedAt: time.Unix(200, 0),
		Questions: []proto.Question{{
			Question: "Deploy?",
			Options:  []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}},
		}},
	}
	(*live)[ix.ID] = ix
	s.chat().book(ctx, func(b chatBook) {
		b.KeepCard(ix.ID, &botCard{MessageID: "om_card_a1", Thread: "om_root_1", ChatID: "oc_group_a", Ix: ix, At: time.Unix(1000, 0)})
	})

	// 1. Different topic in the same group (answer-only): must not settle ix_iso and must not start a turn.
	rawOtherTopic := topicMessageRaw("oc_group_a", "omt_2", "om_root_2", "om_root_2", "om_other_topic", "1", nil)
	if err := s.layer.Message(ctx, FeishuMessage{Event: rawOtherTopic, Action: "oa_1", From: assistantwire.FeishuFromTopicAnswer}); err != nil {
		t.Fatalf("other topic: %v", err)
	}
	// 2. Different group reusing identical thread/root IDs (answer-only): must not settle ix_iso.
	rawOtherChat := topicMessageRaw("oc_group_b", "omt_1", "om_root_1", "om_root_1", "om_other_chat", "1", nil)
	if err := s.layer.Message(ctx, FeishuMessage{Event: rawOtherChat, Action: "oa_2", From: assistantwire.FeishuFromTopicAnswer}); err != nil {
		t.Fatalf("other chat: %v", err)
	}
	// 3. Owner DM root chat: must not steal the group topic card.
	var dmEv botcard.MessageEvent
	dmEv.Sender.SenderType = "user"
	dmEv.Sender.SenderID.OpenID = "ou_owner"
	dmEv.Message.ChatType, dmEv.Message.ChatID, dmEv.Message.MessageID = "p2p", "oc_dm", "om_dm_1"
	dmEv.Message.MessageType, dmEv.Message.Content = "text", `{"text":"1"}`
	rawDM, _ := json.Marshal(dmEv)
	if err := s.layer.Message(ctx, FeishuMessage{Event: rawDM, Action: "oa_3"}); err != nil {
		t.Fatalf("dm: %v", err)
	}
	s.layer.Wait(ctx)

	if len(s.ch().resolved) != 0 {
		t.Fatalf("cross-topic/cross-chat/DM reply settled ix_iso: %+v", s.ch().resolved)
	}
	// Only the DM message should have started a turn; the two answer-only misses stayed silent.
	if len(s.ch().started) != 1 || s.ch().started[0].messageID != "om_dm_1" {
		t.Fatalf("started turns %+v, want only om_dm_1", s.ch().started)
	}

	// 4. Reply in the exact matching group + topic settles ix_iso cleanly.
	rawMatch := topicMessageRaw("oc_group_a", "omt_1", "om_root_1", "om_root_1", "om_match", "1", nil)
	if err := s.layer.Message(ctx, FeishuMessage{Event: rawMatch, Action: "oa_4", From: assistantwire.FeishuFromTopicAnswer}); err != nil {
		t.Fatalf("match: %v", err)
	}
	s.layer.Wait(ctx)
	if len(s.ch().resolved) != 1 || s.ch().resolved[0].id != "ix_iso" || s.ch().resolved[0].r.Answers["Deploy?"] != "Yes" {
		t.Fatalf("matching topic reply did not settle ix_iso: %+v", s.ch().resolved)
	}
}

func TestTopicTypedReplyNormalMentionStartsTurnAndIgnoresNonQuestions(t *testing.T) {
	s, _, _, live := newTopicAnswerEnv(t, []string{"oc_strict"})
	ctx := context.Background()

	// Seed non-question cards (plan, permission, screen) and a multi-question card in the topic.
	nonAnswerable := []proto.Interaction{
		{ID: "ix_plan", MachineID: "server", SessionID: "m1", Kind: proto.IxPlan, Plan: "Deploy plan"},
		{ID: "ix_perm", MachineID: "server", SessionID: "m1", Kind: proto.IxPermission, ToolName: "Bash"},
		{ID: "ix_scr", MachineID: "server", SessionID: "m1", Kind: proto.IxScreen, Screen: "Confirm?"},
		{ID: "ix_multi", MachineID: "server", SessionID: "m1", Kind: proto.IxQuestion, Questions: []proto.Question{
			{Question: "Q1?", Options: []proto.QuestionOption{{Label: "A"}}},
			{Question: "Q2?", Options: []proto.QuestionOption{{Label: "B"}}},
		}},
	}
	for i, ix := range nonAnswerable {
		(*live)[ix.ID] = ix
		s.chat().book(ctx, func(b chatBook) {
			b.KeepCard(ix.ID, &botCard{
				MessageID: "om_nonq_" + ix.ID, Thread: "omt_1", ChatID: "oc_strict",
				Ix: ix, At: time.Unix(int64(1000+i), 0),
			})
		})
	}

	// Answer-only reply must never settle plan/permission/screen/multi-question cards and must not start a turn.
	rawAnsOnly := topicMessageRaw("oc_strict", "omt_1", "om_root_1", "om_root_1", "om_try_approve", "1", nil)
	if err := s.layer.Message(ctx, FeishuMessage{Event: rawAnsOnly, Action: "oa_1", From: assistantwire.FeishuFromTopicAnswer}); err != nil {
		t.Fatalf("answer-only: %v", err)
	}
	s.layer.Wait(ctx)
	if len(s.ch().resolved) != 0 || len(s.ch().started) != 0 {
		t.Fatalf("non-question cards acted on answer-only: resolved=%+v started=%+v", s.ch().resolved, s.ch().started)
	}

	// Regular @bot message in the same topic ignores non-question cards and starts a normal turn.
	rawMention := topicMessageRaw("oc_strict", "omt_1", "om_root_1", "om_root_1", "om_normal_turn", "@_user_1 check build status", []botcard.Mention{{
		Key: "@_user_1", Name: "Persona", ID: botcard.UserID{OpenID: "ou_bot"},
	}})
	if err := s.layer.Message(ctx, FeishuMessage{Event: rawMention, Action: "oa_2"}); err != nil {
		t.Fatalf("normal mention: %v", err)
	}
	s.layer.Wait(ctx)
	if len(s.ch().resolved) != 0 {
		t.Fatalf("normal mention settled non-question card: %+v", s.ch().resolved)
	}
	if len(s.ch().started) != 1 || s.ch().started[0].messageID != "om_normal_turn" {
		t.Fatalf("normal @bot topic message did not start turn: %+v", s.ch().started)
	}
}
