package codexhistory

import (
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/link"
)

// lockRetryInterval is how long LockFileWithWait sleeps between contended lock
// attempts.
const lockRetryInterval = 50 * time.Millisecond

// LockFileWithWait takes the lock at path, waiting up to wait for another writer
// (of this process or another) to finish; any other error (the file cannot be
// made, the file system has no locks) is returned at once.
func LockFileWithWait(path string, wait time.Duration) (func(), error) {
	deadline := time.Now().Add(wait)
	for {
		release, err := link.LockFile(path, false)
		if err == nil || !errors.Is(err, link.ErrLocked) || time.Now().After(deadline) {
			return release, err
		}
		time.Sleep(lockRetryInterval)
	}
}
