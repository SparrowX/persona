package orcahost

import (
	"context"
	"encoding/base64"
	"errors"
	"html"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The HTML pages an agent shows in an Orca chat (docs/integrations/orca.md "Inline visuals"). A reply names one by its
// bare file name (transcript.OrcaVisualFile). Orca alone reads the chat's folder: the node asks it for the page and the
// page's pictures by the chat, and opens no path that a model wrote.
const (
	// visualPageMost is the most a page is served with, its pictures filled in: the limit every visualization has
	// (secgate.MaxBytes; Orca takes pages of up to 512 KB).
	visualPageMost = 1 << 20
	// visualPictureMost is the longest data URL of one picture: more is not drawn in the web's card (IMAGE_BYTES_MOST).
	visualPictureMost = 256 << 10
	// visualPicturesMost pictures of a page are read, each of at most visualSourceMost bytes and all together
	// visualSourcesMost (Orca's own limits).
	visualPicturesMost = 32
	visualSourceMost   = 8 << 20
	visualSourcesMost  = 16 << 20
)

// orcaTheme gives the variables Orca offers its pages (--background, --chart-1…) Persona's values. Every client hands a
// page its own colors, light or dark, as --p-*, so this is the only place that knows both names. One a client does not
// give stays unset, and the page falls back to its own color. The page lies on a card, so its background is the card's.
// Primary is the ink: --p-accent-ink is the text on an accent on the phones and an accent-colored text on the web. A
// client's chart colors go first (--p-chart-1…); the role colors after them stand in the order that keeps the first four
// apart for color-blind readers in every client's light and dark theme.
var orcaTheme = "<style>:root{" + strings.Join([]string{
	"--background:var(--p-surface)", "--foreground:var(--p-ink)",
	"--card:var(--p-inset)", "--card-foreground:var(--p-ink)",
	"--popover:var(--p-surface)", "--popover-foreground:var(--p-ink)",
	"--primary:var(--p-ink)", "--primary-foreground:var(--p-surface)",
	"--secondary:var(--p-inset)", "--secondary-foreground:var(--p-ink)",
	"--muted:var(--p-inset)", "--muted-foreground:var(--p-ink-2)",
	"--accent:var(--p-hover)", "--accent-foreground:var(--p-ink)",
	"--destructive:var(--p-red)", "--destructive-foreground:var(--p-surface)",
	"--border:var(--p-border-strong)", "--input:var(--p-border-strong)", "--ring:var(--p-accent)",
	"--radius:var(--p-radius-control)", "--font-sans:var(--p-font-sans)", "--font-mono:var(--p-font-mono)",
	"--chart-1:var(--p-chart-1,var(--p-accent))", "--chart-2:var(--p-chart-2,var(--p-orange))", "--chart-3:var(--p-chart-3,var(--p-ai))",
	"--chart-4:var(--p-chart-4,var(--p-green))", "--chart-5:var(--p-chart-5,var(--p-red))",
}, ";") + "}</style>"

var (
	// visualHeadRe is what may stand before a page's own content: a doctype, <html> and <head>, comments between them.
	visualHeadRe = lazyre.New(`(?is)^\x{feff}?\s*(?:<!--.*?-->\s*)*(?:<!doctype[^>]*>\s*)?(?:<!--.*?-->\s*)*` +
		`(?:<html(?:\s(?:[^>"']|"[^"]*"|'[^']*')*)?>\s*)?(?:<!--.*?-->\s*)*(?:<head(?:\s(?:[^>"']|"[^"]*"|'[^']*')*)?>)?`)
	visualPictureRe = lazyre.New(`(?i)(<img\b[^>]*?\ssrc\s*=\s*)(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	// elsewhereRe: a picture that is no file of this computer: a web address, data: and the like (not C:\…, nor file:).
	elsewhereRe = lazyre.New(`(?i)^(?://|[a-z][a-z0-9+.-]+:)`)
	// pictureFileRe is what Orca takes for a picture's file: a path or a name with one of these endings.
	pictureFileRe = lazyre.New(`(?i)^(?:file://|[a-z]:[\\/]|/[^/]|(?:\./)?[^\s./\\:#?]).*\.(?:png|jpe?g|gif|webp|avif|bmp|svg)$`)
)

// pictureFile: src, as a page has it, may be a picture in the chat's folder, so Orca can be asked for it.
func pictureFile(src string) bool {
	if elsewhereRe.MatchString(src) && !strings.HasPrefix(strings.ToLower(src), "file:") || len(src) > 1024 {
		return false
	}
	up := slices.Contains(strings.FieldsFunc(src, func(r rune) bool { return r == '/' || r == '\\' }), "..")
	return !up && pictureFileRe.MatchString(src)
}

// ReadVisual is the page named file of Orca's chat, ready for a client's HTML sandbox: Persona's theme given to Orca's
// variables, and the pictures of the chat's folder in the page. smaller draws a picture that is too large for that at a
// given size. chat is "" for a session no Orca chat is behind. A page there is none of is an *rpc.Error: not_found,
// unsupported (an Orca without the method) or runtime_away (Orca is not running).
func ReadVisual(ctx context.Context, c *Runtime, chat, file string, smaller func(*proto.Image, int) (*proto.Image, error)) (string, error) {
	if chat == "" {
		return "", visualGone("no Orca chat of this computer is behind the session")
	}
	page, err := c.Visual(ctx, chat, file)
	var refused *orcart.Error
	switch {
	case orcart.IsCode(err, "method_not_found") || orcart.IsCode(err, "method_not_supported"):
		return "", orcaUnsupported("agentSession.readVisual")
	case errors.Is(err, orcart.ErrNotRunning): // a reason of its own: nothing was meant to be sent
		return "", orcaChatErr("runtime_away", "orca_away_page", nil, "")
	case errors.As(err, &refused):
		return "", visualGone("Orca has no page " + strconv.Quote(file) + " in the chat: " + refused.Code)
	case err != nil:
		return "", err
	case len(page)+len(orcaTheme) > visualPageMost:
		return "", visualGone("the page is too large")
	}
	at := visualHeadRe.FindStringIndex(page)[1]
	p := visualPictures{c: c, chat: chat, smaller: smaller, room: visualPageMost - len(page) - len(orcaTheme), left: visualSourcesMost}
	return page[:at] + orcaTheme + p.fill(ctx, page[at:]), nil
}

func visualGone(why string) error { return &rpc.Error{Code: "not_found", Message: why} }

// visualization answers session.visualization in a chat read from its journal: the page the item id names.
func (b *Bridge) visualization(ctx context.Context, orca, id string) (string, error) {
	found, err := b.item(ctx, orca, id)
	if away := (*rpc.Error)(nil); errors.As(err, &away) && away.Code == "runtime_away" {
		return "", orcaChatErr("runtime_away", "orca_away_page", nil, "") // for a page the reader is told where to open it
	}
	if err != nil {
		return "", err
	}
	it, _ := found.(proto.Item)
	if it.Visualization == nil {
		return "", visualGone("no page in item " + id)
	}
	return ReadVisual(ctx, b.c, orca, it.Visualization.Path, b.local.PicturePreview)
}

// visualPictures fills the pictures of one page in.
type visualPictures struct {
	c       *Runtime
	chat    string
	smaller func(*proto.Image, int) (*proto.Image, error)
	room    int // bytes the page may still grow
	left    int // bytes of pictures still read
}

// fill is page with the source of each <img> that names a picture of the chat's folder replaced by the picture. One Orca
// does not give, one that cannot be made small enough and one there is no room for keep their source, which no client
// loads. CSS and scripts are left as they are.
func (p *visualPictures) fill(ctx context.Context, page string) string {
	var b strings.Builder
	at := 0
	read := map[string]string{}
	for _, m := range visualPictureRe.FindAllStringSubmatchIndex(page, -1) {
		src := html.UnescapeString(strings.TrimSpace(page[max(m[4], m[6], m[8]):max(m[5], m[7], m[9])]))
		if !pictureFile(src) {
			continue
		}
		url, known := read[src]
		if !known && len(read) < visualPicturesMost {
			url = p.read(ctx, src)
			read[src] = url
		}
		if url == "" || len(url) > p.room {
			continue
		}
		p.room -= len(url)
		quote := `"`
		if m[6] >= 0 { // the page's own, as a script may write the tag in a string of the other kind
			quote = "'"
		}
		b.WriteString(page[at:m[3]] + quote + url + quote)
		at = m[1]
	}
	return b.String() + page[at:]
}

// read is the picture src as a data URL a client draws, "" when there is none.
func (p *visualPictures) read(ctx context.Context, src string) string {
	mime, data, err := p.c.VisualImage(ctx, p.chat, src, min(visualSourceMost, p.left))
	if err != nil {
		return ""
	}
	p.left -= len(data)
	img := &proto.Image{Mime: mime, Data: base64.StdEncoding.EncodeToString(data)}
	for _, size := range []int{0, 1024, 768, 512, 256} {
		drawn := img
		if size > 0 {
			if drawn, err = p.smaller(img, size); err != nil {
				return ""
			}
		}
		url := "data:" + drawn.Mime + ";base64," + drawn.Data
		switch drawn.Mime {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			if len(url) <= visualPictureMost {
				return url
			}
		}
	}
	return ""
}
