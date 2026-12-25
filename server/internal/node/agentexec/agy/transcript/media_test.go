package transcript_test

import (
	"encoding/base64"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

func TestMediaImageValidation(t *testing.T) {
	// 1x1 PNG header + payload recognized by http.DetectContentType as image/png.
	pngBytes := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
	}
	pngB64 := base64.StdEncoding.EncodeToString(pngBytes)
	validWebP := append([]byte("RIFF\x10\x00\x00\x00WEBPVP8 "), make([]byte, 16)...)

	dir := t.TempDir()
	imgFile := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(imgFile, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	oversize := filepath.Join(dir, "oversize.png")
	if err := os.WriteFile(oversize, append(append([]byte(nil), pngBytes...), make([]byte, agytranscript.MaxImageBytes)...), 0o600); err != nil {
		t.Fatal(err)
	}
	svgFile := filepath.Join(dir, "disguised.png")
	if err := os.WriteFile(svgFile, []byte("<svg xmlns='http://www.w3.org/2000/svg'></svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatal(err)
	}

	brain, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer brain.Close()

	openAbs := func(p string) (*os.File, error) { return os.Open(p) }
	openRel := func(r *os.Root, name string) (*os.File, error) { return r.Open(name) }

	fileURI := (&url.URL{Scheme: "file", Path: filepath.ToSlash(imgFile)}).String()

	validCases := []struct {
		name  string
		media agytranscript.AgyMedia
		want  string
	}{
		{"inline png", *new(agytranscript.AgyMedia).SetMime("image/png").SetData(pngB64), pngB64},
		{"inline webp", *new(agytranscript.AgyMedia).SetMime("image/webp").SetData(base64.StdEncoding.EncodeToString(validWebP)), base64.StdEncoding.EncodeToString(validWebP)},
		{"file URI", *new(agytranscript.AgyMedia).SetMime("image/png").SetURI(fileURI), pngB64},
		{"absolute path", *new(agytranscript.AgyMedia).SetMime("image/png").SetURI(imgFile), pngB64},
		{"relative brain path", *new(agytranscript.AgyMedia).SetMime("image/png").SetURI("shot.png"), pngB64},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := agytranscript.MediaImage(tc.media, brain, openAbs, openRel)
			if err != nil || got == nil || got.Mime != tc.media.Mime() || got.Data != tc.want {
				t.Fatalf("MediaImage(%s) = (%+v, %v), want valid %s", tc.name, got, err, tc.media.Mime())
			}
		})
	}

	invalidCases := []struct {
		name  string
		media agytranscript.AgyMedia
	}{
		{"missing relative file", *new(agytranscript.AgyMedia).SetMime("image/png").SetURI("missing.png")},
		{"oversize file", *new(agytranscript.AgyMedia).SetMime("image/png").SetURI(oversize)},
		{"oversize inline", *new(agytranscript.AgyMedia).SetMime("image/png").SetData(strings.Repeat("A", base64.StdEncoding.EncodedLen(agytranscript.MaxImageBytes)+4))},
		{"invalid inline base64", *new(agytranscript.AgyMedia).SetMime("image/png").SetData("!invalid")},
		{"bad webp signature", *new(agytranscript.AgyMedia).SetMime("image/webp").SetData(base64.StdEncoding.EncodeToString([]byte("RIFF\x00\x00\x00\x00WEBPVP")))},
		{"network URI rejected", *new(agytranscript.AgyMedia).SetMime("image/png").SetURI("https://example.com/a.png")},
		{"remote file URI rejected", *new(agytranscript.AgyMedia).SetMime("image/png").SetURI("file://example.com/tmp/a.png")},
		{"parent traversal rejected", *new(agytranscript.AgyMedia).SetMime("image/png").SetURI("../escape.png")},
		{"directory rejected", *new(agytranscript.AgyMedia).SetMime("image/png").SetURI(subDir)},
		{"mime mismatch", *new(agytranscript.AgyMedia).SetMime("image/jpeg").SetURI(imgFile)},
		{"svg disguised as png", *new(agytranscript.AgyMedia).SetMime("image/png").SetURI(svgFile)},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := agytranscript.MediaImage(tc.media, brain, openAbs, openRel); err == nil || got != nil {
				t.Fatalf("MediaImage(%s) unexpectedly succeeded: %+v", tc.name, got)
			}
		})
	}
}
