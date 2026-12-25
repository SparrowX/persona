package wa

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// defaultAgentReplySuffix ends every /agent reply unless agent_reply_suffix says otherwise.
	defaultAgentReplySuffix = "🤖 AI 代答，仅供参考"
	// legacyAgentReplySuffix matches legacy/Feishu replies so they never re-trigger.
	legacyAgentReplySuffix = "🤖"
	// feishuDefaultAgentReplySuffix is also recognized on incoming text so copied/migrated replies never loop.
	feishuDefaultAgentReplySuffix = "> 🤖 AI 代答，仅供参考"

	// whatsappAgentChunkRunes caps each outgoing WhatsApp message chunk below WhatsApp's 4096-rune limit,
	// leaving safe headroom for continuation headers, closed code fences, and the AI reply footer.
	whatsappAgentChunkRunes = 3600
	whatsappMaxRunes        = 4096
)

var (
	mdBoldDoubleStar = regexp.MustCompile(`\*\*([^\n*]+?)\*\*`)
	mdBoldDoubleUnd  = regexp.MustCompile(`__([^\n_]+?)__`)
	mdStrikeDouble   = regexp.MustCompile(`~~([^\n~]+?)~~`)
	mdHeadingPrefix  = regexp.MustCompile(`^(#{1,6})\s+(.+)$`)
)

// formatWhatsAppText adapts Markdown into clean WhatsApp-readable formatting while keeping fenced
// and inline code blocks untouched.
func formatWhatsAppText(md string) string {
	s := strings.ReplaceAll(strings.TrimSpace(md), "\r\n", "\n")
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	for _, line := range lines {
		if codeFence(line) {
			inFence = !inFence
			out = append(out, line)
			continue
		}
		if inFence {
			out = append(out, line)
			continue
		}
		out = append(out, formatWhatsAppLine(line))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func formatWhatsAppLine(line string) string {
	if m := mdHeadingPrefix.FindStringSubmatch(line); m != nil {
		title := strings.TrimSpace(m[2])
		if title != "" {
			return "*" + formatInlineOutsideCode(title) + "*"
		}
	}
	// Strip leading Markdown blockquote prefix from a standalone footer line (e.g. "> 🤖 AI 代答，仅供参考").
	if strings.HasPrefix(line, "> ") && strings.Contains(line, "🤖") {
		line = strings.TrimPrefix(line, "> ")
	}
	return formatInlineOutsideCode(line)
}

func formatInlineOutsideCode(line string) string {
	if !strings.Contains(line, "`") {
		return convertWhatsAppInline(line)
	}
	var b strings.Builder
	rest := line
	for {
		idx := strings.IndexByte(rest, '`')
		if idx < 0 {
			b.WriteString(convertWhatsAppInline(rest))
			break
		}
		b.WriteString(convertWhatsAppInline(rest[:idx]))
		after := rest[idx+1:]
		end := strings.IndexByte(after, '`')
		if end < 0 {
			b.WriteString(rest[idx:])
			break
		}
		b.WriteString(rest[idx : idx+1+end+1])
		rest = after[end+1:]
	}
	return b.String()
}

func convertWhatsAppInline(s string) string {
	s = mdBoldDoubleStar.ReplaceAllString(s, "*$1*")
	s = mdBoldDoubleUnd.ReplaceAllString(s, "*$1*")
	s = mdStrikeDouble.ReplaceAllString(s, "~$1~")
	return s
}

// whatsappAgentReply formats text with suffix (separated by a blank line) for WhatsApp delivery.
// It removes any duplicate footer already written by the model and adapts Markdown for WhatsApp.
func whatsappAgentReply(text, suffix string) string {
	body := formatWhatsAppText(withoutFooter(text, suffix))
	cleanSuffix := formatWhatsAppText(suffix)
	if cleanSuffix == "" {
		return body
	}
	if body == "" {
		return cleanSuffix
	}
	return body + "\n\n" + cleanSuffix
}

// splitWhatsAppReply formats a possibly long reply into one or more WhatsApp-sized messages,
// preserving fenced code blocks across splits and placing the AI reply footer at the end of each
// sent chunk (so every outgoing message carries the self-trigger guard and attribution).
func splitWhatsAppReply(text, suffix string, maxChunkRunes int) []string {
	if maxChunkRunes <= 0 || maxChunkRunes > whatsappMaxRunes-200 {
		maxChunkRunes = whatsappAgentChunkRunes
	}
	body := formatWhatsAppText(withoutFooter(text, suffix))
	cleanSuffix := formatWhatsAppText(suffix)
	if body == "" {
		if cleanSuffix == "" {
			return nil
		}
		return []string{cleanSuffix}
	}
	footerCost := 0
	if cleanSuffix != "" {
		footerCost = utf8.RuneCountInString(cleanSuffix) + 2 // "\n\n" + suffix
	}
	full := body
	if cleanSuffix != "" {
		full = body + "\n\n" + cleanSuffix
	}
	if utf8.RuneCountInString(full) <= whatsappMaxRunes {
		return []string{full}
	}

	budget := maxChunkRunes - footerCost
	if budget < 200 {
		budget = 200
	}
	rawChunks := splitPreservingFences(body, budget)
	out := make([]string, 0, len(rawChunks))
	for _, chunk := range rawChunks {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" {
			continue
		}
		if cleanSuffix != "" {
			chunk = chunk + "\n\n" + cleanSuffix
		}
		out = append(out, chunk)
	}
	if len(out) == 0 && cleanSuffix != "" {
		out = append(out, cleanSuffix)
	}
	return out
}

func splitPreservingFences(text string, limit int) []string {
	if utf8.RuneCountInString(text) <= limit {
		return []string{text}
	}
	lines := strings.Split(text, "\n")
	var chunks []string
	var cur []string
	curRunes := 0
	openFence := ""

	flush := func() {
		if len(cur) == 0 {
			return
		}
		part := strings.Join(cur, "\n")
		if openFence != "" {
			part += "\n```"
		}
		chunks = append(chunks, strings.TrimSpace(part))
		cur = nil
		curRunes = 0
		if openFence != "" {
			cur = append(cur, openFence)
			curRunes = utf8.RuneCountInString(openFence)
		}
	}

	for _, line := range lines {
		lineRunes := utf8.RuneCountInString(line)
		// If a single line exceeds limit, split it cleanly on rune boundaries.
		if lineRunes > limit-16 {
			if len(cur) > 0 && !(len(cur) == 1 && openFence != "" && cur[0] == openFence) {
				flush()
			}
			runes := []rune(line)
			step := max(limit-32, 64)
			for len(runes) > 0 {
				take := min(len(runes), step)
				seg := string(runes[:take])
				runes = runes[take:]
				if curRunes > 0 && curRunes+1+take > limit {
					flush()
				}
				cur = append(cur, seg)
				if curRunes == 0 {
					curRunes = take
				} else {
					curRunes += 1 + take
				}
				if len(runes) > 0 {
					flush()
				}
			}
			continue
		}

		addCost := lineRunes
		if len(cur) > 0 {
			addCost++ // '\n'
		}
		fenceCloseReserve := 0
		if openFence != "" {
			fenceCloseReserve = 4 // "\n```"
		}
		if len(cur) > 0 && curRunes+addCost+fenceCloseReserve > limit {
			flush()
		}
		cur = append(cur, line)
		if curRunes == 0 {
			curRunes = lineRunes
		} else {
			curRunes += 1 + lineRunes
		}
		if codeFence(line) {
			if openFence == "" {
				openFence = strings.TrimSpace(line)
			} else {
				openFence = ""
			}
		}
	}
	if len(cur) > 0 {
		// Don't emit an empty reopened fence by itself.
		if !(len(cur) == 1 && openFence != "" && cur[0] == openFence) {
			part := strings.Join(cur, "\n")
			if openFence != "" {
				part += "\n```"
			}
			chunks = append(chunks, strings.TrimSpace(part))
		}
	}
	return chunks
}

func codeFence(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")
}

// agentReplyText reports whether text ends with the active, default, or legacy AI reply footer.
func agentReplyText(text, suffix string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	return strings.HasSuffix(t, legacyAgentReplySuffix) ||
		endsWithSuffix(t, suffix) ||
		endsWithSuffix(t, defaultAgentReplySuffix) ||
		endsWithSuffix(t, feishuDefaultAgentReplySuffix)
}

func endsWithSuffix(text, suffix string) bool {
	_, ok := cutFooter(text, suffix)
	return ok
}

func withoutFooter(text, suffix string) string {
	cur := strings.TrimSpace(text)
	for _, s := range []string{suffix, defaultAgentReplySuffix, feishuDefaultAgentReplySuffix} {
		if stripped, ok := cutFooter(cur, s); ok {
			cur = stripped
		}
	}
	return cur
}

func cutFooter(text, suffix string) (string, bool) {
	want := plainLines(suffix)
	if len(want) == 0 {
		return text, false
	}
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n \t"), "\n")
	if len(lines) < len(want) {
		return text, false
	}
	tail := lines[len(lines)-len(want):]
	for i := range want {
		if cleanFooterLine(tail[i]) != want[i] {
			return text, false
		}
	}
	head := strings.TrimRight(strings.Join(lines[:len(lines)-len(want)], "\n"), "\n \t")
	return head, true
}

func plainLines(s string) []string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n")
	if s == "" {
		return nil
	}
	raw := strings.Split(s, "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if c := cleanFooterLine(line); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func cleanFooterLine(line string) string {
	s := strings.TrimSpace(line)
	for strings.HasPrefix(s, ">") {
		s = strings.TrimSpace(strings.TrimPrefix(s, ">"))
	}
	return strings.TrimSpace(s)
}
