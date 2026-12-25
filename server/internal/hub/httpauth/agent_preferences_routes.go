package httpauth

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The mutes and pins routes. The hub root owns the setting persistence, the in-memory cache, the
// manager change signal and the preference event broadcast; this file owns the routes, request
// decoding, nil-slice normalization, response records and error mapping.

// PreferencePins is the wire record of GET/PUT /api/v1/pins and GET/PUT /api/v1/mutes: the spaces
// and agents the user keeps at the top of Develop (same shape for mutes; Allowed is mutes-only).
type PreferencePins = preferencePins

type preferencePins struct {
	Spaces   []string `json:"spaces"`
	Sessions []string `json:"sessions"`
	// Allowed (mutes only): agents that keep their notifications although their space is muted.
	Allowed []string `json:"allowed,omitempty"`
}

// PreferenceDeps binds the mutes and pins routes to the hub root.
type PreferenceDeps = preferenceDeps

type preferenceDeps struct {
	// Writing is held over a save, and from the read to the save by what changes only a part: neither undoes the other.
	Writing sync.Locker
	// ReadMutes returns the cached or stored mutes and whether they could be read.
	ReadMutes func(ctx context.Context) (PreferencePins, bool)
	// SaveMutes persists the normalized mutes, updates the cache, signals the manager and broadcasts.
	SaveMutes func(ctx context.Context, p PreferencePins) error
	// ReadPins returns the cached or stored pins and whether they could be read.
	ReadPins func(ctx context.Context) (PreferencePins, bool)
	// SavePins persists the normalized pins, updates the cache, signals the manager and broadcasts.
	SavePins func(ctx context.Context, p PreferencePins) error
}

// RegisterPreferenceRoutes mounts the four /api/v1/mutes and /api/v1/pins routes on the protected
// app api mux, at the same point in registerAPIRoutes as the old h.pinRoutes registrar.
func RegisterPreferenceRoutes(mux *http.ServeMux, d PreferenceDeps) {
	mux.HandleFunc("GET /api/v1/mutes", func(w http.ResponseWriter, r *http.Request) {
		p, ok := d.ReadMutes(r.Context())
		if !ok {
			writeErr(w, http.StatusInternalServerError, i18n.Err("http-status.internal"))
			return
		}
		writeJSON(w, p)
	})
	mux.HandleFunc("PUT /api/v1/mutes", func(w http.ResponseWriter, r *http.Request) {
		var p PreferencePins
		if err := decodeJSONBody(w, r, &p, 1<<20); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		normalizePreference(&p)
		if err := d.write(r.Context(), d.SaveMutes, p); err != nil {
			writePreferenceSaveErr(w, err)
			return
		}
		writeJSON(w, p)
	})
	mux.HandleFunc("GET /api/v1/pins", func(w http.ResponseWriter, r *http.Request) {
		p, ok := d.ReadPins(r.Context())
		if !ok {
			writeErr(w, http.StatusInternalServerError, i18n.Err("http-status.internal"))
			return
		}
		writeJSON(w, p)
	})
	mux.HandleFunc("PUT /api/v1/pins", func(w http.ResponseWriter, r *http.Request) {
		var p PreferencePins
		if err := decodeJSONBody(w, r, &p, 1<<20); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		normalizePreference(&p)
		if err := d.write(r.Context(), d.SavePins, p); err != nil {
			writePreferenceSaveErr(w, err)
			return
		}
		writeJSON(w, p)
	})
}

func (d preferenceDeps) write(ctx context.Context, save func(context.Context, PreferencePins) error, p PreferencePins) error {
	d.Writing.Lock()
	defer d.Writing.Unlock()
	return save(ctx, p)
}

var errPreferenceUnread = errors.New("the pins or mutes could not be read")

// RenamePreferenceSpace has the pins and the mutes that name a space by the key from ("machine/space name") name it by
// to, in the same place. A space that is pinned or muted under to already stays so, once. The sessions turned back on
// inside a muted space (Allowed) are named by their own ids and stay. Only what changes is saved. After an error, which
// says that one of the two could not be read or saved, it can be called again: what went over stays there.
func RenamePreferenceSpace(ctx context.Context, d PreferenceDeps, from, to string) error {
	d.Writing.Lock()
	defer d.Writing.Unlock()
	move := func(read func(context.Context) (PreferencePins, bool), save func(context.Context, PreferencePins) error) error {
		p, ok := read(ctx)
		if !ok {
			return errPreferenceUnread
		}
		at := slices.Index(p.Spaces, from)
		if at < 0 {
			return nil
		}
		spaces := slices.Clone(p.Spaces) // the ones read are the hub's own
		if !slices.Contains(spaces, to) {
			spaces[at] = to
		}
		p.Spaces = slices.DeleteFunc(spaces, func(key string) bool { return key == from })
		return save(ctx, p)
	}
	return errors.Join(move(d.ReadPins, d.SavePins), move(d.ReadMutes, d.SaveMutes))
}

// normalizePreference makes omitted spaces/sessions explicit empty arrays, exactly as the old
// PUT handlers did before persisting and answering.
func normalizePreference(p *PreferencePins) {
	if p.Spaces == nil {
		p.Spaces = []string{}
	}
	if p.Sessions == nil {
		p.Sessions = []string{}
	}
}

// writePreferenceSaveErr maps a missing database to 503 and every other persistence failure to 500,
// matching the old handlers.
func writePreferenceSaveErr(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNoDatabase) {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	writeErr(w, http.StatusInternalServerError, err)
}
