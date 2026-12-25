package assistantwire_test

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskContractSamplesRoundTrip(t *testing.T) {
	raw, err := os.ReadFile("../../../spec/fixtures/task-contracts/wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name     string `json:"name"`
			Schema   string `json:"schema"`
			Expected struct {
				Definition string          `json:"definition"`
				Value      json.RawMessage `json:"value"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	pipelines := pipelineSamples()
	for _, sample := range fixture.Cases {
		projected, present := pipelines[sample.Name]
		delete(pipelines, sample.Name)
		t.Run(sample.Name, func(t *testing.T) {
			makeValue := assistantwire.TaskContractDefinitions[sample.Schema][sample.Expected.Definition]
			if makeValue == nil {
				t.Fatalf("unknown definition %s in %s", sample.Expected.Definition, sample.Schema)
			}
			wire := makeValue()
			decoder := json.NewDecoder(bytes.NewReader(sample.Expected.Value))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(wire); err != nil {
				t.Fatal(err)
			}
			out, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			var want, got any
			if err := json.Unmarshal(sample.Expected.Value, &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("round trip changed the value\ngot  %s\nwant %s", out, sample.Expected.Value)
			}
			if present {
				actual, err := json.Marshal(projected)
				if err != nil {
					t.Fatal(err)
				}
				var summary any
				if json.Unmarshal(actual, &summary) != nil || !reflect.DeepEqual(summary, want) {
					t.Fatalf("production summary differs from the wire sample\ngot  %s\nwant %s", actual, sample.Expected.Value)
				}
			}
		})
	}
	if len(pipelines) != 0 {
		t.Fatalf("missing pipeline contract examples: %v", pipelines)
	}
}

func pipelineSamples() map[string]*assistantwire.RolePipelineSummary {
	now := time.Date(2026, 1, 12, 8, 0, 0, 0, time.UTC)
	doc := &assistantwire.RolePipeline{
		TodoID: "task-1", Revision: 4, UpdatedAt: now, MaxReworkRounds: 2,
		State: assistantwire.RolePipelineNeedsUser,
		Stages: []assistantwire.RolePipelineStage{
			{ID: "implement", Kind: assistantwire.RoleStageImplement, Role: "@dev"},
			{ID: "review", Kind: assistantwire.RoleStageReview, Role: "@review"},
		},
		Attempts: []assistantwire.RolePipelineAttempt{{
			Kind: assistantwire.RoleReceiptBlocked, Summary: "the stage cannot run /usr/local/bin/check", At: now,
		}},
	}
	facts := rolepipeline.TaskFacts{Lang: "en", SupervisorSession: "supervisor"}
	blocked := rolepipeline.SummaryWithFacts(doc, nil, now, facts)
	doc.State, doc.Attempts = assistantwire.RolePipelineRunning, nil
	doc.StageSessions = []assistantwire.RolePipelineStageSession{{MachineID: "box-1", SessionID: "sess-1", At: now}}
	doc.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{
		MachineID: "box-1", SessionID: "sess-1", Round: 1, Count: 1, Max: 2, Attempts: 1,
		SentAt: now, NextAt: now.Add(2 * time.Minute),
	}
	sessions := []proto.Session{{MachineID: "box-1", SessionID: "sess-1", State: proto.StateIdle}}
	return map[string]*assistantwire.RolePipelineSummary{
		"collaboration pipeline blocked":         blocked,
		"collaboration pipeline receipt_missing": rolepipeline.SummaryWithFacts(doc, sessions, now, facts),
	}
}

func TestTaskContractEnumsPreserveUnknownValues(t *testing.T) {
	const future = `"new_value"`
	for _, value := range []interface{ Valid() bool }{new(assistantwire.CoreTaskPhase), new(assistantwire.TaskWaitKind), new(assistantwire.TaskExternalRunStatus)} {
		if err := json.Unmarshal([]byte(future), value); err != nil {
			t.Fatalf("decode %T: %v", value, err)
		}
		if value.Valid() {
			t.Fatalf("%T recognized a value from a newer peer", value)
		}
		if out, err := json.Marshal(value); err != nil || string(out) != future {
			t.Fatalf("encode %T: got %s, %v", value, out, err)
		}
	}
}
