package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

type accountLanguageState struct {
	Locale     i18n.Lang `json:"locale"`
	Configured bool      `json:"configured"`
}

// accountLanguage reads the explicit account-wide language without changing it. configured false means user_locale
// has never been stored: locale is then the hub.json install language (or zh-Hans) the first full client may seed.
func (h *Hub) accountLanguage(ctx context.Context) (accountLanguageState, error) {
	g := &h.langs
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.userLoaded && !h.loadUserLangLocked(ctx) {
		return accountLanguageState{}, errors.New("could not read the account language")
	}
	return accountLanguageState{Locale: h.userLang(), Configured: g.userSet}, nil
}

// setAccountLanguage is the only writer after a first-device seed. It holds the same lock as the hello writer while
// persisting, so a queued client_hello batch cannot overwrite the explicit choice. changed false means the stored
// value already was locale.
func (h *Hub) setAccountLanguage(ctx context.Context, locale i18n.Lang) (state accountLanguageState, changed bool, err error) {
	if !i18n.Valid(locale) {
		return accountLanguageState{}, false, fmt.Errorf("unsupported locale %q", locale)
	}
	g := &h.langs
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.userLoaded && !h.loadUserLangLocked(ctx) {
		return accountLanguageState{}, false, errors.New("could not read the account language")
	}
	current, haveCurrent := h.userLocale.Load().(i18n.Lang)
	if g.userSet && haveCurrent && current == locale {
		return accountLanguageState{Locale: current, Configured: true}, false, nil
	}
	if h.store == nil {
		return accountLanguageState{}, false, errors.New("account language settings need a database")
	}
	if err := h.store.PutSetting(ctx, userLocaleSetting, string(locale)); err != nil {
		return accountLanguageState{}, false, err
	}
	h.userLocale.Store(locale)
	g.userSet = true
	return accountLanguageState{Locale: locale, Configured: true}, true, nil
}

// accountLanguageRoutes mounts the two account-language routes in httpauth at the same point in
// registerAPIRoutes as before. The root keeps the locked language state, the store write, the
// timeout and the assistant regeneration signal.
func (h *Hub) accountLanguageRoutes(api *http.ServeMux) {
	httpauth.RegisterAccountLanguageRoutes(api, h.accountLanguageDeps())
}

func (h *Hub) accountLanguageDeps() httpauth.AccountLanguageDeps {
	return httpauth.AccountLanguageDeps{
		Read: h.readAccountLanguage,
		Set:  h.setAccountLanguageForHTTP,
	}
}

func (h *Hub) readAccountLanguage(ctx context.Context) (i18n.Lang, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, helloStoreTimeout)
	defer cancel()
	state, err := h.accountLanguage(ctx)
	if err != nil {
		h.logf("load %s: %v", userLocaleSetting, err)
		return "", false, err
	}
	return state.Locale, state.Configured, nil
}

func (h *Hub) setAccountLanguageForHTTP(ctx context.Context, locale i18n.Lang) (i18n.Lang, bool, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, helloStoreTimeout)
	defer cancel()
	state, changed, err := h.setAccountLanguage(ctx, locale)
	if err != nil {
		h.logf("set %s: %v", userLocaleSetting, err)
		return "", false, false, err
	}
	if changed {
		h.assistantUpdated() // regenerate instructions and notify managers in the new language
	}
	return state.Locale, state.Configured, changed, nil
}
