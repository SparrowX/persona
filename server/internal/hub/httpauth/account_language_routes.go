package httpauth

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Account-wide language routes. The hub root owns the language state, the store setting and the
// assistant regeneration signal; this file owns body validation, the typed request/response records
// and the 503 mapping for a store failure.

// AccountLanguageState is GET/PUT /api/v1/settings/account-language's record: the explicit account
// language and whether it has ever been configured.
type AccountLanguageState = accountLanguageState

type accountLanguageState struct {
	Locale     i18n.Lang `json:"locale"`
	Configured bool      `json:"configured"`
}

type accountLanguageRequest struct {
	Locale i18n.Lang `json:"locale"`
}

// AccountLanguageDeps binds the two account-language routes to the hub root.
type AccountLanguageDeps = accountLanguageDeps

type accountLanguageDeps struct {
	// Read returns the explicit language and whether it is configured.
	Read func(ctx context.Context) (locale i18n.Lang, configured bool, err error)
	// Set persists the language; changed reports whether the stored value moved.
	Set func(ctx context.Context, locale i18n.Lang) (lang i18n.Lang, configured, changed bool, err error)
}

// RegisterAccountLanguageRoutes mounts the two routes on the protected app api mux, at the same
// point in registerAPIRoutes as the old h.accountLanguageRoutes registrar.
func RegisterAccountLanguageRoutes(mux *http.ServeMux, d AccountLanguageDeps) {
	mux.HandleFunc("GET /api/v1/settings/account-language", func(w http.ResponseWriter, r *http.Request) {
		locale, configured, err := d.Read(r.Context())
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		writeJSON(w, AccountLanguageState{Locale: locale, Configured: configured})
	})

	mux.HandleFunc("PUT /api/v1/settings/account-language", func(w http.ResponseWriter, r *http.Request) {
		var in accountLanguageRequest
		if err := decodeJSONBody(w, r, &in, 4<<10); err != nil {
			writeBodyErr(w, err, i18n.Err("http-status.bad_request"))
			return
		}
		if !i18n.Valid(in.Locale) {
			writeErrCode(w, http.StatusBadRequest, "invalid_locale", i18n.Err("hub-locale.invalid_locale"))
			return
		}
		locale, configured, _, err := d.Set(r.Context(), in.Locale)
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		writeJSON(w, AccountLanguageState{Locale: locale, Configured: configured})
	})
}
