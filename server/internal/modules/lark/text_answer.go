package lark

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// botAnswerQuestion lets the owner's next plain message answer a waiting single-question card (IxQuestion)
// in the same Feishu topic, matching options via channel.MatchOption or taking free text inside the topic (#4675, #5436).
// Plans, permissions, forms, and terminal dialogs take no typed answer; ended cards are noted once in b.ended.
type topicAnswerScope struct {
	chatID, threadID, root, parent, messageID, text, action string
	answerOnly                                              bool // unmentioned topic replies admitted solely for pending questions
}

func (s core) botAnswerQuestion(ctx context.Context, messageID, text, action, root, parent string) bool {
	return s.botAnswerQuestionIn(ctx, topicAnswerScope{messageID: messageID, text: text, action: action, root: root, parent: parent})
}

func (s core) botAnswerQuestionIn(ctx context.Context, sc topicAnswerScope) bool {
	text := strings.TrimSpace(sc.text)
	if sc.action == "" || text == "" {
		return false
	}
	isGroup := sc.chatID != ""
	inTopic := isGroup || sc.root != "" || sc.parent != ""
	if isGroup && sc.threadID == "" && sc.root == "" && sc.parent == "" {
		return false // group messages never match unscoped cards
	}
	var noteTo feishuTarget
	if isGroup {
		noteTo = feishuTarget{ChatID: sc.chatID, InThread: true, NoDetour: true}
	}
	note := func(msg string) {
		if !sc.answerOnly {
			s.botNoteTo(ctx, noteTo, sc.messageID, msg)
		}
	}
	inScope := func(c botCard) bool {
		return typedAnswerable(c) && c.ChatID == sc.chatID && (!inTopic || cardInTopic(c, sc.threadID, sc.root, sc.parent))
	}
	b := s.fbot()
	b.mu.Lock()
	var card, gone botCard
	for _, c := range b.cards {
		if inScope(c) && (card.Ix.ID == "" || c.At.After(card.At)) {
			card = c
		}
	}
	now := b.clock()
	for id, e := range b.ended {
		switch {
		case now.Sub(e.at) >= endedAskFor:
			delete(b.ended, id)
		case !sc.answerOnly && inScope(e.card):
			delete(b.ended, id) // read once: whatever this message is, what comes after it is not a late answer
			if gone.Ix.ID == "" || e.card.At.After(gone.At) {
				gone = e.card
			}
		}
	}
	b.mu.Unlock()
	if !sc.answerOnly && gone.Ix.ID != "" && (card.Ix.ID == "" || gone.At.After(card.At)) {
		if _, ok := channel.MatchOption(gone.Ix.Questions[0], text); !ok {
			return false
		}
		note(i18n.T(s.botLang(ctx), "assistant-channels_plugin.answered_elsewhere"))
		return true
	}
	if card.Ix.ID == "" {
		return false
	}
	ix := card.Ix
	answer, matched := channel.MatchOption(ix.Questions[0], text)
	if !matched {
		if !inTopic {
			return false // in root DM, non-option text stays a normal chat message (#5436)
		}
		answer = text
	}
	l := s.botLang(ctx)
	endCard := func(key string) bool {
		handled := s.h.EndedText(l, key, "assistant-feishu_cards.handled")
		if sc.answerOnly {
			_ = s.botUpdateCard(ctx, card.MessageID, s.answeredCard(ctx, ix, handled))
			return false
		}
		s.botCardDoneIn(ctx, noteTo, card.MessageID, ix, handled)
		note(s.h.EndedText(l, key, "assistant-channels_plugin.answered_elsewhere"))
		return true
	}
	var got struct {
		OK          bool              `json:"ok"`
		Status      string            `json:"status"`
		Reason      string            `json:"reason"`
		Interaction proto.Interaction `json:"interaction"`
	}
	if err := s.appCallTo(ctx, assistantwire.AppInteractions, InteractionsGet, map[string]any{"interaction_id": ix.ID}, &got); err != nil {
		s.logf("bots: typed answer %s: %v", ix.ID, err)
		return false
	}
	if !got.OK {
		s.takeBotCardOccurrence(ix.ID, ix)
		return endCard(botcard.EndedKey(got.Status, got.Reason))
	}
	if differentBotCardOccurrence(ix, got.Interaction) {
		note(i18n.T(l, "assistant-channels_plugin.answered_elsewhere"))
		return !sc.answerOnly
	}
	r := proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: answer}}
	if got.Interaction.CanQueueAnswer {
		resp := s.submitQueueableQuestion(ctx, got.Interaction, r, sc.action)
		ok := resp.Toast != nil && (resp.Toast.Type == "info" || resp.Toast.Type == "success")
		if resp.Toast != nil && resp.Toast.Content != "" && (!sc.answerOnly || ok) {
			s.botNoteTo(ctx, noteTo, sc.messageID, resp.Toast.Content)
		}
		return !sc.answerOnly || ok
	}
	current, had, same := s.takeBotCardOccurrence(ix.ID, ix)
	if !same {
		note(i18n.T(l, "assistant-channels_plugin.answered_elsewhere"))
		return !sc.answerOnly
	}
	var expected *time.Time
	if !ix.CreatedAt.IsZero() {
		expected = &ix.CreatedAt
	}
	switch receipt, err := s.h.ResolveInteractionAt(ctx, ix.ID, r, sc.action, expected); {
	case err != nil:
		s.logf("bots: typed answer %s: %v", ix.ID, err)
		if had {
			s.botRestoreCard(ctx, ix.ID, current)
		}
		note(i18n.T(l, "assistant-channels_plugin.answer_not_sent", i18n.Args{"error": clip(oneLine(err.Error()), 200)}))
		return !sc.answerOnly
	case !receipt.OK:
		return endCard(receipt.EndedKey())
	default:
		s.botCardDoneIn(ctx, noteTo, card.MessageID, ix, s.h.ResolutionText(l, ix, r))
	}
	return true
}

func typedAnswerable(c botCard) bool {
	return c.Ix.Kind == proto.IxQuestion && len(c.Ix.Questions) == 1 && c.MessageID != ""
}

type endedCard struct {
	card botCard
	at   time.Time
}

func (b *feishuBook) noteEndedLocked(c botCard) {
	now := b.clock()
	for id, e := range b.ended {
		if now.Sub(e.at) >= endedAskFor {
			delete(b.ended, id)
		}
	}
	if b.ended == nil {
		b.ended = map[string]endedCard{}
	}
	b.ended[c.Ix.ID] = endedCard{card: c, at: now}
}

// cardInTopic reports whether a topic message replies to c or shares its Feishu thread/run anchor.
func cardInTopic(c botCard, threadID, root, parent string) bool {
	if c.MessageID != "" && (c.MessageID == root || c.MessageID == parent) {
		return true
	}
	return c.Thread != "" && ((threadID != "" && c.Thread == threadID) || (root != "" && c.Thread == root) || (parent != "" && c.Thread == parent))
}
