package tuisubmit

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// FindTranscript finds session's transcript in the profiles it may be in: the newest when there are several.
func FindTranscript(dirs []string, session string) string {
	dirs = slices.Clone(dirs)
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		dirs = append(dirs, d)
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".claude"))
	}
	best, bestAt := "", time.Time{}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		matches, _ := filepath.Glob(filepath.Join(d, "projects", "*", session+".jsonl"))
		for _, m := range matches {
			if st, err := os.Stat(m); err == nil && st.ModTime().After(bestAt) {
				best, bestAt = m, st.ModTime()
			}
		}
	}
	return best
}

// saveTUIImage writes a message's base64 image into dir, private to the bridge, and returns its path.
func saveTUIImage(c map[string]any, dir string, n, i int) (string, error) {
	src, _ := c["source"].(map[string]any)
	data, _ := src["data"].(string)
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return "", fmt.Errorf("image: %w", err)
	}
	ext := ".png"
	switch src["media_type"] {
	case "image/jpeg":
		ext = ".jpg"
	case "image/gif":
		ext = ".gif"
	case "image/webp":
		ext = ".webp"
	}
	path := filepath.Join(dir, fmt.Sprintf("image-%d-%d%s", n, i, ext))
	return path, os.WriteFile(path, raw, 0o600)
}

// MessageText is a message's content as what is typed: its texts, and each image saved in dir with its path, as a
// path pasted into the terminal is. A first character Claude Code's input box reads as a mode switch (! runs a shell
// command, # was memory) gets a space before it, so the words go to the model as they did through claude -p.
func MessageText(content []map[string]any, dir string, n int) (string, error) {
	var parts []string
	for i, c := range content {
		switch c["type"] {
		case "text":
			if t, _ := c["text"].(string); t != "" {
				parts = append(parts, t)
			}
		case "image":
			path, err := saveTUIImage(c, dir, n, i)
			if err != nil {
				return "", err
			}
			parts = append(parts, "[Image attached: "+path+"]")
		}
	}
	text := strings.Join(parts, "\n\n")
	if strings.HasPrefix(text, "!") || strings.HasPrefix(text, "#") || strings.HasPrefix(text, "&") {
		text = " " + text
	}
	return text, nil
}
