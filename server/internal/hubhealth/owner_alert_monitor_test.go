package hubhealth

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// deafStore is a database that never answers, asked where its files are.
type deafStore struct{ asked chan struct{} }

func (s deafStore) DataDirectory(ctx context.Context) (string, bool) {
	close(s.asked)
	<-ctx.Done()
	return "", false
}

var start = time.Date(2026, 12, 24, 20, 0, 0, 0, time.UTC)

func none(func(string, time.Time) bool) {}

// Neither the database nor a disk that hangs (a network mount) holds up the word that the database is down.
func TestOwnerAlertsWaitForNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got []string
		ctx, stop := context.WithCancel(t.Context())
		defer synctest.Wait() // what still waits then ends, and logs, before the test does
		defer stop()
		store := deafStore{make(chan struct{})}
		o := StartOwnerAlerts(ctx, t.TempDir(), "postgres://persona@127.0.0.1:1/persona", store,
			none, func(a OwnerAlert) bool { got = append(got, a.Key()); return true }, t.Logf)
		<-store.asked
		reads := 0
		o.space = func(string) DiskSpace { reads++; <-ctx.Done(); return DiskSpace{} }
		for i := range 13 {
			o.Look(start.Add(time.Duration(i)*5*time.Second), false)
			synctest.Wait()
		}
		if !slices.Equal(got, []string{"server_alert.db_down"}) || reads != 1 {
			t.Errorf("after a minute without an answer: %v, %d reads of the disk", got, reads)
		}
	})
}

// With no phone paired nobody was told: the first one paired hears it at the next look, once.
func TestOwnerAlertsWaitForAPhone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got []string
		paired := false
		o := StartOwnerAlerts(t.Context(), "data", "", nil, none, func(a OwnerAlert) bool {
			if paired {
				got = append(got, a.Key())
			}
			return paired
		}, t.Logf)
		o.space = func(string) DiskSpace { return NewDiskSpace(1, 1<<30, 200<<30) }
		for i := range 60 {
			paired = i >= 30
			o.Look(start.Add(time.Duration(i)*5*time.Second), false)
			synctest.Wait()
		}
		if !slices.Equal(got, []string{"server_alert.db_down", "server_alert.disk_full"}) {
			t.Errorf("the phone paired later got %v", got)
		}
	})
}

// The database's files on the same disk are no second matter; on another one they are, and a disk that cannot be seen
// is none.
func TestOwnerAlertsTellDisksApart(t *testing.T) {
	const full, total = 1 << 30, 200 << 30
	for name, tc := range map[string]struct {
		disks map[string]DiskSpace
		want  []string
	}{
		"one disk":            {map[string]DiskSpace{"data": NewDiskSpace(1, full, total), "db": NewDiskSpace(1, full, total)}, []string{"server_alert.disk_full"}},
		"two disks":           {map[string]DiskSpace{"data": NewDiskSpace(1, full, total), "db": NewDiskSpace(2, full/2, total)}, []string{"server_alert.disk_full", "server_alert.db_disk_full"}},
		"two volumes of one":  {map[string]DiskSpace{"data": NewDiskSpace(1, full, total), "db": NewDiskSpace(2, full+4096, total/2)}, []string{"server_alert.disk_full"}},
		"db not seen":         {map[string]DiskSpace{"data": NewDiskSpace(1, full, total)}, []string{"server_alert.disk_full"}},
		"only db seen, empty": {map[string]DiskSpace{"db": NewDiskSpace(2, 0, total)}, []string{"server_alert.db_disk_full"}},
		"nothing seen":        {nil, nil},
		"only db is low":      {map[string]DiskSpace{"data": NewDiskSpace(1, total/2, total), "db": NewDiskSpace(2, full, total)}, []string{"server_alert.db_disk_full"}},
	} {
		synctest.Test(t, func(t *testing.T) {
			dir := "db"
			var got []string
			o := &OwnerAlerts{dataDir: "data", send: func(a OwnerAlert) bool { got = append(got, a.Key()); return true },
				space: func(dir string) DiskSpace { return tc.disks[dir] }}
			o.dbDir.Store(&dir)
			for range 2 { // the second look has what the first one read
				o.Look(time.Now(), true)
				synctest.Wait()
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s: %v, want %v", name, got, tc.want)
			}
		})
	}
}
