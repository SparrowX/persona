package updateprogram

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/changelogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
)

const changelogModelChanges = 80

// ChangelogSetting is one reviewed Settings row the What's New summary and its TryIt actions share.
type ChangelogSetting = changelogSetting

type changelogSetting struct {
	Key          string
	Description  string
	SettingsPath string
	Action       changelogwire.Action
	LocalToggle  bool
	Popup        bool
}

// ChangelogDeps binds the What's New routes to the hub's deployed history, preference store and summary call. The
// root owns the store and the manager bus call; this package owns registration, decoding, response assembly and
// HTTP error mapping.
type ChangelogDeps = changelogDeps

type changelogDeps struct {
	FullOwner     func(*http.Request) bool
	RequestLang   func(*http.Request) i18n.Lang
	AutoPopup     func(context.Context) (bool, error)
	Head          func() string
	DataDir       func() string
	History       func() *update.DeploymentFiles
	Summary       func(path string, count int, start bool, generate func(context.Context) (assistantwire.ChangelogSummaryDraft, error)) (assistantwire.ChangelogSummaryDraft, bool)
	Summarize     func(context.Context, assistantwire.ChangelogSummaryInput) (assistantwire.ChangelogSummaryDraft, error)
	Settings      []ChangelogSetting
	ReadToggle    func(context.Context, string) (enabled bool, known bool)
	SaveAutoPopup func(context.Context, bool) error
}

// changelogSettingsBody is PUT /api/v1/hub/changelog/settings's request. A nil pointer means the field was omitted.
type changelogSettingsBody struct {
	AutoPopupEnabled *bool `json:"auto_popup_enabled"`
}

// RegisterChangelogRoutes mounts the What's New API on the protected app api mux.
func RegisterChangelogRoutes(api *http.ServeMux, deps ChangelogDeps) {
	api.HandleFunc("GET /api/v1/hub/changelog", func(w http.ResponseWriter, r *http.Request) {
		getChangelog(w, r, deps)
	})
	api.HandleFunc("GET /api/v1/hub/changelog/settings", func(w http.ResponseWriter, r *http.Request) {
		changelogSettings(w, r, deps)
	})
	api.HandleFunc("PUT /api/v1/hub/changelog/settings", func(w http.ResponseWriter, r *http.Request) {
		changelogSettings(w, r, deps)
	})
}

func changelogAllowed(w http.ResponseWriter, r *http.Request, deps ChangelogDeps) bool {
	w.Header().Set("Cache-Control", "no-store")
	if deps.FullOwner(r) {
		return true
	}
	apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
	return false
}

func getChangelog(w http.ResponseWriter, r *http.Request, deps ChangelogDeps) {
	if !changelogAllowed(w, r, deps) {
		return
	}
	q := r.URL.Query()
	ctx, cancel := context.WithTimeout(r.Context(), 250*time.Millisecond)
	defer cancel()
	auto, err := deps.AutoPopup(ctx)
	var popup changelogwire.SettingState
	if err == nil {
		popup = changelogwire.SettingStateFor(auto)
	}
	locale := i18n.Resolve(q.Get("lang")).Or(deps.RequestLang(r))
	out := changelogwire.Response{
		HeadSHA: deps.Head(), Locale: string(locale),
		AutoPopupEnabled: auto, SummaryStatus: changelogwire.Empty, Truncated: true,
		Highlights: []changelogwire.Highlight{}, Changes: []changelogwire.Change{},
	}
	if history := deps.History().For(out.HeadSHA, update.DeployedCommitPaths(deps.DataDir())); history != nil {
		out.HeadSHA = history.Head()
		out.SinceSHA, out.Changes, out.Truncated = history.ChangesSince(q.Get("since"))
	}
	if len(out.Changes) > 0 {
		out.HasUserFacingChanges, out.SummaryStatus = true, changelogwire.Fallback
		path := update.ChangelogSummaryPath(deps.DataDir(), out.SinceSHA, out.HeadSHA, locale)
		count := min(len(out.Changes), changelogModelChanges)
		changes := out.Changes[:count]
		var draft assistantwire.ChangelogSummaryDraft
		draft, out.SummaryPending = deps.Summary(path, count, r.Method == http.MethodGet,
			func(ctx context.Context) (assistantwire.ChangelogSummaryDraft, error) {
				input := assistantwire.ChangelogSummaryInput{Locale: string(locale), Settings: changelogCatalog(ctx, deps)}
				for _, c := range changes {
					title := []rune(c.Title)
					input.Changes = append(input.Changes, assistantwire.ChangelogSummaryChange{
						Kind: c.Kind, Title: string(title[:min(len(title), 240)]), PRNumber: c.PRNumber,
					})
				}
				return deps.Summarize(ctx, input)
			})
		if len(draft.Highlights) > 0 {
			out.SummaryStatus = changelogwire.Cached
			out.Highlights = changelogHighlights(ctx, draft, out.Changes, popup, deps)
		}
	}
	apierr.WriteJSON(w, out)
}

func changelogCatalog(ctx context.Context, deps ChangelogDeps) []assistantwire.ChangelogSummarySetting {
	items := make([]assistantwire.ChangelogSummarySetting, 0, len(deps.Settings))
	for _, setting := range deps.Settings {
		item := assistantwire.ChangelogSummarySetting{
			Key: setting.Key, Description: setting.Description, SettingsPath: setting.SettingsPath,
		}
		if setting.LocalToggle {
			if enabled, known := deps.ReadToggle(ctx, setting.Key); known {
				item.Enabled = changelogwire.SettingStateFor(enabled)
			}
		}
		items = append(items, item)
	}
	return items
}

func changelogHighlights(ctx context.Context, draft assistantwire.ChangelogSummaryDraft, changes []changelogwire.Change, popup changelogwire.SettingState, deps ChangelogDeps) []changelogwire.Highlight {
	prs := make(map[int]string)
	for _, c := range changes {
		if c.PRNumber > 0 {
			prs[c.PRNumber] = c.PRURL
		}
	}
	out := make([]changelogwire.Highlight, 0, len(draft.Highlights))
	actions := make(map[string]*changelogwire.TryIt)
	for _, candidate := range draft.Highlights {
		action, checked := actions[candidate.SettingKey]
		if !checked {
			action = changelogSettingAction(ctx, candidate.SettingKey, popup, deps)
			actions[candidate.SettingKey] = action
		}
		highlight := changelogwire.Highlight{
			Title: strings.TrimSpace(candidate.Title), Description: strings.TrimSpace(candidate.Description),
			TryIt: action,
		}
		if pr := prs[candidate.PRNumber]; pr != "" {
			highlight.PRNumber, highlight.PRURL = candidate.PRNumber, pr
		}
		out = append(out, highlight)
	}
	return out
}

func changelogSettingAction(ctx context.Context, key string, popup changelogwire.SettingState, deps ChangelogDeps) *changelogwire.TryIt {
	for _, setting := range deps.Settings {
		if setting.Key != key {
			continue
		}
		out := &changelogwire.TryIt{Action: setting.Action, SettingKey: setting.Key, SettingsPath: setting.SettingsPath}
		switch setting.Action {
		case changelogwire.OpenSettings:
			return out
		case changelogwire.Toggle:
			if setting.Popup {
				if popup == changelogwire.SettingStateUnset {
					return nil
				}
				out.Enabled = popup
				return out
			}
			if setting.LocalToggle {
				if enabled, known := deps.ReadToggle(ctx, key); known {
					out.Enabled = changelogwire.SettingStateFor(enabled)
					return out
				}
			}
		}
		return nil
	}
	return nil
}

func changelogSettings(w http.ResponseWriter, r *http.Request, deps ChangelogDeps) {
	if !changelogAllowed(w, r, deps) {
		return
	}
	if r.Method != http.MethodPut {
		enabled, err := deps.AutoPopup(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		apierr.WriteJSON(w, changelogwire.Preference{AutoPopupEnabled: enabled})
		return
	}
	var body changelogSettingsBody
	if err := decodeJSONBody(w, r, &body, 4<<10); err != nil || body.AutoPopupEnabled == nil {
		writeBodyErr(w, err, i18n.Err("http-status.bad_request"))
		return
	}
	if err := deps.SaveAutoPopup(r.Context(), *body.AutoPopupEnabled); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	apierr.WriteJSON(w, changelogwire.Preference{AutoPopupEnabled: *body.AutoPopupEnabled})
}
