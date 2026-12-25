package sessionexec

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// Run tries again until it is done. Being asked meanwhile adds no second one, and is not forgotten when the try under way is done.
func TestAgainRunsUntilDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var a Again
		begun, tries := time.Now(), []time.Duration(nil)
		asked := false
		var try func() bool
		try = func() bool {
			tries = append(tries, time.Since(begun))
			if len(tries) == 6 && !asked {
				asked = true
				a.Run(t.Context(), "k", try)
			}
			return len(tries) >= 6
		}
		a.Run(t.Context(), "k", try)
		a.Run(t.Context(), "k", try)
		time.Sleep(time.Hour) // sleep-ok: advances only the synctest virtual clock
		synctest.Wait()
		want := []time.Duration{5, 15, 35, 65, 95, 125, 155}
		if len(tries) != len(want) {
			t.Fatalf("tried at %v", tries)
		}
		for i, at := range want {
			if tries[i] != at*time.Second {
				t.Fatalf("tried at %v", tries)
			}
		}
		if len(a.keys) != 0 {
			t.Fatalf("left %v", a.keys)
		}
	})
}

// It ends with its connection, and the next connection's is its own, also while the old one has not noticed yet.
func TestAgainEndsWithTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var a Again
		old, end := context.WithCancel(t.Context())
		next, stop := context.WithCancel(t.Context())
		olds, nexts := 0, 0
		a.Run(old, "k", func() bool { olds++; return false })
		end()
		a.Run(next, "k", func() bool { nexts++; return nexts == 2 })
		time.Sleep(time.Minute) // sleep-ok: advances only the synctest virtual clock
		synctest.Wait()
		if olds != 0 || nexts != 2 {
			t.Fatalf("tried %d and %d times", olds, nexts)
		}
		stop()
		a.Run(next, "k", func() bool { t.Error("on a connection that ended"); return true })
		a.Run(nil, "k", func() bool { t.Error("without a connection"); return true })
		time.Sleep(time.Minute) // sleep-ok: advances only the synctest virtual clock
		synctest.Wait()
	})
}

// Each connection has to be told anew that its manager stores rewinds. A node that was never connected has nobody to ask.
func TestKeepsRewindsIsTheConnectionsOwn(t *testing.T) {
	var d Directory
	if d.LosesRewinds() {
		t.Fatal("before any connection")
	}
	for range 2 {
		b := d.Connect(t.Context())
		if !d.LosesRewinds() || d.NoteKeepsRewinds(false) || !d.LosesRewinds() {
			t.Fatal("a manager that does not say so")
		}
		if !d.NoteKeepsRewinds(true) || d.LosesRewinds() || d.NoteKeepsRewinds(true) {
			t.Fatal("a manager that says so")
		}
		b.Release()
	}
}
