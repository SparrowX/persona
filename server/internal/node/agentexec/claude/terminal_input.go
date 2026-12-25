package claude

import "strings"

// EscapeMessageText keeps a message from activating Claude Code's local shell
// mode. A leading space preserves the model-facing words, as in tuiMessageText.
func EscapeMessageText(text string) string {
	if strings.HasPrefix(text, "!") {
		return " " + text
	}
	return text
}

// IsLocalInput reports whether text is a line Claude Code runs itself instead
// of sending to the model (a slash command or an unescaped "!" shell line),
// which the transcript never records as a prompt. EscapeMessageText's leading
// space turns "!" into ordinary model input.
func IsLocalInput(text string) bool {
	t := strings.TrimLeft(text, " \t")
	return strings.HasPrefix(t, "/") || strings.HasPrefix(text, "!")
}
