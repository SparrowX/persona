package httpauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// preferenceBook plays the hub's saved pins and mutes. saves are the saves that went through, in order.
type preferenceBook struct {
	mu           sync.Mutex
	pins, mutes  PreferencePins
	unread, full bool // the mutes cannot be read; the pins cannot be saved
	saves        []string
}

func (b *preferenceBook) deps() PreferenceDeps {
	return PreferenceDeps{
		Writing: new(sync.Mutex),
		ReadPins: func(context.Context) (PreferencePins, bool) {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.pins, true
		},
		ReadMutes: func(context.Context) (PreferencePins, bool) {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.mutes, !b.unread
		},
		SavePins: func(_ context.Context, p PreferencePins) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.full {
				return errors.New("disk full")
			}
			b.pins, b.saves = p, append(b.saves, "pins")
			return nil
		},
		SaveMutes: func(_ context.Context, p PreferencePins) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.mutes, b.saves = p, append(b.saves, "mutes")
			return nil
		},
	}
}

func TestRenamePreferenceSpace(t *testing.T) {
	sessions, allowed := []string{"m/old", "m/s1"}, []string{"m/s2"} // a session may have the very name
	for _, c := range []struct {
		name                       string
		pins, mutes                []string
		wantPins, wantMutes, saves []string
	}{
		{"in its place", []string{"m/x", "m/old", "m/y"}, []string{"m/old"}, []string{"m/x", "m/new", "m/y"}, []string{"m/new"}, []string{"pins", "mutes"}},
		{"only pinned", []string{"m/old"}, []string{"m/x"}, []string{"m/new"}, []string{"m/x"}, []string{"pins"}},
		{"only muted", []string{}, []string{"m/x", "m/old"}, []string{}, []string{"m/x", "m/new"}, []string{"mutes"}},
		{"the new name has its own", []string{"m/new", "m/x", "m/old"}, []string{"m/old", "m/new"}, []string{"m/new", "m/x"}, []string{"m/new"}, []string{"pins", "mutes"}},
		{"doubled before", []string{"m/old", "m/x", "m/old"}, nil, []string{"m/new", "m/x"}, nil, []string{"pins"}},
		{"nothing names it", []string{"m/older", "n/old", "m/o"}, []string{"m/new"}, []string{"m/older", "n/old", "m/o"}, []string{"m/new"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &preferenceBook{pins: PreferencePins{Spaces: c.pins, Sessions: sessions}, mutes: PreferencePins{Spaces: c.mutes, Sessions: sessions, Allowed: allowed}}
			was := append([]string{}, c.pins...)
			d := b.deps()
			for range 2 { // told twice, it is done once
				if err := RenamePreferenceSpace(t.Context(), d, "m/old", "m/new"); err != nil {
					t.Fatal(err)
				}
			}
			want := &preferenceBook{pins: PreferencePins{Spaces: c.wantPins, Sessions: sessions}, mutes: PreferencePins{Spaces: c.wantMutes, Sessions: sessions, Allowed: allowed}}
			if !reflect.DeepEqual(b.pins, want.pins) || !reflect.DeepEqual(b.mutes, want.mutes) || !reflect.DeepEqual(b.saves, c.saves) {
				t.Fatalf("pins %+v, mutes %+v, saved %v", b.pins, b.mutes, b.saves)
			}
			if len(was) != len(c.pins) || len(was) > 0 && !reflect.DeepEqual(was, c.pins) {
				t.Fatalf("the pins somebody may be reading were changed: %v", c.pins)
			}
		})
	}
}

// What could not be read or saved is done by the next call, and what was done stays.
func TestRenamePreferenceSpaceAgainAfterAFailure(t *testing.T) {
	space := func(name string) PreferencePins { return PreferencePins{Spaces: []string{name}} }
	b := &preferenceBook{pins: space("m/old"), mutes: space("m/old"), unread: true}
	d := b.deps()
	if err := RenamePreferenceSpace(t.Context(), d, "m/old", "m/new"); err == nil {
		t.Fatal("unread mutes are no failure")
	}
	b.unread, b.full = false, true
	if err := RenamePreferenceSpace(t.Context(), d, "m/old", "m/new"); err != nil || !reflect.DeepEqual(b.saves, []string{"pins", "mutes"}) {
		t.Fatalf("the second call: %v, saved %v", err, b.saves)
	}
	b.pins = space("m/old")
	if err := RenamePreferenceSpace(t.Context(), d, "m/old", "m/new"); err == nil {
		t.Fatal("pins that were not saved are no failure")
	}
	b.full = false
	if err := RenamePreferenceSpace(t.Context(), d, "m/old", "m/new"); err != nil || b.pins.Spaces[0] != "m/new" || b.mutes.Spaces[0] != "m/new" {
		t.Fatalf("the last call: %v, pins %v, mutes %v", err, b.pins, b.mutes)
	}
}

// An app that saves its pins while a rename is being carried over loses nothing, whichever is first.
func TestRenamePreferenceSpaceBesideAnApp(t *testing.T) {
	b := &preferenceBook{pins: PreferencePins{Spaces: []string{"m/old"}}}
	d := b.deps()
	saving, goOn := make(chan struct{}), make(chan struct{})
	save := d.SavePins
	var held atomic.Bool
	d.SavePins = func(ctx context.Context, p PreferencePins) error {
		if held.CompareAndSwap(false, true) { // the rename's; not a sync.Once, whose second caller would wait as well
			close(saving)
			<-goOn
		}
		return save(ctx, p)
	}
	mux := http.NewServeMux()
	RegisterPreferenceRoutes(mux, d)
	renamed, put := make(chan error, 1), make(chan int, 1)
	go func() { renamed <- RenamePreferenceSpace(context.Background(), d, "m/old", "m/new") }()
	<-saving
	go func() {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/api/v1/pins", strings.NewReader(`{"spaces":["m/new","m/mine"]}`)))
		put <- w.Code
	}()
	select {
	case code := <-put:
		t.Fatalf("the app's pins were saved (%d) while the rename was between its read and its save", code)
	case <-time.After(50 * time.Millisecond):
	}
	close(goOn)
	if err := <-renamed; err != nil {
		t.Fatal(err)
	}
	if code := <-put; code != http.StatusOK || !reflect.DeepEqual(b.pins.Spaces, []string{"m/new", "m/mine"}) {
		t.Fatalf("put %d, pins %v", code, b.pins)
	}
}
