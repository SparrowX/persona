package panebind

import (
	"testing"

	"pgregory.net/rapid"
)

func TestArchiveMethod(t *testing.T) {
	for _, tc := range []struct {
		method string
		want   bool
	}{
		{"session.archive", true},
		{"session.archive_guarded", true},
		{"session.unarchive", true},
		{"session.send", false},
		{"session.seen", false},
		{"session.echo_status", false},
		{"session.items", false},
		{"", false},
	} {
		if got := archiveMethod(tc.method); got != tc.want {
			t.Errorf("archiveMethod(%q) = %v, want %v", tc.method, got, tc.want)
		}
	}
}

func TestOpenCallNeedsPresence(t *testing.T) {
	never := func(t *testing.T) func() bool {
		return func() bool {
			t.Fatal("runtimeArchives callback must not be invoked for non-archive methods")
			return true
		}
	}

	for _, tc := range []struct {
		name     string
		method   string
		awayRead bool
		archives func() bool
		want     bool
	}{
		{"away read", "session.items", true, nil, false},
		{"unwatch", "session.unwatch", false, nil, false},
		{"seen", "session.seen", false, nil, false},
		{"echo_status", "session.echo_status", false, nil, false},
		{"archive without runtime", "session.archive", false, nil, false},
		{"archive_guarded without runtime", "session.archive_guarded", false, nil, false},
		{"unarchive without runtime", "session.unarchive", false, nil, false},
		{"archive without cap", "session.archive", false, func() bool { return false }, false},
		{"archive_guarded without cap", "session.archive_guarded", false, func() bool { return false }, false},
		{"unarchive without cap", "session.unarchive", false, func() bool { return false }, false},
		{"archive with cap", "session.archive", false, func() bool { return true }, true},
		{"archive_guarded with cap", "session.archive_guarded", false, func() bool { return true }, true},
		{"unarchive with cap", "session.unarchive", false, func() bool { return true }, true},
		{"archive marked awayRead", "session.archive", true, func() bool { return true }, false},
		{"send drives", "session.send", false, never(t), true},
		{"fork drives", "session.fork", false, never(t), true},
		{"interrupt drives", "session.interrupt", false, never(t), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OpenCallNeedsPresence(tc.method, tc.awayRead, tc.archives); got != tc.want {
				t.Fatalf("OpenCallNeedsPresence(%q, %v) = %v, want %v", tc.method, tc.awayRead, got, tc.want)
			}
		})
	}
}

func TestOpenCallNeedsPresenceProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		method := rapid.SampledFrom([]string{
			"session.archive",
			"session.archive_guarded",
			"session.unarchive",
			"session.unwatch",
			"session.seen",
			"session.echo_status",
			"session.send",
			"session.fork",
			"session.interrupt",
			"session.items",
			rapid.String().Draw(rt, "custom"),
		}).Draw(rt, "method")
		awayRead := rapid.Bool().Draw(rt, "awayRead")
		hasRuntime := rapid.Bool().Draw(rt, "hasRuntime")
		archives := rapid.Bool().Draw(rt, "archives")

		called := false
		var cb func() bool
		if hasRuntime {
			cb = func() bool {
				called = true
				return archives
			}
		}

		got := OpenCallNeedsPresence(method, awayRead, cb)
		nonDriving := awayRead || method == "session.unwatch" || method == "session.seen" || method == "session.echo_status"
		switch {
		case nonDriving:
			if got || called {
				rt.Fatalf("non-driving (%q, awayRead=%v) got=%v called=%v", method, awayRead, got, called)
			}
		case archiveMethod(method):
			want := hasRuntime && archives
			if got != want || called != hasRuntime {
				rt.Fatalf("archive (%q, has=%v, archives=%v) got=%v want=%v called=%v", method, hasRuntime, archives, got, want, called)
			}
		default:
			if !got || called {
				rt.Fatalf("driving (%q) got=%v called=%v", method, got, called)
			}
		}
	})
}
