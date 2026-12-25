package orchestrator

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// Local registered-source scan bounds (historical node constants).
const (
	LocalFileMaxBytes   = 64 << 10
	LocalFileMaxSources = 32
	localFileMaxEntries = 128
	LocalFileScanBudget = 2 * time.Second
)

// localSlug validates a registered file name during the directory scan; the
// same pattern is enforced by usagequota on the parsed provider.
var localSlug = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// LocalFileKey returns the source key for a registered file name.
func LocalFileKey(name string) string { return usagequota.LocalFileKey(name) }

// ParseLocalUsageFile parses one registered source file.
func ParseLocalUsageFile(data []byte, now time.Time) (proto.UsageAccount, bool) {
	return usagequota.ParseLocalUsageFile(data, now)
}

// ReadLocalUsageFiles is the platform-specific registered-source scan. The
// unix build walks <stateDir>/usage/sources with ownership/mode checks; other
// platforms return nil (the feature requires POSIX checks).
func ReadLocalUsageFiles(ctx context.Context, stateDir string, now time.Time) map[string]proto.UsageNodeAccount {
	return readLocalUsageFiles(ctx, stateDir, now)
}
