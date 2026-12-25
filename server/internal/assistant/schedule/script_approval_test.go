package schedule

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func reviewedScriptScope() scriptScope {
	return scriptScope{Manager: "manager", TaskID: "task", Definition: "daily-0900", Generation: 1, Owner: "slot", Consumer: "metrics", Program: proto.ScheduledScript{MachineID: "node", Interpreter: "/bin/sh", Directory: "/work", Source: "printf test", Args: []string{"value"}, TimeoutSeconds: 10, Output: proto.ScriptJSON}}
}

func TestScriptRequiresDirectInTimeApprovalOfThisCard(t *testing.T) {
	now := time.Unix(1000, 0)
	c, ok := prepareScriptReview(reviewedScriptScope(), "review", now.Add(time.Minute))
	if !ok {
		t.Fatal("valid proposal rejected")
	}
	yes, no := true, false
	for _, r := range []proto.Resolution{
		{}, {Allow: &no}, {Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, {Allow: &yes, Remembered: true},
		{Allow: &yes, Pending: true}, {Allow: &yes, Cancel: true}, {Allow: &yes, Late: true}, {Allow: &yes, Dismiss: true},
		{Allow: &yes, EditedText: "different"}, {Allow: &yes, Always: true}, {Allow: &yes, ApprovalID: "old"},
	} {
		if _, ok := c.approve("review", r, now); ok {
			t.Fatal("accepted a non-owner or stale answer")
		}
	}
	r := proto.Resolution{Allow: &yes}
	if _, ok := c.approve("other", r, now); ok {
		t.Fatal("accepted another card")
	}
	if _, ok := c.approve("review", r, c.expires); ok {
		t.Fatal("accepted an expired card")
	}
	if _, ok := c.approve("review", r, now); !ok {
		t.Fatal("owner decision rejected")
	}
}

func TestScriptGrantBindsEveryExecutionInput(t *testing.T) {
	now := time.Unix(1000, 0)
	c, _ := prepareScriptReview(reviewedScriptScope(), "review", now.Add(time.Minute))
	yes := true
	grant, ok := c.approve("review", proto.Resolution{Allow: &yes}, now)
	if !ok {
		t.Fatal("owner decision rejected")
	}
	scope := reviewedScriptScope()
	program, ok := grant.program(scope, "node", true, false)
	if !ok {
		t.Fatal("reviewed execution rejected")
	}
	scope.Program.Args[0] = "replacement"
	if program.Args[0] != "value" {
		t.Fatal("dispatch shares mutable arguments")
	}
	for name, mutate := range map[string]func(*scriptScope){
		"manager":     func(s *scriptScope) { s.Manager = "other" },
		"task":        func(s *scriptScope) { s.TaskID = "other" },
		"cadence":     func(s *scriptScope) { s.Definition = "hourly" },
		"owner":       func(s *scriptScope) { s.Owner = "other" },
		"generation":  func(s *scriptScope) { s.Generation++ },
		"consumer":    func(s *scriptScope) { s.Consumer = "other" },
		"trigger":     func(s *scriptScope) { s.AllowManual = true },
		"target":      func(s *scriptScope) { s.Program.MachineID = "other" },
		"interpreter": func(s *scriptScope) { s.Program.Interpreter = "/bin/other" },
		"directory":   func(s *scriptScope) { s.Program.Directory = "/other" },
		"source":      func(s *scriptScope) { s.Program.Source += " " },
		"args":        func(s *scriptScope) { s.Program.Args[0] = "new" },
		"timeout":     func(s *scriptScope) { s.Program.TimeoutSeconds++ },
		"output":      func(s *scriptScope) { s.Program.Output = proto.ScriptExitOnly; s.Owner = ""; s.Consumer = "" },
	} {
		s := reviewedScriptScope()
		mutate(&s)
		if _, ok := grant.program(s, string(s.Program.MachineID), true, false); ok {
			t.Errorf("grant crossed a change to %s", name)
		}
	}
	for _, tc := range []struct {
		machine         string
		capable, manual bool
	}{{"other", true, false}, {"node", false, false}, {"node", true, true}} {
		if _, ok := grant.program(reviewedScriptScope(), tc.machine, tc.capable, tc.manual); ok {
			t.Fatal("changed target or unapproved trigger")
		}
	}
}

func TestScriptArtifactRequiresOneCompleteVersionedObject(t *testing.T) {
	code := 0
	good := proto.ScheduledScriptResult{Completed: true, ExitCode: &code, Stdout: []byte(`{"version":1,"payload":{"value":2}}`)}
	payload, err := scriptArtifact(proto.ScriptJSON, good)
	if err != nil || string(payload) != `{"value":2}` {
		t.Fatalf("unexpected artifact: %v", err)
	}
	for _, input := range []string{
		"", `{}`, `{"version":1,"version":1,"payload":{"value":2}}`,
		`{"version":1,"payload":{"value":2,"value":3}}`,
		`{"Version":1,"payload":{"value":2}}`, `{"version":1,"payload":{"value":2},"extra":true}`,
		`{"version":1,"payload":{"value":1e999}}`, `{"version":2,"payload":{"value":2}}`,
		`{"version":1,"payload":[]}`, string(good.Stdout) + " {}", string([]byte{0xff}),
	} {
		r := good
		r.Stdout = []byte(input)
		if _, err := scriptArtifact(proto.ScriptJSON, r); err == nil {
			t.Errorf("accepted invalid envelope %q", input)
		}
	}
	bad := 1
	for _, r := range []proto.ScheduledScriptResult{
		{}, {Completed: true}, {Completed: true, ExitCode: &bad, Stdout: good.Stdout}, {Completed: true, ExitCode: &code, Overflow: true, Stdout: good.Stdout},
		{Completed: true, ExitCode: &code, Stdout: make([]byte, proto.ScriptOutputLimit+1)},
	} {
		if _, err := scriptArtifact(proto.ScriptJSON, r); err == nil {
			t.Fatal("accepted ambiguous or failed output")
		}
	}
	if _, err := scriptArtifact(proto.ScriptExitOnly, proto.ScheduledScriptResult{Completed: true}); err == nil {
		t.Fatal("missing exit status")
	}
	if _, err := scriptArtifact(proto.ScriptExitOnly, proto.ScheduledScriptResult{Completed: true, ExitCode: &code}); err != nil {
		t.Fatal(err)
	}
}
