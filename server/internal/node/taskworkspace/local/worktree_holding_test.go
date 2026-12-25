package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

func TestSelectHoldingSpaceDeepestAndFallbackPrecedence(t *testing.T) {
	root := resolved(t, t.TempDir())
	repo := mkdir(t, filepath.Join(root, "proj"))
	child := mkdir(t, filepath.Join(repo, "child"))
	other := mkdir(t, filepath.Join(root, "other"))

	query := child
	if runtime.GOOS != "windows" {
		alias := filepath.Join(root, "alias")
		if err := os.Symlink(repo, alias); err != nil {
			t.Fatal(err)
		}
		query = filepath.Join(alias, "child")
	}

	got, err := SelectHoldingSpace(query, []SpaceCandidate{
		NewSpaceCandidate("w1", repo, false),
		NewSpaceCandidate("w2", child, false),
	})
	if err != nil || got.Workspace() != "w2" || got.Cwd() != child {
		t.Fatalf("deep canonical match: %+v, %v", got, err)
	}

	// Stable workspace directory must beat a deeper foreground fallback.
	got, err = SelectHoldingSpace(child, []SpaceCandidate{
		NewSpaceCandidate("w1", repo, false),
		NewSpaceCandidate("w2", child, true),
	})
	if err != nil || got.Workspace() != "w1" || got.Fallback() {
		t.Fatalf("stable must beat deeper fallback: %+v, %v", got, err)
	}

	// Fallback is used only when no stable directory matches.
	got, err = SelectHoldingSpace(child, []SpaceCandidate{
		NewSpaceCandidate("w-fg", repo, true),
	})
	if err != nil || got.Workspace() != "w-fg" || !got.Fallback() {
		t.Fatalf("fallback match: %+v, %v", got, err)
	}

	// Unmatched directory returns ErrNoHoldingSpace.
	if got, err := SelectHoldingSpace(other, []SpaceCandidate{
		NewSpaceCandidate("w1", repo, false),
		NewSpaceCandidate("w-empty", "", false),
	}); got.Workspace() != "" || !errors.Is(err, ErrNoHoldingSpace) {
		t.Fatalf("unmatched directory: %+v, %v", got, err)
	}
}

type fakeHoldingHost struct {
	host.Host
	snapshot    *host.Layout
	snapshotErr error
}

func (h fakeHoldingHost) Snapshot(context.Context) (*host.Layout, error) {
	return h.snapshot, h.snapshotErr
}

type fakeHoldingLauncherHost struct {
	fakeHoldingHost
	host.Launcher
	spaces    []host.Space
	spacesErr error
}

func (h fakeHoldingLauncherHost) Spaces(context.Context) ([]host.Space, error) {
	return h.spaces, h.spacesErr
}

func TestHostHoldingSpaceSnapshotFallbackAndErrors(t *testing.T) {
	repo := resolved(t, t.TempDir())
	errUnsupported := errors.New("host unsupported")

	// Snapshot spaces are preferred when non-empty.
	hSnap := fakeHoldingLauncherHost{
		fakeHoldingHost: fakeHoldingHost{snapshot: &host.Layout{Spaces: []host.Space{{ID: "w-snap", Cwd: repo}}}},
		spaces:          []host.Space{{ID: "w-list", Cwd: repo}},
	}
	got, err := HostHoldingSpace(t.Context(), hSnap, repo, nil, func(host.Host) error { return errUnsupported })
	if err != nil || got.Workspace() != "w-snap" {
		t.Fatalf("snapshot match = %+v, %v", got, err)
	}

	// Snapshot error falls back to Launcher.Spaces.
	hFallback := fakeHoldingLauncherHost{
		fakeHoldingHost: fakeHoldingHost{snapshotErr: errors.New("snapshot unavailable")},
		spaces:          []host.Space{{ID: "w-list", Cwd: repo}},
	}
	got, err = HostHoldingSpace(t.Context(), hFallback, repo, nil, func(host.Host) error { return errUnsupported })
	if err != nil || got.Workspace() != "w-list" {
		t.Fatalf("fallback match = %+v, %v", got, err)
	}

	// Empty snapshot preserves Launcher.Spaces error rather than masking it as ErrNoHoldingSpace.
	hEmptyErr := fakeHoldingLauncherHost{
		fakeHoldingHost: fakeHoldingHost{snapshot: &host.Layout{}},
		spacesErr:       errors.New("workspace list unavailable"),
	}
	_, err = HostHoldingSpace(t.Context(), hEmptyErr, repo, nil, func(host.Host) error { return errUnsupported })
	if err == nil || !strings.Contains(err.Error(), "workspace list unavailable") || errors.Is(err, ErrNoHoldingSpace) {
		t.Fatalf("empty snapshot error = %v", err)
	}

	// Non-launcher host without snapshot spaces returns unsupported.
	hBare := fakeHoldingHost{snapshot: &host.Layout{}}
	if _, err := HostHoldingSpace(t.Context(), hBare, repo, nil, func(host.Host) error { return errUnsupported }); !errors.Is(err, errUnsupported) {
		t.Fatalf("unsupported host = %v, want %v", err, errUnsupported)
	}
}
