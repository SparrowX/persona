package acceptgap

import "testing"

func TestAcceptanceGapTextCorrespondenceIsConservative(t *testing.T) {
	for _, tc := range []struct {
		name, a, b string
		want       bool
	}{
		{"normalized exact", "Production  validation", "production validation", true},
		{"added closeout word", "Production validation", "Production sign-off and validation", true},
		{"same topic with extra action", "Production validation", "Complete production validation on a real release", true},
		{"one long shared word", "production", "production sign-off", false},
		{"unrelated prose", "Documentation polish", "Production sign-off and validation", false},
		{"generic shared words", "remaining work", "missing validation pending", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Correspond(tc.a, tc.b); got != tc.want {
				t.Fatalf("correspond(%q, %q)=%v want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}
