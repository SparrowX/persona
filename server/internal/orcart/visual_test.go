package orcart_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// agentSession.readVisual as Orca 1.4.322 answers it: the page of the chat's own folder, or why there is none.
func TestVisualReadsAPageOfTheChat(t *testing.T) {
	f := orcarttest.New(t)
	f.SetVisual(chat, "latency.html", "<h1>Latency</h1>")
	c := &orcart.Client{MetaPath: f.MetaPath, ReadOnly: true} // a read: the client of the live checks may make it
	page, err := c.Visual(t.Context(), chat, "latency.html")
	if err != nil || page != "<h1>Latency</h1>" {
		t.Fatalf("page %q, %v", page, err)
	}
	for file, code := range map[string]string{"gone.html": "not_found", "latency.html.bak": "invalid_argument", "../latency.html": "invalid_argument"} {
		if page, err := c.Visual(t.Context(), chat, file); page != "" || !orcart.IsCode(err, code) {
			t.Errorf("%s: %q, %v", file, page, err)
		}
	}
	if _, err := c.Visual(t.Context(), "another-chat", "latency.html"); !orcart.IsCode(err, "session_not_found") {
		t.Errorf("a chat Orca does not have: %v", err)
	}
	f.Lack("agentSession.readVisual")
	if _, err := c.Visual(t.Context(), chat, "latency.html"); !orcart.IsCode(err, "method_not_found") {
		t.Errorf("an Orca without the method: %v", err)
	}
	f.Stop()
	if _, err := c.Visual(t.Context(), chat, "latency.html"); !errors.Is(err, orcart.ErrNotRunning) {
		t.Errorf("Orca not running: %v", err)
	}
}

// A page's pictures are asked for as a shared copy: Orca then reads only the chat's own folder, whatever the page names.
func TestVisualImageStaysInTheChatsFolder(t *testing.T) {
	f := orcarttest.New(t)
	png := []byte("\x89PNG\r\n\x1a\nnot really a picture")
	f.SetVisualImage(chat, "shots/one.png", "image/png", png)
	c := &orcart.Client{MetaPath: f.MetaPath}
	mime, data, err := c.VisualImage(t.Context(), chat, "shots/one.png", 1<<20)
	if err != nil || mime != "image/png" || string(data) != string(png) {
		t.Fatalf("%s, %d bytes, %v", mime, len(data), err)
	}
	if _, _, err := c.VisualImage(t.Context(), chat, "/home/example/.ssh/id.png", 1<<20); !orcart.IsCode(err, "denied") {
		t.Errorf("a file elsewhere on the computer: %v", err)
	}
	if _, _, err := c.VisualImage(t.Context(), chat, "shots/one.png", 8); !orcart.IsCode(err, "too_large") {
		t.Errorf("a picture over the limit asked for: %v", err)
	}
	for _, p := range f.Params("agentSession.readVisualImage") {
		if p["sharedCopy"] != true {
			t.Errorf("asked beyond the chat's folder: %v", p)
		}
	}
	if bad := f.Invalid(); len(bad) > 0 {
		t.Errorf("Orca's schema refused %v", bad)
	}
	f.Handle("agentSession.readVisualImage", func(map[string]any) any {
		return map[string]any{"ok": true, "revision": strings.Repeat("a", 32), "mimeType": "image/png", "sizeBytes": 3, "offset": 0,
			"base64": base64.StdEncoding.EncodeToString([]byte("abcd"))}
	})
	if _, _, err := c.VisualImage(t.Context(), chat, "shots/one.png", 1<<20); err == nil {
		t.Error("a picture cut short or longer than Orca says is not one")
	}
}
