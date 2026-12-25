package hubhealth

import (
	"context"
	"iter"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/pgdocker"
)

// OwnerAlerts runs an OwnerWatch on the hub: it looks at the disks and hands on what is due. It asks the database only
// where its files are, once, when the hub starts; an alert waits for nothing the database or a disk has to answer.
type OwnerAlerts struct {
	watch   OwnerWatch
	dataDir string
	dbDir   atomic.Pointer[string] // where the database's files are on this computer; nil: not known
	space   func(dir string) DiskSpace
	send    func(OwnerAlert) bool

	reading atomic.Bool                  // a read of the disks is under way: it can hang with a network mount
	read    atomic.Pointer[[2]DiskSpace] // the last one's result, until a look takes it
}

// StartOwnerAlerts watches for the hub that keeps its data in dataDir and its database behind databaseURL. sent are the
// alerts sent before (OwnerWatchAfter), store is asked for the database's directory, and send pushes one to the owner:
// false when there is nobody to push to yet.
func StartOwnerAlerts(ctx context.Context, dataDir, databaseURL string, store any, sent iter.Seq2[string, time.Time],
	send func(OwnerAlert) bool, logf func(string, ...any)) *OwnerAlerts {
	o := &OwnerAlerts{watch: OwnerWatchAfter(time.Now(), sent), dataDir: dataDir, space: diskSpaceOf, send: send}
	server, ok := store.(interface {
		DataDirectory(context.Context) (string, bool)
	})
	if !ok {
		return o
	}
	go func() {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		dir, ok := server.DataDirectory(ctx)
		if ok {
			dir, ok = pgdocker.HostPath(ctx, pgdocker.RunCommand, databaseURL, dir)
		}
		if !ok {
			logf("server alerts: the database's disk cannot be seen from here, so it is not watched")
			return
		}
		o.dbDir.Store(&dir)
	}()
	return o
}

// Look takes one look: dbAnswers says whether the database just answered. The disks are as read since the last look.
func (o *OwnerAlerts) Look(now time.Time, dbAnswers bool) {
	var disks [2]DiskSpace
	if read := o.read.Swap(nil); read != nil {
		disks = *read
	}
	if o.reading.CompareAndSwap(false, true) {
		go func() {
			defer o.reading.Store(false)
			read := o.readDisks()
			o.read.Store(&read)
		}()
	}
	before := o.watch
	after, due := before.Look(now, dbAnswers, disks[0], disks[1])
	for _, a := range due {
		if !o.send(a) {
			after = after.Unsaid(a, before)
		}
	}
	o.watch = after
}

// readDisks reads the disk of the hub's data and the database's when that is another one.
func (o *OwnerAlerts) readDisks() [2]DiskSpace {
	data := o.space(o.dataDir)
	if dir := o.dbDir.Load(); dir != nil {
		if database := o.space(*dir); !database.sharesWith(data) {
			return [2]DiskSpace{data, database}
		}
	}
	return [2]DiskSpace{data}
}
