package claude

import (
	"path/filepath"
	"testing"
)

func TestFanoutDirEligibleFilters(t *testing.T) {
	home := t.TempDir()
	def := filepath.Join(home, ".claude")
	allowed := filepath.Join(home, "allowed")
	blocked := filepath.Join(home, "blocked")
	expired := filepath.Join(home, "ephemeral-temp")
	foreign := filepath.Join(home, "foreign-node", "profiles", "claude")

	expand := func(s string) string { return s }
	isForeign := func(p string) bool { return p == foreign }
	foundOnly := map[string]bool{"found": true}

	t.Run("skips expired temporary root", func(t *testing.T) {
		if FanoutDirEligible(false, expired, expired, def, def, home, home, nil, nil, foundOnly, true, true, false, true, isForeign, expand) {
			t.Fatal("expired temporary root must be excluded from fanout")
		}
		// Still live, incomplete scan, explicit, or non-automatic source stays eligible.
		if !FanoutDirEligible(false, expired, expired, def, def, home, home, nil, nil, foundOnly, true, true, true, true, isForeign, expand) {
			t.Fatal("live temporary root must stay eligible")
		}
		if !FanoutDirEligible(false, expired, expired, def, def, home, home, nil, nil, foundOnly, true, true, false, false, isForeign, expand) {
			t.Fatal("incomplete scan must not drop temporary root")
		}
		if !FanoutDirEligible(false, expired, expired, def, def, home, home, nil, []string{expired}, foundOnly, true, true, false, true, isForeign, expand) {
			t.Fatal("explicit temporary root must stay eligible")
		}
		if !FanoutDirEligible(false, expired, expired, def, def, home, home, nil, nil, map[string]bool{"found": true, "session": true}, true, true, false, true, isForeign, expand) {
			t.Fatal("non-automatic source must stay eligible")
		}
	})

	t.Run("skips blocked root but never default root", func(t *testing.T) {
		if FanoutDirEligible(false, blocked, blocked, def, def, home, home, []string{blocked}, nil, foundOnly, true, false, false, true, isForeign, expand) {
			t.Fatal("blocked root must be excluded from fanout")
		}
		if !FanoutDirEligible(false, allowed, allowed, def, def, home, home, []string{blocked}, nil, foundOnly, true, false, false, true, isForeign, expand) {
			t.Fatal("allowed root must remain eligible")
		}
		if !FanoutDirEligible(true, def, def, def, def, home, home, []string{def}, nil, foundOnly, true, false, false, true, isForeign, expand) {
			t.Fatal("default root must never be excluded by blocked patterns")
		}
	})

	t.Run("skips foreign persona profile unless local profile", func(t *testing.T) {
		if FanoutDirEligible(false, foreign, foreign, def, def, home, home, nil, nil, foundOnly, true, false, false, true, isForeign, expand) {
			t.Fatal("foreign persona profile must be excluded from fanout")
		}
		if !FanoutDirEligible(false, foreign, foreign, def, def, home, home, nil, nil, map[string]bool{"profile": true}, true, false, false, true, isForeign, expand) {
			t.Fatal("own local profile must stay eligible")
		}
	})
}
