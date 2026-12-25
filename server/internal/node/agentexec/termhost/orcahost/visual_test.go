package orcahost

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// smaller stands for the node's picture preview: it says what it was asked and gives a small picture.
func smaller(t *testing.T, sizes *[]int) func(*proto.Image, int) (*proto.Image, error) {
	return func(img *proto.Image, size int) (*proto.Image, error) {
		t.Helper()
		*sizes = append(*sizes, size)
		if img.Mime == "image/svg+xml" {
			return nil, errors.New("no preview for this image")
		}
		return &proto.Image{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("j", size*200)))}, nil
	}
}

func readVisual(t *testing.T, fake *orcarttest.Fake, chat, file string) (string, error) {
	t.Helper()
	var sizes []int
	return ReadVisual(t.Context(), &Runtime{MetaPath: fake.MetaPath}, chat, file, smaller(t, &sizes))
}

// The page comes from Orca by its bare name, with Persona's theme ahead of the page's own styles and inside its head, so
// the page still opens with its doctype.
func TestReadVisualGivesThePagePersonasTheme(t *testing.T) {
	fake := orcarttest.New(t)
	for file, page := range map[string]string{
		"whole.html":     "<!doctype html>\n<html lang=\"en\" data-note=\"a > b\"><head><style>body{color:var(--foreground,#171717)}</style></head><body>Hi</body></html>",
		"headless.html":  "<!-- made by an agent --><!DOCTYPE html><html><body>Hi</body></html>",
		"fragment.html":  "<h1>Hi</h1>",
		"header.html":    "<header>Hi</header>",
		"unclosed.html":  "<!-- never closed <head>",
		"byteorder.html": "\ufeff<!doctype html><head><title>Hi</title></head>",
	} {
		fake.SetVisual(orcaisotest.ChatID, file, page)
	}
	for file, before := range map[string]string{
		"whole.html":     "<!doctype html>\n<html lang=\"en\" data-note=\"a > b\"><head>",
		"headless.html":  "<!-- made by an agent --><!DOCTYPE html><html>",
		"fragment.html":  "",
		"header.html":    "",
		"unclosed.html":  "",
		"byteorder.html": "\ufeff<!doctype html><head>",
	} {
		page, err := readVisual(t, fake, orcaisotest.ChatID, file)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if head, _, ok := strings.Cut(page, orcaTheme); !ok || head != before {
			t.Errorf("%s: %q stands before the theme, want %q", file, head, before)
		}
	}
	if bad := fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
}

// spec/fixtures/orca-visual holds a page as an agent writes one, its picture, and served.html, what the node makes of
// them: the page the clients' own tests draw. UPDATE_GOLDEN=1 writes it again.
func TestReadVisualServesTheSharedPage(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "..", "..", "..", "spec", "fixtures", "orca-visual")
	file := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	fake := orcarttest.New(t)
	fake.SetVisual(orcaisotest.ChatID, "latency-by-region.html", string(file("latency-by-region.html")))
	fake.SetVisualImage(orcaisotest.ChatID, "map.png", "image/png", file("map.png"))
	page, err := readVisual(t, fake, orcaisotest.ChatID, "latency-by-region.html")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(filepath.Join(dir, "served.html"), []byte(page), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if page != string(file("served.html")) {
		t.Errorf("served.html is not what the node serves now; look at the difference and run with UPDATE_GOLDEN=1:\n%s", page)
	}
}

// Every variable Orca offers its pages has a value of Persona's, and none has a color of its own: the client gives those.
func TestOrcaThemeNamesEveryVariable(t *testing.T) {
	for _, name := range strings.Fields(`background foreground card card-foreground popover popover-foreground primary primary-foreground
		secondary secondary-foreground muted muted-foreground accent accent-foreground destructive destructive-foreground border input
		ring radius font-sans font-mono chart-1 chart-2 chart-3 chart-4 chart-5`) {
		if !regexp.MustCompile(`[{;]--` + name + `:var\(--p-[a-z0-9-]+(?:,var\(--p-[a-z0-9-]+\))?\)[;}]`).MatchString(orcaTheme) {
			t.Errorf("--%s has no value from Persona's theme", name)
		}
	}
	if own := regexp.MustCompile(`#[0-9a-fA-F]{3}|rgb|hsl|oklch`).FindString(orcaTheme); own != "" {
		t.Errorf("the theme has a color of its own: %q", own)
	}
}

func TestReadVisualFillsInThePagesPictures(t *testing.T) {
	fake := orcarttest.New(t)
	small, large := []byte("small picture"), []byte(strings.Repeat("large picture ", 40_000))
	fake.SetVisualImage(orcaisotest.ChatID, "small.png", "image/png", small)
	fake.SetVisualImage(orcaisotest.ChatID, "shots/large.png", "image/png", large)
	fake.SetVisualImage(orcaisotest.ChatID, "drawing.svg", "image/svg+xml", []byte("<svg/>"))
	fake.SetVisual(orcaisotest.ChatID, "shots.html", strings.Join([]string{
		`<img alt="1" src="small.png">`, `<IMG src='shots/large.png' alt="2">`, `<img src=small.png width=9>`, `<img src="gone.png">`,
		`<img src="/home/example/private.png">`, `<img src="https://example.com/a.png">`, `<img src="data:image/gif;base64,AAAA">`,
		`<img src="drawing.svg">`, `<p>src="small.png"</p>`, `<script>box.innerHTML = "<img src='small.png'>"</script>`}, "\n"))
	var sizes []int
	page, err := ReadVisual(t.Context(), &Runtime{MetaPath: fake.MetaPath}, orcaisotest.ChatID, "shots.html", smaller(t, &sizes))
	if err != nil {
		t.Fatal(err)
	}
	inline := `"data:image/png;base64,` + base64.StdEncoding.EncodeToString(small) + `"`
	lines := strings.Split(strings.TrimPrefix(page, orcaTheme), "\n")
	want := map[int]string{0: `<img alt="1" src=` + inline + `>`, 2: `<img src=` + inline + ` width=9>`, 3: `<img src="gone.png">`,
		4: `<img src="/home/example/private.png">`, 5: `<img src="https://example.com/a.png">`, 6: `<img src="data:image/gif;base64,AAAA">`,
		7: `<img src="drawing.svg">`, 8: `<p>src="small.png"</p>`,
		9: `<script>box.innerHTML = "<img src='` + strings.Trim(inline, `"`) + `'>"</script>`}
	for i, line := range want {
		if lines[i] != line {
			t.Errorf("picture %d: %.200s\nwant %.200s", i+1, lines[i], line)
		}
	}
	// One too large to draw goes as the largest preview that fits.
	if !strings.HasPrefix(lines[1], `<IMG src='data:image/jpeg;base64,`) || len(lines[1]) > visualPictureMost+50 || len(sizes) < 2 || sizes[0] != 1024 || sizes[1] != 768 {
		t.Errorf("the large picture: %.60s (%d bytes), previews %v", lines[1], len(lines[1]), sizes)
	}
	// Each picture is asked for once, and a web address never is.
	var asked []string
	for _, p := range fake.Params("agentSession.readVisualImage") {
		asked = append(asked, p["src"].(string))
	}
	if got := strings.Join(asked, " "); got != "small.png shots/large.png gone.png /home/example/private.png drawing.svg" {
		t.Errorf("asked for %s", got)
	}
}

// The page keeps the limit the other pages have, pictures and all: what does not fit any more is left out.
func TestReadVisualStaysWithinTheLimit(t *testing.T) {
	fake := orcarttest.New(t)
	var tags strings.Builder
	for i := range 12 {
		name := string(rune('a'+i)) + ".png"
		fake.SetVisualImage(orcaisotest.ChatID, name, "image/png", []byte(strings.Repeat(name, 30_000)))
		tags.WriteString(`<img src="` + name + `">`)
	}
	fake.SetVisual(orcaisotest.ChatID, "many.html", tags.String())
	page, err := readVisual(t, fake, orcaisotest.ChatID, "many.html")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(page, "data:image/png"); len(page) > visualPageMost || n < 4 || n == 12 || !strings.Contains(page, `<img src="l.png">`) {
		t.Fatalf("%d bytes with %d pictures", len(page), n)
	}
	fake.Handle("agentSession.readVisual", func(orcarttest.Params) any {
		return map[string]any{"ok": true, "revision": strings.Repeat("a", 32), "sizeBytes": visualPageMost + 1, "html": strings.Repeat("x", visualPageMost+1)}
	})
	if page, err := readVisual(t, fake, orcaisotest.ChatID, "many.html"); err == nil {
		t.Fatalf("a page of %d bytes", len(page))
	}
}

func TestReadVisualSaysWhyThereIsNone(t *testing.T) {
	fake := orcarttest.New(t)
	fake.SetVisual(orcaisotest.ChatID, "a.html", "<p>")
	code := func(chat, file string) string {
		_, err := readVisual(t, fake, chat, file)
		var re *rpc.Error
		if !errors.As(err, &re) {
			t.Fatalf("%s %s: %v", chat, file, err)
		}
		return re.Code
	}
	if got := code(orcaisotest.ChatID, "gone.html"); got != "not_found" {
		t.Errorf("a page that is gone: %s", got)
	}
	if got := code("chat-deleted-in-orca", "a.html"); got != "not_found" {
		t.Errorf("a chat Orca no longer has: %s", got)
	}
	asked := fake.Count("agentSession.readVisual")
	if got := code("", "a.html"); got != "not_found" || fake.Count("agentSession.readVisual") != asked {
		t.Errorf("no Orca chat behind the session: %s", got)
	}
	fake.Lack("agentSession.readVisual")
	if got := code(orcaisotest.ChatID, "a.html"); got != "unsupported" {
		t.Errorf("an Orca without the method: %s", got)
	}
	fake.Stop()
	// The reader is told that Orca is not running where the page is (rpc-errors.orca_away_page).
	var away *rpc.Error
	if _, err := readVisual(t, fake, orcaisotest.ChatID, "a.html"); !errors.As(err, &away) || away.Code != "runtime_away" ||
		string(away.Data) != `{"reason":"orca_away_page"}` {
		t.Errorf("Orca not running: %v", err)
	}
}
