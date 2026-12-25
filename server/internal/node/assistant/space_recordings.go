package assistant

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// A recording saved into a track (#13501, nodeproto.TrackRecordings, docs/assistant/health.md "Tracks and kinds"):
// the manager renders the transcript and names the file; the node writes it into the track's recordings/ on this
// machine, or removes it, and nothing else. The track's conversations read it there like any file of the track.

// spaceRecordingName is the only file name the manager gives: the day it started and the recording's UUID.
var spaceRecordingName = lazyre.New(`^[0-9]{4}-[0-9]{2}-[0-9]{2}-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.md$`)

// SpaceRecordingLimit bounds a transcript file: the phone's 4 MB of text with the timestamps and the header on top.
const SpaceRecordingLimit = 8 << 20

// ValidSpaceRecordingName reports whether name matches the manager's dated-UUID transcript file name.
func ValidSpaceRecordingName(name string) bool {
	return spaceRecordingName.MatchString(name)
}

// ValidateSpaceRecording validates the request fields for assistant.space_recording before resolving dir.
func ValidateSpaceRecording(dir, slug, name, content string, remove bool) error {
	if dir == "" || strings.Contains(dir, "..") || !identity.ValidTrackSlug(slug) || !ValidSpaceRecordingName(name) {
		return fmt.Errorf("bad space recording")
	}
	if !remove && len(content) > SpaceRecordingLimit {
		return fmt.Errorf("space recording over %d bytes", SpaceRecordingLimit)
	}
	return nil
}

// SpaceRecordingIn writes or removes name in recordings/ of track directory dir, which must be slug's and be
// there already (assistant.prepare made it): recordings/ is made when missing, never followed when it is a link.
func SpaceRecordingIn(dir, slug, name, content string, remove bool) (map[string]any, error) {
	if !identity.IsAssistantDir(dir) || identity.SpaceOf(dir) != slug {
		return nil, fmt.Errorf("%s is not the directory of track %q", dir, slug)
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("the directory of track %q is not there", slug)
	}
	recs := filepath.Join(dir, "recordings")
	fi, err := os.Lstat(recs)
	if errors.Is(err, fs.ErrNotExist) {
		if remove {
			return map[string]any{"removed": false}, nil
		}
		if err = os.Mkdir(recs, 0o700); err == nil {
			fi, err = os.Lstat(recs)
		}
	}
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s: not a folder", recs)
	}
	path := filepath.Join(recs, name)
	if remove {
		err := os.Remove(path)
		if errors.Is(err, fs.ErrNotExist) {
			return map[string]any{"removed": false}, nil
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"removed": true}, nil
	}
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a plain file", path)
	}
	if err := WriteIfChanged(path, []byte(content)); err != nil {
		return nil, err
	}
	return map[string]any{"path": path}, nil
}
