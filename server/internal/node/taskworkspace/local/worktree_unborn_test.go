package local

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func unbornTestRepo(t *testing.T, dir string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	repo := mkdir(t, dir)
	runPullGit(t, repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(repo, "notes.txt"), []byte("draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestRequireCommitRefusesUnbornRepoAndFollowsLocale(t *testing.T) {
	empty := unbornTestRepo(t, filepath.Join(t.TempDir(), "scratchpad"))
	repo, err := RepoAt(t.Context(), empty)
	if err != nil {
		t.Fatal(err)
	}
	for locale, want := range map[string]string{"en": "has no commits yet", "ja": "コミットがない"} {
		ctx := i18n.With(t.Context(), i18n.Resolve(locale))
		err := RequireCommit(ctx, repo)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeWorktreeNoCommits || strings.Contains(re.Message, "invalid reference") || !strings.Contains(re.Message, want) {
			t.Fatalf("RequireCommit(%s) = %v", locale, err)
		}
	}
}

func TestRequireCommitAcceptsOrphanHeadAndFetchedOnlyRepo(t *testing.T) {
	committed := portRepo(t)

	// HEAD on an orphan branch still passes when another ref has commits.
	runPullGit(t, committed, "checkout", "--orphan", "gh-pages")
	repo, err := RepoAt(t.Context(), committed)
	if err != nil {
		t.Fatal(err)
	}
	if err := RequireCommit(t.Context(), repo); err != nil {
		t.Fatalf("orphan HEAD with commits elsewhere refused: %v", err)
	}

	// An unborn repository whose only commits were fetched passes.
	fetched := unbornTestRepo(t, filepath.Join(t.TempDir(), "fetched"))
	runPullGit(t, fetched, "remote", "add", "origin", committed)
	runPullGit(t, fetched, "fetch", "--quiet", "origin")
	fetchedRepo, err := RepoAt(t.Context(), fetched)
	if err != nil {
		t.Fatal(err)
	}
	if err := RequireCommit(t.Context(), fetchedRepo); err != nil {
		t.Fatalf("fetched-only repository refused: %v", err)
	}
}
