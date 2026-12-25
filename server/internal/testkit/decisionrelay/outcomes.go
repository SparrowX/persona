package decisionrelay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Outcome is a case of spec/fixtures/todo-writes.
type Outcome struct {
	Name  string
	Input struct {
		Route  string
		What   string
		Answer json.RawMessage
	}
	Expected struct {
		Status    int
		Code      string
		Delivered string
		Recorded  bool // the answer kept though nothing reached the Agent (#25289)
	}
}

func Outcomes(t *testing.T) []Outcome {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "todo-writes", "outcomes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version int
		Cases   []Outcome
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Version != 1 || len(doc.Cases) == 0 {
		t.Fatalf("spec/fixtures/todo-writes/outcomes.json: version %d, %d cases, %v", doc.Version, len(doc.Cases), err)
	}
	seen := map[string]bool{}
	for _, c := range doc.Cases {
		if c.Name == "" || seen[c.Name] {
			t.Fatalf("case name %q is empty or not unique", c.Name)
		}
		seen[c.Name] = true
	}
	return doc.Cases
}
