package transcript

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	agytext "github.com/nwverse/persona/server/internal/node/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/proto"
)

// MaxImageBytes caps a decoded Antigravity media attachment (matches the node's rooted image limit).
const MaxImageBytes = 1152 << 10

// AgyMedia is an image attachment referenced by a step's media JSON.
type AgyMedia struct {
	mime string
	uri  string
	data string
}

// IsImage reports whether the media is a supported raster image with a source.
func (m AgyMedia) IsImage() bool {
	switch m.mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return m.uri != "" || m.data != ""
	}
	return false
}

// MediaImage loads and verifies one referenced image from the rooted export. openAbs and openRel supply
// non-blocking, symlink-safe openers for absolute paths and brain-relative paths respectively.
func MediaImage(media AgyMedia, brain *os.Root, openAbs func(string) (*os.File, error), openRel func(*os.Root, string) (*os.File, error)) (*proto.Image, error) {
	var data []byte
	var err error
	if media.URI() != "" {
		data, err = readImageFile(brain, media.URI(), openAbs, openRel)
	} else if len(media.Data()) <= base64.StdEncoding.EncodedLen(MaxImageBytes) {
		data, err = base64.StdEncoding.Strict().DecodeString(media.Data())
	}
	if err != nil || len(data) == 0 || len(data) > MaxImageBytes || http.DetectContentType(data) != media.Mime() ||
		(media.Mime() == "image/webp" && (len(data) < 15 || string(data[8:15]) != "WEBPVP8")) {
		return nil, fmt.Errorf("Antigravity image unavailable")
	}
	return &proto.Image{Mime: media.Mime(), Data: base64.StdEncoding.EncodeToString(data)}, nil
}

func readImageFile(brain *os.Root, ref string, openAbs func(string) (*os.File, error), openRel func(*os.Root, string) (*os.File, error)) ([]byte, error) {
	name := agytext.ImagePath(ref)
	if name == "" {
		return nil, os.ErrInvalid
	}
	lstat, open := os.Lstat, openAbs
	if !filepath.IsAbs(name) {
		if brain == nil || openRel == nil {
			return nil, os.ErrInvalid
		}
		lstat = brain.Lstat
		open = func(name string) (*os.File, error) { return openRel(brain, name) }
	} else if open == nil {
		return nil, os.ErrInvalid
	}
	info, err := lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxImageBytes {
		return nil, os.ErrInvalid
	}
	file, err := open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Size() > MaxImageBytes {
		return nil, os.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(file, MaxImageBytes+1))
}
