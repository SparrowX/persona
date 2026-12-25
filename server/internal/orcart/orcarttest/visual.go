package orcarttest

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// fakeVisual is one file of a chat's own folder: a page (mime "") or a picture.
type fakeVisual struct {
	mime string
	data []byte
}

// SetVisual puts a page into chat's own folder, where agentSession.readVisual finds it.
func (f *Fake) SetVisual(chat, file, html string) {
	f.setVisual(chat, file, fakeVisual{data: []byte(html)})
}

// SetVisualImage puts a picture into chat's own folder, where agentSession.readVisualImage finds it.
func (f *Fake) SetVisualImage(chat, src, mime string, data []byte) {
	f.setVisual(chat, src, fakeVisual{mime: mime, data: data})
}

func (f *Fake) setVisual(chat, name string, v fakeVisual) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.visuals == nil {
		f.visuals = map[string]map[string]fakeVisual{}
	}
	if f.visuals[chat] == nil {
		f.visuals[chat] = map[string]fakeVisual{}
	}
	f.visuals[chat][name] = v
}

var (
	visualFile  = lazyre.New(`^[\p{L}\p{N}][\p{L}\p{M}\p{N}._-]*\.html$`)
	visualImage = lazyre.New(`(?i)^(?:file://|[a-z]:[\\/]|/[^/]|(?:\./)?[^\s./\\:#?]).*\.(?:png|jpe?g|gif|webp|avif|bmp|svg)$`)
)

// visualInvalid checks agentSession.readVisual's and .readVisualImage's params as Orca 1.4.322's strict schemas do (""
// when they pass).
func visualInvalid(method string, p map[string]any) string {
	known := []string{"sessionId", "file", "knownRevision"}
	if method == "agentSession.readVisualImage" {
		known = []string{"sessionId", "sharedCopy", "src", "knownRevision", "offset", "maxBytes"}
	}
	for k := range p {
		if !slices.Contains(known, k) {
			return "Unrecognized key: " + k
		}
	}
	if id, _ := p["sessionId"].(string); !orcaSessionID(id) {
		return "Invalid session id"
	}
	if method == "agentSession.readVisual" {
		if file, _ := p["file"].(string); !visualFile.MatchString(file) || strings.Contains(file, "..") || len(file) > 128 {
			return "Invalid visual file name"
		}
		return ""
	}
	src, _ := p["src"].(string)
	if !visualImage.MatchString(src) || len(src) > 1024 || slices.Contains(strings.FieldsFunc(src, func(r rune) bool { return r == '/' || r == '\\' }), "..") {
		return "Invalid visual image source"
	}
	if shared, ok := p["sharedCopy"]; ok && shared != true {
		return "sharedCopy must be true"
	}
	if most, ok := p["maxBytes"]; ok {
		if n, isNumber := most.(float64); !isNumber || n < 0 || n > 8<<20 || n != float64(int(n)) {
			return "maxBytes must be an integer of at most 8388608"
		}
	}
	return ""
}

// visualLocked answers the reads of a chat's own folder as Orca 1.4.322 does.
func (f *Fake) visualLocked(method string, p map[string]any) any {
	chat, _ := p["sessionId"].(string)
	name, _ := p["file"].(string)
	src, picture := p["src"].(string)
	if picture {
		name = strings.TrimPrefix(src, "./")
	}
	refuse := func(why string) any { return map[string]any{"ok": false, "error": why} }
	files, ok := f.visuals[chat]
	if !ok {
		return refuse("session_not_found")
	}
	if picture && p["sharedCopy"] == true && (strings.HasPrefix(name, "/") || strings.Contains(name, ":")) {
		return refuse("denied")
	}
	v, ok := files[name]
	if !ok || picture != (v.mime != "") {
		return refuse("not_found")
	}
	limit := 512 << 10
	if picture {
		limit = 8 << 20
		if most, ok := p["maxBytes"].(float64); ok {
			limit = int(most)
		}
	}
	if len(v.data) > limit {
		return refuse("too_large")
	}
	sum := sha256.Sum256(v.data)
	res := map[string]any{"ok": true, "revision": hex.EncodeToString(sum[:16]), "sizeBytes": len(v.data)}
	if picture {
		res["mimeType"], res["offset"], res["base64"] = v.mime, 0, v.data
	} else {
		res["path"], res["html"] = "/home/example/.config/orca/chat-scratch/"+name, string(v.data)
	}
	return res
}
