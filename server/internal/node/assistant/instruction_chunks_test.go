package assistant

import (
	"strings"
	"testing"
)

func TestSplitAssistantInstructionsLosslessAndBounded(t *testing.T) {
	// Short input is a single chunk.
	if got := splitAssistantInstructions("hello"); len(got) != 1 || got[0] != "hello" {
		t.Fatalf("short input = %v", got)
	}
	// A long input round-trips exactly and every chunk is at most the budget
	// (plus the rune-boundary backoff never exceeds the cut).
	var b strings.Builder
	for i := 0; i < AssistantInstructionChunkBytes*3; i++ {
		b.WriteByte('a' + byte(i%26))
		if i%97 == 0 {
			b.WriteByte('\n')
		}
	}
	full := b.String()
	chunks := splitAssistantInstructions(full)
	var joined strings.Builder
	for _, c := range chunks {
		joined.WriteString(c)
	}
	if joined.String() != full {
		t.Fatal("split is not lossless")
	}
	for i, c := range chunks {
		if len(c) > AssistantInstructionChunkBytes+4 {
			t.Fatalf("chunk %d len %d exceeds budget", i, len(c))
		}
	}
}

func TestNativeInstructionPartEnvelope(t *testing.T) {
	body := []byte(assistantInstructionRuleMarker + "rule body")
	got, ok := nativeInstructionPart(body, false)
	if !ok || got != "rule body" {
		t.Fatalf("native part = %q, %v", got, ok)
	}
	ag := []byte(AntigravityInstructionHeader + assistantInstructionRuleMarker + "ag")
	got, ok = nativeInstructionPart(ag, true)
	if !ok || got != "ag" {
		t.Fatalf("antigravity part = %q, %v", got, ok)
	}
	if _, ok := nativeInstructionPart([]byte("unmarked"), false); ok {
		t.Fatal("unmarked content must not parse")
	}
}

func TestJoinInstructionRemainderAndPolicy(t *testing.T) {
	if got := JoinInstructionRemainderAndPolicy("", "p"); got != "p" {
		t.Fatalf("empty remainder = %q", got)
	}
	if got := JoinInstructionRemainderAndPolicy("r\n\n", "p"); got != "r\n\np" {
		t.Fatalf("already separated = %q", got)
	}
	if got := JoinInstructionRemainderAndPolicy("r\n", "p"); got != "r\n\np" {
		t.Fatalf("single newline = %q", got)
	}
	if got := JoinInstructionRemainderAndPolicy("r", "p"); got != "r\n\np" {
		t.Fatalf("no newline = %q", got)
	}
}

func TestIsSyntheticSegmentMsgID(t *testing.T) {
	cases := map[string]bool{
		"segment-once:abc":  true,
		"segment-input:xyz": true,
		"segment-once":      false, // needs the colon payload
		"owner-msg-1":       false,
		"":                  false,
	}
	for id, want := range cases {
		if got := IsSyntheticSegmentMsgID(id); got != want {
			t.Errorf("IsSyntheticSegmentMsgID(%q) = %v want %v", id, got, want)
		}
	}
}

func TestSegmentEpochParam(t *testing.T) {
	if got := SegmentEpochParam(float64(3)); got != 3 {
		t.Errorf("float 3 = %d", got)
	}
	if got := SegmentEpochParam(float64(3.5)); got != 0 {
		t.Errorf("non-integral = %d want 0", got)
	}
	if got := SegmentEpochParam(float64(-1)); got != 0 {
		t.Errorf("negative = %d want 0", got)
	}
	if got := SegmentEpochParam("nope"); got != 0 {
		t.Errorf("string = %d want 0", got)
	}
}
