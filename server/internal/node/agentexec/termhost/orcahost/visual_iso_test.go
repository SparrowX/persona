//go:build orcaiso

package orcahost

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
)

// A real Orca, isolated (docs/operations/testing.md "Isolated Orca runtime (#17058)"): it gives the page and the picture
// in a chat's own folder, for a chat closed too, and nothing the page names outside that folder.
func TestOrcaIsolatedVisual(t *testing.T) {
	o := orcaisotest.Start(t)
	ctx := orcaisotest.Context(t)
	const chat = "persona-iso-visual-0001"
	// There is no Claude Code to run the chat: Orca says so and keeps the chat all the same.
	t.Logf("agentSession.create: %v", o.Client.CreateChat(ctx, chat, "", "id:"+o.Space, "claude", "", nil, nil))
	sum := sha256.Sum256([]byte(chat))
	folder := filepath.Join(mkdir(t, filepath.Join(os.Getenv("ORCA_USER_DATA_PATH"), "chat-scratch", hex.EncodeToString(sum[:16]))))
	picture := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), make([]byte, 64)...)
	elsewhere := filepath.Join(o.Root, "elsewhere.png")
	for path, data := range map[string][]byte{
		filepath.Join(folder, "shot.png"): picture,
		elsewhere:                         picture,
		filepath.Join(folder, "latency.html"): []byte(`<h1>Latency</h1><img src="shot.png"><img src="` + filepath.Join(folder, "shot.png") +
			`"><img src="` + elsewhere + `"><img src="linked.png">`),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(elsewhere, filepath.Join(folder, "linked.png")); err != nil {
		t.Fatal(err)
	}
	var sizes []int
	read := func() string {
		t.Helper()
		page, err := ReadVisual(ctx, o.Client, chat, "latency.html", smaller(t, &sizes))
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	inline := `<img src="data:image/png;base64,` + base64.StdEncoding.EncodeToString(picture) + `">`
	filled := inline + inline
	if _, _, err := o.Client.VisualImage(ctx, chat, "shot.png", 1<<20); orcart.IsCode(err, "method_not_found") {
		filled = `<img src="shot.png"><img src="` + filepath.Join(folder, "shot.png") + `">` // an Orca before 1.4.292: the page alone
	}
	want := orcaTheme + "<h1>Latency</h1>" + filled + `<img src="` + elsewhere + `"><img src="linked.png">`
	if page := read(); page != want {
		t.Errorf("page %s\nwant %s", page, want)
	}
	if _, err := ReadVisual(ctx, o.Client, chat, "gone.html", smaller(t, &sizes)); refusalCode(err) != "not_found" {
		t.Errorf("a page that is gone: %v", err)
	}
	if _, err := ReadVisual(ctx, o.Client, "persona-iso-no-such-chat", "latency.html", smaller(t, &sizes)); refusalCode(err) != "not_found" {
		t.Errorf("a chat Orca does not have: %v", err)
	}
	if err := o.Client.CloseSession(ctx, chat); err != nil {
		t.Logf("agentSession.close: %v", err)
	}
	if page := read(); page != want {
		t.Errorf("the chat closed: %s", page)
	}
}
