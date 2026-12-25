package hubhealth_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/hubhealth"
	"github.com/nwverse/persona/server/internal/i18n"
)

const gib = int64(1) << 30

var start = time.Date(2026, 12, 24, 20, 0, 0, 0, time.UTC)

func room(free, total int64) hubhealth.DiskSpace {
	return hubhealth.NewDiskSpace(1, free, total)
}

// alertLog is what the owner got, by its key's last part, with the time of each.
type alertLog struct {
	says []string
	at   []time.Time
}

func (l *alertLog) add(now time.Time, due []hubhealth.OwnerAlert) {
	for _, a := range due {
		l.says, l.at = append(l.says, strings.TrimPrefix(a.Key(), "server_alert.")), append(l.at, now)
	}
}

// sent is the log as a hub that starts later reads it.
func (l *alertLog) sent(yield func(string, time.Time) bool) {
	if !yield("todo_12", start) { // another push's key
		return
	}
	for i, s := range l.says {
		if !yield("server_alert."+s, l.at[i]) {
			return
		}
	}
}

// The night this is for: the disk fills, the database drops out for a moment, then for 37 minutes, then for an hour.
func TestTheNightTheDatabaseStopped(t *testing.T) {
	var w hubhealth.OwnerWatch
	var got []string
	minute := func(m float64) time.Time { return start.Add(time.Duration(m * float64(time.Minute))) }
	for now := start; now.Before(minute(240)); now = now.Add(5 * time.Second) {
		down := func(from, to float64) bool { return !now.Before(minute(from)) && now.Before(minute(to)) }
		free := 17 * gib
		if down(20, 200) {
			free = 7 * gib
		}
		if down(46, 200) {
			free = 100 << 20
		}
		var due []hubhealth.OwnerAlert
		w, due = w.Look(now, !down(47, 47.6) && !down(52, 89) && !down(98, 163), room(free, 200*gib), hubhealth.DiskSpace{})
		for _, a := range due {
			aps := a.Payload(i18n.En)["aps"].(map[string]any)["alert"].(map[string]any)
			got = append(got, now.Sub(start).String()+" "+a.Topic()+" "+aps["body"].(string))
		}
	}
	want := []string{
		"20m0s server_alert.disk The server’s disk is almost full: 7.0 GB left of 200.0 GB. Free some space. Once it is full, new messages and tasks can’t be saved.",
		"46m0s server_alert.disk The server’s disk is about to run out: 100 MB left. Free some space now, or it will stop saving anything.",
		"53m0s server_alert.db The server can’t save anything: its database has been down for 1 minute. New messages and tasks may not be kept. Check the computer that runs the Persona server. Often the disk is full.",
		"1h31m0s server_alert.db The server can save again. Its database was down for 37 minutes.",
		"1h39m0s server_alert.db The server can’t save anything: its database has been down for 1 minute. New messages and tasks may not be kept. Check the computer that runs the Persona server. Often the disk is full.",
		"2h39m0s server_alert.db The server still can’t save anything: its database has been down for 1 h 1 min.",
		"2h46m0s server_alert.disk The server’s disk is about to run out: 100 MB left. Free some space now, or it will stop saving anything.",
		"3h13m0s server_alert.db The server can save again. Its database was down for 1 h 5 min.",
		"3h22m0s server_alert.disk The server’s disk has room again: 17.0 GB left.",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the owner got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// play looks every five seconds until end and is what the owner reads; down says whether the database is out by then.
func play(w hubhealth.OwnerWatch, end time.Duration, down func(at time.Duration) bool) (hubhealth.OwnerWatch, []string) {
	var got []string
	for at := time.Duration(0); at < end; at += 5 * time.Second {
		var due []hubhealth.OwnerAlert
		w, due = w.Look(start.Add(at), !down(at), hubhealth.DiskSpace{}, hubhealth.DiskSpace{})
		for _, a := range due {
			aps := a.Payload(i18n.En)["aps"].(map[string]any)["alert"].(map[string]any)
			got = append(got, at.String()+" "+aps["body"].(string))
		}
	}
	return w, got
}

// A look that finds no answer now and then is no outage: it neither says that the last one goes on nor holds up its
// all-clear for good.
func TestAMissedLookIsNoOutage(t *testing.T) {
	_, got := play(hubhealth.OwnerWatch{}, 12*time.Hour, func(at time.Duration) bool {
		return at < 2*time.Minute || at >= 20*time.Minute && at < 20*time.Minute+70*time.Second || at > 22*time.Minute && at%(25*time.Minute) == 0
	})
	for i, want := range []string{"1m0s The server can’t save", "4m0s The server can save again. Its database was down for 2 minutes.", "21m0s The server can’t save", "52m5s The server can save again. Its database was down for 1 minute."} {
		if len(got) != 4 || !strings.HasPrefix(got[i], want) {
			t.Fatalf("the owner got:\n%s", strings.Join(got, "\n"))
		}
	}
}

// Two outages with time between them are not one long one, though a look was missed right before the second.
func TestAnOutageLastsFromItsOwnBeginning(t *testing.T) {
	_, got := play(hubhealth.OwnerWatch{}, 2*time.Hour, func(at time.Duration) bool {
		first, second := 10*time.Minute, 38*time.Minute
		return at < 2*time.Minute || at >= first && at < first+2*time.Minute || at == second-30*time.Second || at >= second && at < second+2*time.Minute
	})
	if last := got[len(got)-1]; len(got) != 4 || last != "1h10m0s The server can save again. Its database was down for 2 minutes." {
		t.Fatalf("the owner got:\n%s", strings.Join(got, "\n"))
	}
}

// A hub that ran neither when the database came back nor for some time after does not know how long it was down. One
// that lost the record with the database says nothing of the old outage, and tells the next.
func TestAnOutageOfAHubThatRanBefore(t *testing.T) {
	never := func(time.Duration) bool { return false }
	told := func(yield func(string, time.Time) bool) { yield("server_alert.db_down", start.Add(-20*time.Hour)) }
	if _, got := play(hubhealth.OwnerWatchAfter(start, told), time.Hour, never); !slices.Equal(got, []string{"2m0s The server can save again."}) {
		t.Errorf("after 20 hours without a hub: %v", got)
	}
	_, got := play(hubhealth.OwnerWatchAfter(start, func(func(string, time.Time) bool) {}), time.Hour, func(at time.Duration) bool { return at >= 30*time.Minute })
	if len(got) != 1 || !strings.HasPrefix(got[0], "31m0s ") {
		t.Errorf("with the record lost: %v", got)
	}
}

// Whatever the database does, and however often the hub restarts, the owner hears of an outage once it has lasted a
// minute, of its end once that has lasted, of nothing twice too soon, and of only so much in an hour.
func TestDatabaseAlertsHoldForAnyHistory(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var w hubhealth.OwnerWatch
		var log alertLog
		now, open, lastSaid := start, false, time.Time{}
		runSince, reminders := now, 0 // since when it has been as it is, as far as this hub has seen
		var cleared, outageFrom time.Time
		quietSince := now // since when there was no outage
		up := true
		for range rapid.IntRange(1, 14).Draw(t, "stretches") {
			next := rapid.Bool().Draw(t, "answers")
			lasts := time.Duration(rapid.SampledFrom([]int{3, 30, 55, 65, 100, 130, 600, 1700, 1900, 4000, 30000}).Draw(t, "seconds")) * time.Second
			for end := now.Add(lasts); now.Before(end); {
				now = now.Add(time.Duration(rapid.IntRange(4, 8).Draw(t, "step")) * time.Second)
				if next != up {
					up, runSince = next, now
				}
				if up && rapid.IntRange(0, 400).Draw(t, "restart") == 0 { // a hub starts only when its database answers
					w, runSince, quietSince = hubhealth.OwnerWatchAfter(now, log.sent), now, now
				}
				var due []hubhealth.OwnerAlert
				w, due = w.Look(now, up, hubhealth.DiskSpace{}, hubhealth.DiskSpace{})
				log.add(now, due)
				run := now.Sub(runSince)
				if !up && run >= time.Minute {
					quietSince = time.Time{}
				} else if up && quietSince.IsZero() {
					quietSince = now
				}
				if len(due) > 1 {
					t.Fatalf("%d alerts at once", len(due))
				}
				for range due {
					switch says := log.says[len(log.says)-1]; says {
					case "db_down":
						if open || up || run < time.Minute {
							t.Fatalf("%s: open=%v answers=%v for %s", says, open, up, run)
						}
						open, reminders, outageFrom = true, 0, runSince
					case "db_still":
						need := 6 * time.Hour
						if reminders == 0 {
							need = time.Hour
						}
						if !open || up || run < time.Minute || now.Sub(lastSaid) < need {
							t.Fatalf("%s: open=%v answers=%v for %s, %s after the last", says, open, up, run, now.Sub(lastSaid))
						}
						reminders++
					case "db_back":
						need := 2 * time.Minute
						if !cleared.IsZero() && outageFrom.Sub(cleared) < 59*time.Minute { // a restart may put an outage's start a little off
							need = 30 * time.Minute
						}
						if !open || !up || run < 2*time.Minute || now.Sub(quietSince) < need {
							t.Fatalf("%s: open=%v answers=%v for %s, no outage for %s, want %s", says, open, up, run, now.Sub(quietSince), need)
						}
						open, cleared = false, now
					default:
						t.Fatalf("unexpected %s", says)
					}
					lastSaid = now
				}
				if !up && !open && run >= time.Minute {
					t.Fatalf("down for %s and the owner was not told", run)
				}
				if !up && open && run >= time.Minute && now.Sub(lastSaid) > 6*time.Hour+8*time.Second {
					t.Fatalf("down, and nothing said for %s", now.Sub(lastSaid))
				}
				if up && open && run >= 2*time.Minute && now.Sub(quietSince) >= 30*time.Minute {
					t.Fatalf("no outage for %s and the owner was not told", now.Sub(quietSince))
				}
			}
		}
		log.atMost(t, 8)
	})
}

// The same for a disk whose free space wanders over every line.
func TestDiskAlertsHoldForAnyHistory(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		total := rapid.SampledFrom([]int64{10 * gib, 40 * gib, 200 * gib, 4000 * gib}).Draw(t, "total")
		low, full := min(8*gib, total/10), min(2*gib, total*3/100)
		var w hubhealth.OwnerWatch
		var log alertLog
		now, told := start, false
		var lastSaid, lastFull, roomSince time.Time
		for range rapid.IntRange(1, 12).Draw(t, "stretches") {
			free := rapid.SampledFrom([]int64{0, full / 2, full + full/10, low * 9 / 10, low * 11 / 10, low * 13 / 10, total / 2}).Draw(t, "free")
			lasts := time.Duration(rapid.SampledFrom([]int{1, 5, 40, 200, 1500}).Draw(t, "minutes")) * time.Minute
			for end := now.Add(lasts); now.Before(end); {
				now = now.Add(time.Duration(rapid.IntRange(20, 60).Draw(t, "step")) * time.Second)
				seen := room(free, total)
				if rapid.IntRange(0, 20).Draw(t, "unseen") == 0 {
					seen = hubhealth.DiskSpace{}
				}
				if rapid.IntRange(0, 100).Draw(t, "restart") == 0 {
					w, roomSince = hubhealth.OwnerWatchAfter(now, log.sent), time.Time{}
				}
				var due []hubhealth.OwnerAlert
				w, due = w.Look(now, true, seen, hubhealth.DiskSpace{})
				log.add(now, due)
				if seen == (hubhealth.DiskSpace{}) {
					if len(due) > 0 {
						t.Fatal("an alert about a disk that was not seen")
					}
					continue
				}
				hasRoom := free >= low*5/4
				if !hasRoom {
					roomSince = time.Time{}
				} else if roomSince.IsZero() {
					roomSince = now
				}
				for range due {
					switch says := log.says[len(log.says)-1]; says {
					case "disk_full":
						if free >= full || !lastFull.IsZero() && now.Sub(lastFull) < 2*time.Hour {
							t.Fatalf("full with %d free, %s after the last", free, now.Sub(lastFull))
						}
						told, lastFull = true, now
					case "disk_low":
						if free >= low || told && now.Sub(lastSaid) < 24*time.Hour {
							t.Fatalf("low with %d free, %s after the last", free, now.Sub(lastSaid))
						}
						told = true
					case "disk_room":
						if !told || !hasRoom || now.Sub(roomSince) < 2*time.Minute {
							t.Fatalf("room with %d free for %s, told=%v", free, now.Sub(roomSince), told)
						}
						told, lastFull = false, time.Time{}
					default:
						t.Fatalf("unexpected %s", says)
					}
					lastSaid = now
				}
				if free < low && !told {
					t.Fatalf("%d of %d free and the owner was not told", free, total)
				}
				if free < full && now.Sub(lastFull) >= 2*time.Hour {
					t.Fatalf("full, and nothing said for %s", now.Sub(lastFull))
				}
				if hasRoom && told && now.Sub(roomSince) >= 30*time.Minute {
					t.Fatalf("room for %s and the owner was not told", now.Sub(roomSince))
				}
			}
		}
		log.atMost(t, 8)
	})
}

// atMost fails when any hour brought more than n alerts.
func (l *alertLog) atMost(t *rapid.T, n int) {
	for i := n; i < len(l.at); i++ {
		if l.at[i].Sub(l.at[i-n]) < time.Hour {
			t.Fatalf("%d alerts in %s: %v", n+1, l.at[i].Sub(l.at[i-n]), l.says[i-n:i+1])
		}
	}
}

// Two disks are two matters: each has its own alerts, and names which disk it is.
func TestTheDatabasesOwnDisk(t *testing.T) {
	w, due := hubhealth.OwnerWatch{}.Look(start, true, room(100*gib, 200*gib), room(gib, 200*gib))
	if len(due) != 1 || due[0].Key() != "server_alert.db_disk_full" || due[0].Topic() != "server_alert.db_disk" {
		t.Fatalf("a full database disk: %+v", due)
	}
	w = hubhealth.OwnerWatchAfter(start.Add(time.Hour), func(yield func(string, time.Time) bool) { yield(due[0].Key(), start) })
	if _, due = w.Look(start.Add(time.Hour), true, room(gib, 200*gib), room(gib, 200*gib)); len(due) != 1 || due[0].Topic() != "server_alert.disk" {
		t.Fatalf("the other disk an hour later, after a restart: %+v", due)
	}
}

// Every alert reads in every language, in words an owner knows.
func TestOwnerAlertTexts(t *testing.T) {
	seen := map[string]bool{}
	var w hubhealth.OwnerWatch
	look := func(at time.Duration, up bool, free int64) {
		var due []hubhealth.OwnerAlert
		w, due = w.Look(start.Add(at), up, room(free, 200*gib), room(free, 200*gib))
		for _, a := range due {
			seen[a.Key()] = true
			for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
				body := a.Payload(l)["aps"].(map[string]any)["alert"].(map[string]any)["body"].(string)
				if body == "" || strings.Contains(body, "server_alert") || strings.ContainsAny(body, "{}") {
					t.Errorf("%s in %s: %q", a.Key(), l, body)
				}
				for _, word := range []string{"hub", "node", "postgres", "daemon"} {
					if strings.Contains(strings.ToLower(body), word) {
						t.Errorf("%s in %s says %q: %q", a.Key(), l, word, body)
					}
				}
			}
		}
	}
	look(0, false, 7*gib)
	look(time.Minute, false, gib)
	look(2*time.Hour, false, gib)
	look(3*time.Hour, true, 50*gib)
	look(4*time.Hour, true, 50*gib)
	sent := func(yield func(string, time.Time) bool) { yield("server_alert.db_down", start) }
	w = hubhealth.OwnerWatchAfter(start.Add(5*time.Hour), sent) // back, for how long is not known
	look(5*time.Hour, true, 50*gib)
	look(6*time.Hour, true, 50*gib)
	if len(seen) != 9 {
		t.Errorf("only these alerts were read: %v", seen)
	}
}
