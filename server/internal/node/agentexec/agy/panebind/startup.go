package panebind

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// ErrSetup reports that Antigravity CLI remained on its first-run setup screen past the grace window.
var ErrSetup = errors.New("Antigravity CLI is waiting for first-run setup. Run agy in a terminal on this computer to finish setup.")

// ErrEligibility reports that Antigravity CLI failed its eligibility check while clearing an overlay.
var ErrEligibility = errors.New("Antigravity eligibility check failed")

// noticeDismiss is the line under a notice agy draws above its input box on start, which holds the keyboard.
const noticeDismiss = "esc to dismiss"

// StartNotice reports whether screen text shows an agy start notice waiting for Esc.
func StartNotice(text string) bool {
	return strings.Contains(strings.ToLower(text), noticeDismiss)
}

// Default startup polling and welcome-grace durations for Antigravity CLI pane launches.
const (
	DefaultTrustWait    = 15 * time.Second
	DefaultInitWait     = 8 * time.Second
	DefaultTrustPoll    = 300 * time.Millisecond
	DefaultWelcomeGrace = 5 * time.Second
)

// WelcomeGraceFor returns the welcome-screen grace bounded by trustWait so shortened test waits stay proportional
// while production DefaultTrustWait (15s) keeps DefaultWelcomeGrace (5s).
func WelcomeGraceFor(trustWait time.Duration) time.Duration {
	if trustWait <= 0 {
		return DefaultWelcomeGrace
	}
	return min(DefaultWelcomeGrace, trustWait/3)
}

// WelcomeWatch tracks a transient first-run welcome screen across startup polls. The zero value is ready to use.
type WelcomeWatch struct {
	since     time.Time
	confirmed bool
	grace     time.Duration
}

// NewWelcomeWatchWithGrace returns a WelcomeWatch with an explicit welcome-screen grace overriding TrustPorts.WelcomeGrace.
func NewWelcomeWatchWithGrace(grace time.Duration) *WelcomeWatch {
	return &WelcomeWatch{grace: grace}
}

// TrustPorts supplies the narrow pane/host boundaries needed by agy startup, trust-dialog, and overlay loops.
type TrustPorts = trustPorts

type trustPorts struct {
	Agent          string
	TrustWait      time.Duration
	InitWait       time.Duration
	TrustPoll      time.Duration
	WelcomeGrace   time.Duration
	ReadPane       func(ctx context.Context, pane string) (string, error)
	SendKeys       func(ctx context.Context, pane string, keys ...string) error
	PaneStatus     func(ctx context.Context, pane string) (agent, status string, ok bool)
	CheckExit      func(ctx context.Context, pane, text string) error
	StartupError   func(text string) string
	EligibilityErr func(ctx context.Context) error
}

// TrustFolder answers agy's trust dialog in pane, if one shows, before the start types its first message. It returns
// once the input box is drawn with no dialog and herdr no longer reports status unknown, bounded by p.InitWait and
// p.TrustWait. A start notice over the box gets one Esc first.
func TrustFolder(ctx context.Context, pane string, welcome *WelcomeWatch, p TrustPorts) error {
	deadline := time.Now().Add(p.TrustWait)
	var initDeadline time.Time
	answered := "" // the dialog screen last answered: the same screen is not answered twice
	dismissed := false
	for {
		text, err := p.ReadPane(ctx, pane)
		if err == nil {
			if err := CheckStartup(ctx, pane, text, welcome, p); err != nil {
				return err
			}
			if keys := trustKeys(text); keys != nil {
				initDeadline = time.Time{}
				if text != answered {
					if err := p.SendKeys(ctx, pane, keys...); err != nil {
						return err
					}
					log.Printf("agy start in pane %s: trusted the folder the start chose (#11424)", pane)
					answered = text
				}
			} else if !screen.Choosing(text) && InputReady(text) {
				// A notice agy shows over its input box on start ("Auto is now the default agent mode … esc to
				// dismiss", 1.5.13+) swallows typed input until it is dismissed (#11437): Esc once, then the box.
				if !dismissed && StartNotice(text) {
					if err := p.SendKeys(ctx, pane, "escape"); err != nil {
						return err
					}
					log.Printf("agy start in pane %s: dismissed agy's start notice before the first message (#11437)", pane)
					dismissed = true
				} else {
					agent, status, ok := "", "", false
					if p.PaneStatus != nil {
						agent, status, ok = p.PaneStatus(ctx, pane)
					}
					if !ok || agent != p.Agent || status != proto.StatusUnknown {
						return nil
					}
					if initDeadline.IsZero() {
						initDeadline = time.Now().Add(p.InitWait)
					}
					if !time.Now().Before(initDeadline) {
						return nil
					}
				}
			}
		}
		if time.Now().After(deadline) {
			if welcome != nil && (welcome.confirmed || !welcome.since.IsZero()) && (err != nil || !InputReady(text) || screen.Choosing(text)) {
				return ErrSetup
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(p.TrustPoll):
		}
	}
}

// CheckStartup inspects one agy startup screen for eligibility failures, CLI errors, first-run welcome prompts, or exit.
func CheckStartup(ctx context.Context, pane, text string, welcome *WelcomeWatch, p TrustPorts) error {
	if EligibilityFailed(text) {
		if p.EligibilityErr != nil {
			return p.EligibilityErr(ctx)
		}
		return ErrEligibility
	}
	if p.StartupError != nil {
		if reason := p.StartupError(text); reason != "" {
			return errors.New(reason)
		}
	}
	ready := InputReady(text) && !screen.Choosing(text)
	palette := strings.Contains(text, "Welcome to Antigravity CLI") && strings.Contains(text, "Choose your color scheme")
	signedOut := strings.Contains(text, "Welcome to the Antigravity CLI. You are currently not signed in.")
	grace := p.WelcomeGrace
	if welcome != nil && welcome.grace > 0 {
		grace = welcome.grace
	}
	if ready || (!palette && !signedOut) {
		welcome.since = time.Time{}
	} else if welcome.since.IsZero() {
		welcome.since = time.Now()
	} else if time.Since(welcome.since) >= grace {
		if welcome.confirmed {
			return ErrSetup
		}
		if !palette || !colorPicker(text) {
			// A sign-in in progress or an incomplete paint can take longer than the initial grace.
			if time.Since(welcome.since) >= p.TrustWait {
				return ErrSetup
			}
			if p.CheckExit != nil {
				return p.CheckExit(ctx, pane, text)
			}
			return nil
		}
		// Auth can replace a transient welcome page between polls. Recheck the actual choice before pressing a key.
		current, err := p.ReadPane(ctx, pane)
		welcome.since = time.Time{}
		if err != nil || !strings.Contains(current, "Welcome to Antigravity CLI") || !colorPicker(current) {
			return nil
		}
		welcome.confirmed = true
		return p.SendKeys(ctx, pane, "enter")
	}
	if p.CheckExit != nil {
		return p.CheckExit(ctx, pane, text)
	}
	return nil
}

// ClearOverlay clears a late-arriving trust dialog or start notice before retrying a dropped first message (#11345).
func ClearOverlay(ctx context.Context, pane, text string, p TrustPorts) error {
	if keys := trustKeys(text); keys != nil {
		if err := p.SendKeys(ctx, pane, keys...); err != nil {
			return err
		}
		log.Printf("agy retry in pane %s: trusted the folder before retrying the first message (#11345)", pane)
		return waitOverlayGone(ctx, pane, true, p)
	}
	if StartNotice(text) {
		if err := p.SendKeys(ctx, pane, "escape"); err != nil {
			return err
		}
		log.Printf("agy retry in pane %s: dismissed late start notice before retrying the first message (#11345)", pane)
		return waitOverlayGone(ctx, pane, false, p)
	}
	return nil
}

// waitOverlayGone polls pane until a trust dialog or start notice clears or p.TrustWait expires.
func waitOverlayGone(ctx context.Context, pane string, waitReady bool, p TrustPorts) error {
	deadline := time.Now().Add(p.TrustWait)
	for {
		if time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(p.TrustPoll):
		}
		text, err := p.ReadPane(ctx, pane)
		if err != nil {
			continue
		}
		if EligibilityFailed(text) {
			return ErrEligibility
		}
		if trustKeys(text) != nil || StartNotice(text) {
			continue
		}
		if !waitReady || (!screen.Choosing(text) && InputReady(text)) {
			return nil
		}
	}
}

// trustKeys are the keys that answer agy's trust dialog by trusting the folder, nil when the screen does not show it.
// The dialog is known by its question ("Do you trust the contents of this project?") and the option by what it says
// ("Yes, I trust this folder"), not by its place.
func trustKeys(text string) []string {
	if !strings.Contains(strings.ToLower(text), "do you trust") {
		return nil
	}
	d := screen.ParseDialog(text)
	if d == nil {
		return nil
	}
	for _, o := range d.Options {
		if l := strings.ToLower(o.Label); (strings.HasPrefix(l, "yes") || strings.HasPrefix(l, "trust")) && len(o.Keys) > 0 {
			return o.Keys
		}
	}
	return nil
}

// colorPicker recognizes the only setup screen where the node may press Enter.
func colorPicker(text string) bool {
	inPicker, selected, choices := false, false, 0
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for index, line := range lines {
		line = strings.TrimSpace(line)
		if !inPicker {
			inPicker = strings.TrimSuffix(line, ":") == "Choose your color scheme"
			continue
		}
		footer := strings.ToLower(line)
		if strings.Contains(footer, "↑/↓ navigate") && (strings.Contains(footer, "enter confirm") ||
			strings.Contains(footer, "enter select") || strings.Contains(footer, "enter save")) {
			return index == len(lines)-1 && selected && choices >= 2
		}
		// Wide terminals show a code sample next to the list. Only the left column is selectable.
		if edge := strings.IndexAny(line, "╭│╰"); edge >= 0 {
			line = strings.TrimSpace(line[:edge])
		}
		if line == "" || (line == "Color Scheme" && choices == 0) {
			continue
		}
		cursor := strings.HasPrefix(line, "> ") || strings.HasPrefix(line, "❯ ")
		label := strings.TrimSpace(strings.TrimLeft(line, ">❯"))
		label = strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(label), " (current)"), " (default)")
		switch label {
		case "terminal", "system", "light", "dark", "solarized light", "solarized dark",
			"colorblind-friendly light", "colorblind-friendly dark", "tokyo night":
			choices++
		default:
			return false
		}
		if cursor && selected {
			return false
		}
		selected = selected || cursor
	}
	return false
}

// EligibilityFailed matches the CLI's two-line warning, not a mention of the error
// in the user's prompt. A previous launch can still be visible in a reused pane.
// Never forward the diagnostic itself: its detail can include account information.
func EligibilityFailed(text string) bool {
	if !strings.Contains(text, "Eligibility check failed:") {
		return false
	}
	header, failed, rule := false, false, false
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if header && strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(line, "⎿")), "Eligibility check failed:") {
			failed = true
		} else if strings.Contains(line, "agent-start-") || strings.Contains(line, "Antigravity CLI") || (!rule && strings.HasPrefix(line, "> ")) {
			failed = false
		}
		// Wrapped user text is indented. The CLI paints the warning at
		// the left edge and may include placeholder text in the input box.
		header = strings.HasPrefix(raw, "⚠") && (line == "⚠ Eligibility Check" || line == "⚠️ Eligibility Check")
		rule = strings.HasPrefix(line, "────────") && strings.Trim(line, "─") == ""
	}
	return failed
}

// readyHint is the default footer under agy's input box.
const readyHint = "? for shortcuts"

// InputReady recognizes the default footer or the input box agy draws above a custom status line.
func InputReady(text string) bool {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	last := len(lines) - 1
	if strings.HasPrefix(strings.TrimSpace(lines[last]), readyHint) {
		return true
	}
	// Look for the closing rule at the bottom of the frame or just above the status line. The two rules
	// span the same width, with a single prompt row between them.
	for bottom := last; bottom >= 2 && bottom >= last-1; bottom-- {
		rule := strings.TrimSpace(lines[bottom])
		if len(rule) < len("────────") || strings.Trim(rule, "─") != "" || strings.TrimSpace(lines[bottom-2]) != rule {
			continue
		}
		prompt := strings.TrimSpace(lines[bottom-1])
		if prompt == ">" || strings.HasPrefix(prompt, "> ") {
			return true
		}
	}
	return false
}
