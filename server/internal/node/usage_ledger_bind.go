package node

import (
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/node/usagezst"
)

// usageLedgerZst adapts the frozen node/usagezst package to the
// usageledger.ZstEngine port so the leaf stays node-free.
type usageLedgerZst struct{}

func (usageLedgerZst) IsZst(path string) bool { return usagezst.IsZst(path) }

func (usageLedgerZst) StartOffsetFrom(path string, size int64, cutoff time.Time, small int64) (int64, int64) {
	return usagezst.StartOffsetFrom(path, size, cutoff, small)
}

func (usageLedgerZst) StreamLive(path string, size int64, open usageledger.OpenFunc, eachLine func(io.Reader, func([]byte)) int64, fn func([]byte)) (int64, bool) {
	return usagezst.StreamLive(path, size, func(p string) (*os.File, error) { return open(p) }, eachLine, fn)
}

func (usageLedgerZst) FirstTime(b []byte) time.Time { return usagezst.FirstTime(b) }
func (usageLedgerZst) FirstCwd(b []byte) string     { return usagezst.FirstCwd(b) }

func init() {
	usageledger.Host.Zst = usageLedgerZst{}
	usageledger.Host.Open = os.Open
	usageledger.Host.RealPath = realPath
	usageledger.Host.GitTimed = gitTimed
	usageledger.Host.CodexSource = codexUsageSource
}
