package orcahost

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

// rapidPagePart is a stretch of a page: words, or a picture's tag up to the end of its source. known is the picture Orca has
// under that source, nil for a tag that must come out as it was.
type rapidPagePart struct {
	text  string // as the page has it
	tag   string // of a picture: what stands before its source
	quote string
	known []byte
}

func rapidPage(t *rapid.T, fake *orcarttest.Fake, chat string) (parts []rapidPagePart) {
	words := rapid.StringMatching(`[a-zA-Z0-9 .,=;:{}()/é延🙂'"-]{0,40}`)
	head := rapid.SampledFrom([]string{"", "<!doctype html>", "\ufeff<!DOCTYPE html>\n<html lang=\"en\">\n<head>", "<!-- note --><html><head>", "<header>",
		"<head data-a='>'>", "<html><body>", "<!-- <head> "})
	parts = append(parts, rapidPagePart{text: head.Draw(t, "head")})
	files := map[string][]byte{}
	full := rapid.IntRange(0, 3).Draw(t, "full") == 0 // more pictures than the page may hold
	sizes, there, count := rapid.SampledFrom([]int{1, 900, 120_000, 190_000, 400_000}), rapid.IntRange(0, 4), rapid.IntRange(0, 9)
	if full {
		sizes, there, count = rapid.SampledFrom([]int{170_000, 190_000}), rapid.Just(4), rapid.IntRange(8, 14)
	}
	for i := range there.Draw(t, "pictures there") {
		name := fmt.Sprintf("p%d.png", i)
		files[name] = bytes.Repeat([]byte{byte('a' + i)}, sizes.Draw(t, "size"))
		fake.SetVisualImage(chat, name, "image/png", files[name])
	}
	for range count.Draw(t, "parts") {
		if rapid.Bool().Draw(t, "words") && !full {
			parts = append(parts, rapidPagePart{text: rapid.SampledFrom([]string{"<p>", "<script>x='", "<style>a{", "<h1>"}).Draw(t, "in") + words.Draw(t, "text")})
			continue
		}
		p := rapidPagePart{tag: rapid.SampledFrom([]string{"<img src=", "<IMG alt=\"a\" SRC = ", "<img\n  width=9 src="}).Draw(t, "tag"),
			quote: rapid.SampledFrom([]string{`"`, `'`, ""}).Draw(t, "quote")}
		src := rapid.SampledFrom([]string{"p0.png", "p1.png", "p2.png", "p3.png", "gone.png", "/home/example/private.png", "../p0.png", "a/../p1.png", "https://example.com/p0.png",
			"//example.com/p0.png", "data:image/png;base64,AAAA", "HTTPS://example.com/p1.png", "logo", "p0.png?v=2", ".p0.png", "p0.tiff", "#p0.png"}).Draw(t, "src")
		p.known, p.text = files[src], p.tag+p.quote+src+p.quote
		parts = append(parts, p, rapidPagePart{text: rapid.SampledFrom([]string{">", " width=9>", " alt='p0.png'>"}).Draw(t, "rest")})
	}
	return parts
}

// Whatever page an agent wrote and whatever pictures lie beside it:
//   - the page comes back as it was, with the theme in one place and nothing else changed but the sources of pictures of the
//     chat's own folder, each the picture itself or a smaller one, or left as it was;
//   - a source that leads elsewhere (another folder, the web) or to a file that is not there is never filled in;
//   - it is at most 1 MiB with them, and reads the same a second time;
//   - Orca is asked for this chat alone, for each picture once a page, only for what may be a picture's file (its own schema
//     refuses the rest) and never for a web address.
func TestRapidReadVisualChangesOnlyItsPictures(t *testing.T) {
	fake := orcarttest.New(t)
	c := &Runtime{MetaPath: fake.MetaPath}
	small := func(_ *proto.Image, size int) (*proto.Image, error) {
		return &proto.Image{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("j"), size*180))}, nil
	}
	check := 0
	rapid.Check(t, func(t *rapid.T) {
		check++
		chat := fmt.Sprintf("chat-%06d", check)
		parts := rapidPage(t, fake, chat)
		var page strings.Builder
		for _, p := range parts {
			page.WriteString(p.text)
		}
		fake.SetVisual(chat, "page.html", page.String())
		fake.Reset()
		got, err := ReadVisual(t.Context(), c, chat, "page.html", small)
		if err != nil {
			t.Fatalf("%q: %v", page.String(), err)
		}
		asked := map[string]bool{}
		for _, p := range fake.Params("agentSession.readVisualImage") {
			src := p["src"].(string)
			if p["sessionId"] != chat || p["sharedCopy"] != true || asked[src] || strings.Contains(strings.ToLower(src), "example.com") || strings.HasPrefix(src, "data:") {
				t.Fatalf("asked Orca for %v", p)
			}
			asked[src] = true
		}
		if again, err := ReadVisual(t.Context(), c, chat, "page.html", small); err != nil || again != got {
			t.Fatalf("a second read differs: %v", err)
		}
		if len(got) > 1<<20 {
			t.Fatalf("%d bytes", len(got))
		}
		if strings.Count(got, orcaTheme) != 1 {
			t.Fatalf("the theme stands %d times in %.300q", strings.Count(got, orcaTheme), got)
		}
		rest := strings.Replace(got, orcaTheme, "", 1)
		for i, p := range parts {
			if after, ok := strings.CutPrefix(rest, p.text); ok {
				rest = after
				continue
			}
			after, ok := strings.CutPrefix(rest, p.tag)
			if !ok || p.known == nil {
				t.Fatalf("part %d %q came out as %.200q", i, p.text, rest)
			}
			quote := after[:1]
			url, tail, closed := strings.Cut(after[1:], quote)
			whole := "data:image/png;base64," + base64.StdEncoding.EncodeToString(p.known)
			if !closed || quote != `"` && quote != `'` || p.quote != "" && quote != p.quote || url != whole && !strings.HasPrefix(url, "data:image/jpeg;base64,ampq") {
				t.Fatalf("part %d %q was filled in with %.80q", i, p.text, after)
			}
			rest = tail
		}
		if rest != "" {
			t.Fatalf("%.200q was added", rest)
		}
	})
	if bad := fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
}

// Whatever name is asked for: Orca alone decides, for this chat; a refusal says so and never brings a page of another chat.
func TestRapidReadVisualServesOnlyTheChatsPage(t *testing.T) {
	fake := orcarttest.New(t)
	c := &Runtime{MetaPath: fake.MetaPath}
	pages := map[string]map[string]string{"chat-one": {"a.html": "one a", "b.html": "one b"}, "chat-two": {"a.html": "two a", "c.html": "two c"}}
	for chat, files := range pages {
		for file, page := range files {
			fake.SetVisual(chat, file, page)
		}
	}
	none := func(*proto.Image, int) (*proto.Image, error) { return nil, errors.New("no preview") }
	rapid.Check(t, func(t *rapid.T) {
		chat := rapid.SampledFrom([]string{"chat-one", "chat-two", "chat-three", ""}).Draw(t, "chat")
		file := rapid.SampledFrom([]string{"a.html", "b.html", "c.html", "d.html", "../chat-two/a.html", "/home/example/a.html", "a.html/", "./a.html", "A.html", ""}).Draw(t, "file")
		page, err := ReadVisual(t.Context(), c, chat, file, none)
		if want, there := pages[chat][file]; there {
			if err != nil || page != orcaTheme+want {
				t.Fatalf("%s %s: %q, %v", chat, file, page, err)
			}
			return
		}
		var refused *rpc.Error
		if page != "" || !errors.As(err, &refused) || refused.Code != "not_found" {
			t.Fatalf("%s %s: %q, %v", chat, file, page, err)
		}
	})
}
