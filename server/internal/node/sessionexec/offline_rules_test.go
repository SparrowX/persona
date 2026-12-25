package sessionexec_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

func TestOfflineBucketSkipsMetadataReadForNonSpaceTranscripts(t *testing.T) {
	// Ordinary coding transcript inside 7d window with no state -> bucket 0 (no meta/bgScan read needed).
	if got := sessionexec.OfflineBucket(24*time.Hour, "", false, "-src-large-repo"); got != 0 {
		t.Fatalf("ordinary fresh coding project = %d, want 0", got)
	}
	// Ordinary coding transcript past 7d window -> dropped (-1).
	if got := sessionexec.OfflineBucket(10*24*time.Hour, "", false, "-src-large-repo"); got != -1 {
		t.Fatalf("ordinary stale coding project = %d, want -1", got)
	}
	// Known non-space state cwd -> bucket 0 when fresh, -1 when stale.
	if got := sessionexec.OfflineBucket(2*time.Hour, "/src/app", false, "-src-app"); got != 0 {
		t.Fatalf("known non-space fresh state = %d, want 0", got)
	}
	if got := sessionexec.OfflineBucket(10*24*time.Hour, "/src/app", false, "-src-app"); got != -1 {
		t.Fatalf("known non-space stale state = %d, want -1", got)
	}
	// Known health/space state cwd -> bucket 1 even past 7d.
	if got := sessionexec.OfflineBucket(10*24*time.Hour, "/home/u/.persona/health", false, "-home-u--persona-health"); got != 1 {
		t.Fatalf("known space state = %d, want 1", got)
	}
	// Encoded project that may be a Space without state -> 2 (caller uses metaQuick).
	if got := sessionexec.OfflineBucket(24*time.Hour, "", false, "-home-u--persona-tracks-work"); got != 2 {
		t.Fatalf("possible space project = %d, want 2", got)
	}
	if got := sessionexec.OfflineBucket(10*24*time.Hour, "", true, "-home-u--persona-health"); got != 2 {
		t.Fatalf("assistantSpace project = %d, want 2", got)
	}
}

func TestOfflineRefreshTTL(t *testing.T) {
	cases := []struct {
		name string
		scan time.Duration
		want time.Duration
	}{
		{name: "cold or cheap scan keeps the floor", scan: 0, want: sessionexec.OfflineCacheTTL},
		{name: "fast scan", scan: 5 * time.Second, want: sessionexec.OfflineCacheTTL},
		{name: "scan at the floor", scan: sessionexec.OfflineCacheTTL, want: sessionexec.OfflineCacheTTL},
		{name: "slow scan paces the interval to its cost", scan: 45 * time.Second, want: 45 * time.Second},
		{name: "very slow scan is capped", scan: 10 * time.Minute, want: sessionexec.OfflineCacheMaxTTL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionexec.OfflineRefreshTTL(tc.scan); got != tc.want {
				t.Fatalf("OfflineRefreshTTL(%s) = %s, want %s", tc.scan, got, tc.want)
			}
		})
	}
}

func TestOfflineProjectClassifiers(t *testing.T) {
	home := "/home/tester"
	asstBase := sessionexec.AssistantProjectName(home)
	if got, want := sessionexec.AssistantProjectOf(home, asstBase), identity.AssistantDir(home); got != want {
		t.Fatalf("AssistantProjectOf(assistant) = %q, want %q", got, want)
	}
	healthBase := strings.TrimSuffix(asstBase, "-assistant") + "-health"
	if got, want := sessionexec.AssistantProjectOf(home, healthBase), identity.HealthDir(home); got != want {
		t.Fatalf("AssistantProjectOf(health) = %q, want %q", got, want)
	}
	if got := sessionexec.AssistantProjectOf(home, asstBase+"-bin"); got != "" {
		t.Fatalf("AssistantProjectOf(prefix lookalike) = %q, want empty", got)
	}
	if !sessionexec.HealthSpaceProject(healthBase) || !sessionexec.HealthSpaceProject("-home-u--persona-health-m-abc-sub") || sessionexec.HealthSpaceProject("-work-repo") {
		t.Fatal("HealthSpaceProject classification mismatch")
	}
	if !sessionexec.IsMeetingRoomProject("-home-u--persona-guest-meeting-11111111-2222-3333-4444-555555555555") {
		t.Fatal("meeting room project must match")
	}
	if sessionexec.IsMeetingRoomProject("-home-u--persona-guest-meeting-not-a-uuid") {
		t.Fatal("non-UUID meeting room project must not match")
	}
	if !sessionexec.LauncherCheckRun("-tmp-persona-check-12345", "/tmp/persona-check-12345", false) {
		t.Fatal("missing temp dir must classify as launcher check run")
	}
	if sessionexec.LauncherCheckRun("-tmp-persona-check-12345", "/tmp/persona-check-12345", true) {
		t.Fatal("existing dir must not classify as launcher check run")
	}
	if sessionexec.LauncherCheckRun("-tmp-persona-check-12345", "/work/my-repo", false) {
		t.Fatal("unrelated start dir must not classify as launcher check run")
	}
}
