package hubhealth

import (
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The alerts about the server itself (docs/operations/config.md "Alerts about the server itself"): its database does
// not answer, or a disk it keeps its data on runs out. OwnerWatch decides when one is due and what it says from what
// the hub saw, and nothing else: it reads no clock, database or disk, so the tests can play any history. Every
// threshold is here.
const (
	// dbDownAfter: a database restart takes some tens of seconds, so only this long without one answer counts.
	dbDownAfter = 60 * time.Second
	// dbRemindFirst, dbRemindEvery: how long after the first alert, then after each reminder, the next one goes out.
	dbRemindFirst = time.Hour
	dbRemindEvery = 6 * time.Hour

	// A disk is low with less than diskLowFree left, or less than a tenth of a small disk, and full with less than
	// diskFullFree or 3%: the smaller of the two each time.
	diskLowFree     = int64(8) << 30
	diskLowPercent  = 10
	diskFullFree    = int64(2) << 30
	diskFullPercent = 3
	// diskRoomPercent of the low line has to be free before a disk has room again: 10 GB on a large disk.
	diskRoomPercent = 125
	// diskLowRemind, diskFullRemind: how often a disk that stays low, or full, is said again.
	diskLowRemind  = 24 * time.Hour
	diskFullRemind = 2 * time.Hour

	// steadyFor: trouble is over once it has been over this long. When it came back within troubleAgain of the last
	// all-clear, it has to be over for steadyAgain: a database that keeps restarting does not ring every few minutes.
	steadyFor    = 2 * time.Minute
	steadyAgain  = 30 * time.Minute
	troubleAgain = time.Hour
	// forgetAfter: an outage told of this long before a restart is not picked up again (OwnerWatchAfter).
	forgetAfter = 24 * time.Hour
)

// What an alert says: its text's key in locales/*/hub-server_alert.json, after onDBDisk for the disk of a database that
// has one of its own. The delivered pushes are remembered under OwnerAlert.Key, which a later build reads back, so
// these names stay.
const (
	alertDBDown   = "db_down"
	alertDBStill  = "db_still"
	alertDBBack   = "db_back"
	alertDiskLow  = "disk_low"
	alertDiskFull = "disk_full"
	alertDiskRoom = "disk_room"

	onDBDisk       = "db_"
	alertKeyPrefix = "server_alert."
)

// What an alert is about.
const (
	topicDB   = "db"
	topicDisk = "disk"
)

// OwnerAlert is one alert that is due.
type OwnerAlert struct {
	topic, says string
	lasted      time.Duration // how long the database has been, or was, down; zero: not known
	space       DiskSpace
}

// Key names what the alert says, for the record of delivered pushes (OwnerWatchAfter reads it back).
func (a OwnerAlert) Key() string { return alertKeyPrefix + a.says }

// Topic is what the alert is about, the same for every alert about it: a later one takes an earlier one's place.
func (a OwnerAlert) Topic() string { return alertKeyPrefix + a.topic }

// Payload is the alert's push in l.
func (a OwnerAlert) Payload(l i18n.Lang) map[string]any {
	text := a.says
	if a.says == alertDBBack && a.lasted == 0 {
		text = "db_back_again"
	}
	body := i18n.T(l, "hub-server_alert."+text, i18n.Args{"for": lastedText(l, a.lasted), "free": sizeText(a.space.free), "total": sizeText(a.space.total)})
	return map[string]any{"aps": map[string]any{"alert": map[string]any{"title": "Persona", "body": body}, "sound": "default"}}
}

// lastedText is how long, in minutes at least: an alert is never sooner than one.
func lastedText(l i18n.Lang, d time.Duration) string {
	m := max(1, int64(d/time.Minute))
	switch {
	case m < 60:
		return i18n.T(l, "hub-server_alert.minutes", i18n.Args{"count": m})
	case m%60 == 0:
		return i18n.T(l, "hub-server_alert.hours", i18n.Args{"count": m / 60})
	}
	return i18n.T(l, "hub-server_alert.hours_minutes", i18n.Args{"h": m / 60, "m": m % 60})
}

func sizeText(n int64) string {
	if n < 1<<30 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

// OwnerWatch is what the hub remembers between two looks at itself. The zero OwnerWatch has seen no trouble.
type OwnerWatch struct {
	db           dbWatch
	disk, dbDisk diskWatch
}

// Look takes what the hub sees at now and returns the watch for the next look and the alerts due: whether its database
// answered, the space of the disk that holds the hub's data and that of the disk that holds the database's, when that is
// another one. A zero DiskSpace says nothing about its disk: it cannot be seen.
func (w OwnerWatch) Look(now time.Time, dbAnswers bool, data, database DiskSpace) (OwnerWatch, []OwnerAlert) {
	var due []OwnerAlert
	tell := func(a OwnerAlert) { due = append(due, a) }
	w.db = w.db.look(now, dbAnswers, tell)
	w.disk = w.disk.look(now, "", data, tell)
	w.dbDisk = w.dbDisk.look(now, onDBDisk, database, tell)
	return w, due
}

// Unsaid is w, the watch after a look at which a was due, when nobody could be told: what a is about is as it was
// before that look, so the next one says it again.
func (w OwnerWatch) Unsaid(a OwnerAlert, before OwnerWatch) OwnerWatch {
	switch a.topic {
	case topicDB:
		w.db = before.db
	case topicDisk:
		w.disk = before.disk
	default:
		w.dbDisk = before.dbDisk
	}
	return w
}

// OwnerWatchAfter is the watch of a hub that starts at now, from the alerts sent before it, oldest first (each one's Key
// and time). A hub restarts several times a day: it goes on with what it told instead of telling it again.
func OwnerWatchAfter(now time.Time, sent iter.Seq2[string, time.Time]) OwnerWatch {
	var w OwnerWatch
	for key, at := range sent {
		says, ours := strings.CutPrefix(key, alertKeyPrefix)
		if !ours {
			continue
		}
		switch says {
		case alertDBDown:
			since := at.Add(-dbDownAfter)
			w.db = dbWatch{downSince: since, restored: true, told: 1, toldAt: at, steady: steadyNeeded(since, w.db.clearedAt), clearedAt: w.db.clearedAt}
			continue
		case alertDBStill:
			w.db.told, w.db.toldAt = w.db.told+1, at
			continue
		case alertDBBack:
			w.db = dbWatch{clearedAt: at}
			continue
		}
		disk := &w.disk
		if rest, onDB := strings.CutPrefix(says, onDBDisk); onDB {
			disk, says = &w.dbDisk, rest
		}
		switch says {
		case alertDiskLow, alertDiskFull:
			*disk = disk.saying(at, says == alertDiskFull)
		case alertDiskRoom:
			*disk = diskWatch{clearedAt: at}
		}
	}
	if w.db.told > 0 && (w.db.downSince.IsZero() || now.Sub(w.db.toldAt) > forgetAfter) {
		w.db = dbWatch{clearedAt: w.db.clearedAt}
	}
	return w
}

// steadyNeeded is how long trouble that began at since has to be over before the all-clear, the last one given at
// clearedAt (zero: none).
func steadyNeeded(since, clearedAt time.Time) time.Duration {
	if !clearedAt.IsZero() && since.Sub(clearedAt) < troubleAgain {
		return steadyAgain
	}
	return steadyFor
}

// dbWatch follows the database. An outage is dbDownAfter without one answer; a shorter gap is none, but the all-clear
// waits until the database has answered every look for steadyFor.
type dbWatch struct {
	missSince time.Time     // the first of the looks it has not answered since; zero: it answered the last one
	okSince   time.Time     // the first of the looks it answered without a gap, up to the last gap
	downSince time.Time     // when the outage began, or the first of several with less than steadyFor between two
	upSince   time.Time     // the first answer since the last outage; zero: it is still out
	told      int           // how many alerts the owner had about it
	toldAt    time.Time     // the last of them
	steady    time.Duration // how long it has to be over for the all-clear
	restored  bool          // told by the hub that ran before: how long the outage was is not known
	clearedAt time.Time     // the last all-clear
}

func (d dbWatch) look(now time.Time, answers bool, tell func(OwnerAlert)) dbWatch {
	if !answers {
		if d.missSince.IsZero() {
			d.missSince = now
		}
		if now.Sub(d.missSince) < dbDownAfter {
			return d
		}
		if d.downSince.IsZero() || d.restored || !d.upSince.IsZero() && d.missSince.Sub(d.upSince) >= steadyFor {
			d.downSince, d.restored = d.missSince, false
		}
		d.upSince = time.Time{}
		remind := dbRemindEvery
		if d.told == 1 {
			remind = dbRemindFirst
		}
		switch {
		case d.told == 0:
			d.steady = steadyNeeded(d.downSince, d.clearedAt)
			tell(OwnerAlert{topic: topicDB, says: alertDBDown, lasted: now.Sub(d.downSince)})
		case now.Sub(d.toldAt) >= remind:
			tell(OwnerAlert{topic: topicDB, says: alertDBStill, lasted: now.Sub(d.downSince)})
		default:
			return d
		}
		d.told, d.toldAt = d.told+1, now
		return d
	}
	if d.okSince.IsZero() || !d.missSince.IsZero() {
		d.okSince, d.missSince = now, time.Time{}
	}
	if d.told == 0 { // nothing was said
		d.downSince = time.Time{}
		return d
	}
	if d.upSince.IsZero() {
		d.upSince = now
	}
	if now.Sub(d.upSince) < d.steady || now.Sub(d.okSince) < steadyFor {
		return d
	}
	back := OwnerAlert{topic: topicDB, says: alertDBBack, lasted: d.upSince.Sub(d.downSince)}
	if d.restored {
		back.lasted = 0
	}
	tell(back)
	return dbWatch{okSince: d.okSince, clearedAt: now}
}

// diskWatch follows one disk.
type diskWatch struct {
	lowSince  time.Time // when the owner was first told that it runs out; zero: they were not
	toldAt    time.Time // the last alert
	fullAt    time.Time // the last one that it is full
	roomSince time.Time // told, and there is room again: since when
	clearedAt time.Time // the last all-clear
}

// saying is d once the owner is told at now that the disk is low, or full.
func (d diskWatch) saying(now time.Time, full bool) diskWatch {
	if d.lowSince.IsZero() {
		d.lowSince = now
	}
	d.toldAt, d.roomSince = now, time.Time{}
	if full {
		d.fullAt = now
	}
	return d
}

func (d diskWatch) look(now time.Time, which string, space DiskSpace, tell func(OwnerAlert)) diskWatch {
	if space.total <= 0 {
		return d
	}
	say := func(says string) { tell(OwnerAlert{topic: which + topicDisk, says: which + says, space: space}) }
	low := min(diskLowFree, space.total/100*diskLowPercent)
	full := min(diskFullFree, space.total/100*diskFullPercent)
	room := low / 100 * diskRoomPercent
	if space.free < room {
		d.roomSince = time.Time{}
	}
	switch {
	case space.free < full && (d.fullAt.IsZero() || now.Sub(d.fullAt) >= diskFullRemind):
		say(alertDiskFull)
		return d.saying(now, true)
	case space.free < low && (d.lowSince.IsZero() || now.Sub(d.toldAt) >= diskLowRemind):
		say(alertDiskLow)
		return d.saying(now, false)
	case space.free < room || d.lowSince.IsZero():
		return d
	}
	if d.roomSince.IsZero() {
		d.roomSince = now
	}
	if now.Sub(d.roomSince) < steadyNeeded(d.lowSince, d.clearedAt) {
		return d
	}
	say(alertDiskRoom)
	return diskWatch{clearedAt: now}
}
