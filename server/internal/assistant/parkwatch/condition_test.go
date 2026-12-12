package parkwatch

import (
	"fmt"
	"strings"
	"testing"
)

const incidentAlternation = "succeed|failed|killed|stopped|abort"

func TestValidateNewMatchRejectsAmbiguousAlternation(t *testing.T) {
	for _, match := range []string{
		incidentAlternation,
		"fail(ed|ure)",
	} {
		_, _, _, err := ValidateNewMatch("box", "gh run list", "match", match, nil, "", 0, 60, 30)
		if err == nil {
			t.Errorf("new match %q accepted", match)
			continue
		}
		if !strings.Contains(err.Error(), "literal substring") || !strings.Contains(err.Error(), "not a regex") ||
			!strings.Contains(err.Error(), fmt.Sprintf("%q", match)) || !strings.Contains(err.Error(), "match_any") {
			t.Errorf("match %q error is not actionable: %v", match, err)
		}
	}
}

func TestValidateStoredMatchKeepsLegacyLiteralConditions(t *testing.T) {
	for _, match := range []string{incidentAlternation, "^failed$", `fail\d`} {
		if _, _, _, err := Validate("box", "gh run list", "match", match, nil, "", 0, 60, 30); err != nil {
			t.Errorf("stored match %q rejected: %v", match, err)
		}
	}
	// The node matches bytes.Contains: the old whole value is one literal substring, not five alternatives.
	output := "build failed"
	if strings.Contains(output, incidentAlternation) {
		t.Fatal("whole incident value unexpectedly hit")
	}
	if !strings.Contains(output, "failed") {
		t.Fatal("exact status literal did not hit")
	}
}

func TestValidateNewMatchAcceptsOrdinaryLiteralPunctuation(t *testing.T) {
	for _, match := range []string{"failed", "v1.2.3", "path/to/result.txt", "build #42: failed", "failed, retrying", "ビルド失敗", "[failed]", "^failed$", `fail\d`} {
		if _, _, _, err := ValidateNewMatch("box", "gh run list", "match", match, nil, "", 0, 60, 30); err != nil {
			t.Errorf("ordinary literal %q rejected: %v", match, err)
		}
	}
}

func TestValidateExplicitPatterns(t *testing.T) {
	for _, tc := range []struct {
		trigger   string
		any       []string
		regex     string
		wantError bool
	}{
		{"match_any", []string{"success", "failure"}, "", false},
		{"match_any", nil, "", true},
		{"match_any", []string{""}, "", true},
		{"match_regex", nil, `^(success|failure)$`, false},
		{"match_regex", nil, `[invalid`, true},
		{"match_regex", []string{"success"}, `failure`, true},
		{"changed", []string{"success"}, "", true},
	} {
		_, _, _, err := ValidateNewMatch("box", "gh run list", tc.trigger, "", tc.any, tc.regex, 0, 60, 30)
		if (err != nil) != tc.wantError {
			t.Errorf("%+v: %v", tc, err)
		}
		if tc.regex == `[invalid` && (err == nil || !strings.Contains(err.Error(), tc.regex)) {
			t.Fatalf("invalid regex missing from error: %v", err)
		}
	}
}
