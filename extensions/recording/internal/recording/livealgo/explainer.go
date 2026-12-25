package livealgo

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	livewire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo/wire"
)

// Strong contract aliases so callers name them livealgo.<Type>.
type (
	ExplainerCandidate = livewire.ExplainerCandidate
	ExplanationID      = livewire.ExplanationID
	ExplainerRef       = livewire.ExplainerRef
	PrivateAskTurn     = livewire.PrivateAskTurn
)

const (
	MaxExplainerTermRunes = 120
	MaxExplainerBodyRunes = 800
	MaxExplainerPerRound  = 5
)

// NormalizeTermKey produces a canonical deduplication key for a concept/term across the whole meeting.
// It collapses whitespace, lowercases ASCII/Unicode letters, strips punctuation/separators and any trailing
// parenthetical expansion (for example, "KV-Cache (Key-Value Cache)" -> "kv cache").
func NormalizeTermKey(term string) string {
	s := strings.TrimSpace(strings.ToValidUTF8(term, ""))
	if s == "" {
		return ""
	}
	// Strip parenthetical expansions when a non-empty leading term exists.
	for _, open := range []string{"(", "（"} {
		if idx := strings.Index(s, open); idx > 0 {
			prefix := strings.TrimSpace(s[:idx])
			if utf8.RuneCountInString(prefix) >= 2 {
				s = prefix
			}
		}
	}
	var b strings.Builder
	prevSpace := true
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			prevSpace = false
		case unicode.IsSpace(r) || r == '-' || r == '_' || r == '/' || r == '.' || r == ':' || r == '+':
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// ExplainerWindow extracts unseen transcript lines from cursor onward (bounded by maxRunes)
// along with up to contextBack preceding non-empty lines for continuity.
func ExplainerWindow(segs []Segment, cursor, contextBack, maxRunes int) (priorLines, newLines []Segment, newChars, nextCursor int) {
	if cursor < 0 {
		cursor = 0
	}
	if cursor > len(segs) {
		cursor = len(segs)
	}
	if maxRunes <= 0 {
		maxRunes = 6000
	}
	if contextBack > 0 && cursor > 0 {
		for i := cursor - 1; i >= 0 && len(priorLines) < contextBack; i-- {
			if strings.TrimSpace(segs[i].Text) == "" {
				continue
			}
			priorLines = append(priorLines, segs[i])
		}
		for i, j := 0, len(priorLines)-1; i < j; i, j = i+1, j-1 {
			priorLines[i], priorLines[j] = priorLines[j], priorLines[i]
		}
	}
	nextCursor = cursor
	for i := cursor; i < len(segs); i++ {
		nextCursor = i + 1
		txt := strings.TrimSpace(segs[i].Text)
		if txt == "" {
			continue
		}
		n := utf8.RuneCountInString(txt)
		if len(newLines) > 0 && newChars+n > maxRunes {
			nextCursor = i
			break
		}
		newLines = append(newLines, segs[i])
		newChars += n
	}
	return priorLines, newLines, newChars, nextCursor
}

// ExplainerClock formats the wall-clock [HH:MM] when startedAt is set, or falls back to relative [m:ss].
func ExplainerClock(startedAt time.Time, at float64, zone *time.Location) string {
	if math.IsNaN(at) || math.IsInf(at, 0) || at < 0 {
		at = 0
	}
	if !startedAt.IsZero() {
		loc := zone
		if loc == nil {
			loc = time.UTC
		}
		return startedAt.Add(time.Duration(at * float64(time.Second))).In(loc).Format("15:04")
	}
	return MeetingClock(at)
}

// BuildExplainerPrompts builds the system and user messages for one real-time auto-explanation pass.
func BuildExplainerPrompts(title, sceneContext, lang string, startedAt time.Time, zone *time.Location,
	priorLines, newLines []Segment, existingTerms []string) (system, user string) {
	var sys strings.Builder
	sys.WriteString("You are a silent real-time companion helping the listener understand difficult or unfamiliar concepts during a live meeting, lecture, or talk.\n")
	sys.WriteString("Your notes are private to the listener only.\n\n")
	sys.WriteString("Selection rules (be strict — high signal, zero noise):\n")
	sys.WriteString("- ONLY select genuinely difficult, specialized, or unfamiliar technical/academic/domain terms, acronyms, research methods, project-specific jargon, or dense non-obvious concepts that appear in the NEW transcript lines.\n")
	sys.WriteString("- Skip everyday words, common business clichés, greetings, filler, or concepts already listed under ALREADY EXPLAINED.\n")
	sys.WriteString("- If there are NO genuinely difficult new concepts in the new lines, return {\"items\": []}. Returning an empty array is normal and preferred over padding.\n")
	sys.WriteString("- Return at most 4 items per batch, deduplicated.\n")
	sys.WriteString("- For each item:\n")
	sys.WriteString("  - \"term\": the concise term, acronym, or concept name as spoken (preserve canonical spelling).\n")
	sys.WriteString("  - \"at\": the numeric timestamp in seconds (from the matching NEW line's `at=<sec>` tag).\n")
	sys.WriteString("  - \"explanation\": 1 to 3 clear, intuitive sentences explaining what it means and why it matters in this context.\n")
	if strings.TrimSpace(lang) != "" {
		fmt.Fprintf(&sys, "- Write explanations in %s unless the context explicitly asks for another language.\n", strings.TrimSpace(lang))
	} else {
		sys.WriteString("- Write explanations in the primary language used by the transcript/context.\n")
	}
	sys.WriteString("\nOutput ONLY valid JSON matching: {\"items\": [{\"term\": \"...\", \"at\": 123.4, \"explanation\": \"...\"}]}")

	var usr strings.Builder
	if strings.TrimSpace(title) != "" {
		fmt.Fprintf(&usr, "Session title: %s\n", TopicLine(title))
	}
	if strings.TrimSpace(sceneContext) != "" {
		fmt.Fprintf(&usr, "Listener context / focus guidance:\n%s\n", strings.TrimSpace(sceneContext))
	}
	if len(existingTerms) > 0 {
		usr.WriteString("\nALREADY EXPLAINED (do NOT repeat any of these or close variants):\n")
		for _, t := range existingTerms {
			fmt.Fprintf(&usr, "- %s\n", TopicLine(t))
		}
	}
	if len(priorLines) > 0 {
		usr.WriteString("\nRecent prior context (for continuity only; do not extract terms solely from here):\n")
		for _, sg := range priorLines {
			fmt.Fprintf(&usr, "[%s at=%.1f] %s\n", ExplainerClock(startedAt, sg.Start, zone), sg.Start, TopicLine(sg.Text))
		}
	}
	usr.WriteString("\nNEW transcript lines to analyze:\n")
	for _, sg := range newLines {
		fmt.Fprintf(&usr, "[%s at=%.1f] %s\n", ExplainerClock(startedAt, sg.Start, zone), sg.Start, TopicLine(sg.Text))
	}
	return sys.String(), usr.String()
}

// ParseExplainerOutput defensively extracts, cleans, clamps, and deduplicates concept explanations
// from raw model text or JSON. Empty or invalid payloads safely return nil.
func ParseExplainerOutput(raw []byte, startedAt time.Time, zone *time.Location, minAt, maxAt float64, existingNorm map[string]bool, maxPerRound int) []ExplainerCandidate {
	if maxPerRound <= 0 {
		maxPerRound = MaxExplainerPerRound
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return nil
	}
	if i, j := strings.IndexByte(text, '{'), strings.LastIndexByte(text, '}'); i >= 0 && j > i {
		text = text[i : j+1]
	}
	var doc struct {
		Items []struct {
			Term        string   `json:"term"`
			At          *float64 `json:"at"`
			Explanation string   `json:"explanation"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil || len(doc.Items) == 0 {
		return nil
	}
	if minAt < 0 {
		minAt = 0
	}
	if maxAt < minAt {
		maxAt = minAt
	}
	seen := make(map[string]bool, len(existingNorm)+len(doc.Items))
	for k, v := range existingNorm {
		if v {
			seen[k] = true
		}
	}
	var out []ExplainerCandidate
	for _, it := range doc.Items {
		if len(out) >= maxPerRound {
			break
		}
		term := clipExplainerRunes(TopicLine(it.Term), MaxExplainerTermRunes)
		body := clipExplainerRunes(strings.TrimSpace(strings.ToValidUTF8(it.Explanation, "")), MaxExplainerBodyRunes)
		if term == "" || body == "" {
			continue
		}
		norm := NormalizeTermKey(term)
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		at := maxAt
		if it.At != nil && !math.IsNaN(*it.At) && !math.IsInf(*it.At, 0) {
			at = *it.At
			if at < minAt {
				at = minAt
			}
			if at > maxAt {
				at = maxAt
			}
		}
		out = append(out, ExplainerCandidate{
			Term:        term,
			NormKey:     norm,
			At:          math.Round(at*10) / 10,
			Clock:       ExplainerClock(startedAt, at, zone),
			Explanation: body,
		})
	}
	return out
}

func clipExplainerRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return strings.TrimSpace(string(r[:max]))
}

// BuildPrivateAskPrompts builds the system and user messages for an independent direct private Q&A turn.
func BuildPrivateAskPrompts(title, sceneContext, lang string, startedAt time.Time, zone *time.Location,
	lines []Segment, explanations []ExplainerRef, ref *ExplainerRef, history []PrivateAskTurn, question string) (system, user string) {
	var sys strings.Builder
	sys.WriteString("You are a fast, private companion answering the listener's side questions during a live meeting, lecture, or talk.\n")
	sys.WriteString("Only the listener sees your answer; nothing is shared with the room or saved to public minutes.\n")
	sys.WriteString("Guidelines:\n")
	sys.WriteString("- Answer directly, clearly, and concisely (usually 1 short paragraph or crisp bullet points unless depth is asked for).\n")
	sys.WriteString("- Ground your answer in what was just said in the live transcript and any auto-explanations, and draw on general domain knowledge when the user asks for intuition, examples, or background.\n")
	sys.WriteString("- If the user asks about a specific detail that was not yet stated in the transcript, say so plainly rather than fabricating quotes.\n")
	if strings.TrimSpace(lang) != "" {
		fmt.Fprintf(&sys, "- Reply in the language of the user's question (default %s if ambiguous).\n", strings.TrimSpace(lang))
	} else {
		sys.WriteString("- Reply in the same language as the user's question.\n")
	}

	var usr strings.Builder
	if strings.TrimSpace(title) != "" {
		fmt.Fprintf(&usr, "Session title: %s\n", TopicLine(title))
	}
	if strings.TrimSpace(sceneContext) != "" {
		fmt.Fprintf(&usr, "Context / background:\n%s\n", strings.TrimSpace(sceneContext))
	}
	if len(lines) > 0 {
		usr.WriteString("\nRecent live transcript:\n")
		for _, sg := range lines {
			if strings.TrimSpace(sg.Text) == "" {
				continue
			}
			fmt.Fprintf(&usr, "[%s] %s\n", ExplainerClock(startedAt, sg.Start, zone), TopicLine(sg.Text))
		}
	}
	if len(explanations) > 0 {
		usr.WriteString("\nConcepts explained so far in this session:\n")
		start := 0
		if len(explanations) > 20 {
			start = len(explanations) - 20
		}
		for _, ex := range explanations[start:] {
			clock := ex.Clock
			if clock == "" {
				clock = ExplainerClock(startedAt, ex.At, zone)
			}
			fmt.Fprintf(&usr, "- [%s] %s: %s\n", clock, TopicLine(ex.Term), TopicLine(ex.Explanation))
		}
	}
	if ref != nil && strings.TrimSpace(ref.Term) != "" {
		clock := ref.Clock
		if clock == "" {
			clock = ExplainerClock(startedAt, ref.At, zone)
		}
		fmt.Fprintf(&usr, "\nThe listener is specifically following up on this explanation card:\n- [%s] %s", clock, TopicLine(ref.Term))
		if strings.TrimSpace(ref.Explanation) != "" {
			fmt.Fprintf(&usr, ": %s", TopicLine(ref.Explanation))
		}
		usr.WriteByte('\n')
	}
	if len(history) > 0 {
		usr.WriteString("\nEarlier private Q&A in this session:\n")
		start := 0
		if len(history) > 12 {
			start = len(history) - 12
		}
		for _, turn := range history[start:] {
			if turn.RefTerm != "" {
				fmt.Fprintf(&usr, "Q (about %s): %s\n", TopicLine(turn.RefTerm), TopicLine(turn.Question))
			} else {
				fmt.Fprintf(&usr, "Q: %s\n", TopicLine(turn.Question))
			}
			fmt.Fprintf(&usr, "A: %s\n", strings.TrimSpace(turn.Answer))
		}
	}
	usr.WriteString("\nListener's question:\n")
	usr.WriteString(strings.TrimSpace(question))
	return sys.String(), usr.String()
}
