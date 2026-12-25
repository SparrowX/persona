package supervisequeue

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWorkerWatchPlaceholders(t *testing.T) {
	for _, tc := range []struct {
		name, condition, extra string
		preserve               bool
	}{
		{"empty condition", `{}`, "", false},
		{"schema timeout minimum", `{"timeout_s":1,"interval_s":300,"trigger":"changed"}`, `,"until":"2030-01-01T00:00:00Z"`, false},
		{"disabled maximum wait", `{"max_wait_s":-1,"trigger":"exit_code"}`, `,"until":"0001-01-01T00:00:00Z"`, false},
		{"disabled stall guard", `{"stall_after_s":-1}`, `,"until":""`, false},
		{"match without pattern", `{"trigger":"match","match":""}`, "", false},
		{"match_any without pattern", `{"trigger":"match_any","match_any":[]}`, "", false},
		{"match_regex without pattern", `{"trigger":"match_regex","match_regex":""}`, "", false},
		{"combined defaults", `{"trigger":"match","timeout_s":1,"max_wait_s":-1,"stall_after_s":-1,"interval_s":60,"match_any":[]}`, "", false},
		{"match text", `{"trigger":"match","match":"Ready"}`, "", true},
		{"match list", `{"trigger":"match_any","match_any":["Ready"]}`, "", true},
		{"match expression", `{"trigger":"match_regex","match_regex":"^Ready$"}`, "", true},
		{"nonzero exit code", `{"trigger":"exit_code","exit_code":1}`, "", true},
		{"unknown trigger", `{"trigger":"unknown"}`, "", true},
		{"out-of-range timeout", `{"timeout_s":-1}`, "", true},
		{"nonplaceholder timeout", `{"timeout_s":120}`, "", true},
		{"nonplaceholder interval", `{"interval_s":120}`, "", true},
		{"explicit wait bound", `{"max_wait_s":60}`, "", true},
		{"explicit stall bound", `{"stall_after_s":60}`, "", true},
		{"command", `{"command":"git status","trigger":"changed","timeout_s":1}`, "", true},
		{"machine", `{"machine":"box"}`, "", true},
		{"risk", `{"risk":"read"}`, "", true},
		{"target", `{}`, `,"target":"Build"`, true},
		{"wake", `{}`, `,"wake":"Results available"`, true},
		{"invalid timestamp", `{}`, `,"until":"not-a-time"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, err := DecodeWorkerReport(json.RawMessage(`{"kind":"done","text":"Example report","watch":{"condition":` + tc.condition + tc.extra + `}}`))
			if err != nil {
				t.Fatal(err)
			}
			if (args.Watch != nil) != tc.preserve {
				t.Fatalf("decoded watch = %+v, want present: %t", args.Watch, tc.preserve)
			}
		})
	}
}

func TestWorkerReportFindingsAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, fields       string
		preserve, rejected bool
	}{
		{"done omitted", `"kind":"done"`, false, false},
		{"done null", `"kind":"done","findings":null`, false, false},
		{"done with empty findings", `"kind":"done","findings":[]`, true, false},
		{"blocked with empty findings", `"kind":"blocked","findings":[]`, true, false},
		{"done declares no findings", `"kind":"done","findings":[],"handoff_receipt":{}`, true, false},
		{"blocked with findings", `"kind":"blocked","findings":[{"id":"finding-1"}],"handoff_receipt":{}`, true, false},
		{"progress with empty findings", `"kind":"progress","findings":[]`, false, false},
		{"progress with nonempty findings", `"kind":"progress","findings":[{"id":"finding-1"}]`, true, true},
		{"handoff with empty findings", `"kind":"blocked","findings":[],"handoff_receipt":{"id":"example"}`, false, false},
		{"handoff with nonempty findings", `"kind":"blocked","findings":[{"id":"finding-1"}],"handoff_receipt":{"id":"example"}`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, err := DecodeWorkerReport(json.RawMessage(`{` + tc.fields + `}`))
			if err != nil {
				t.Fatal(err)
			}
			if err := AdmitReportFindings(&args); (err != nil) != tc.rejected {
				t.Fatalf("findings admission = %v, want rejected: %t", err, tc.rejected)
			}
			if (args.Findings != nil) != tc.preserve {
				t.Fatalf("decoded findings = %v, want present: %t", args.Findings, tc.preserve)
			}
		})
	}
}

func TestAdmitInvestigationOptIn(t *testing.T) {
	args, err := DecodeWorkerReport(json.RawMessage(`{"kind":"done","findings":[{"id":"f1"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name            string
		readonly, optIn bool
		wantErr         bool
	}{
		{"writable without opt-in rejects", false, false, true},
		{"writable with opt-in allows", false, true, false},
		{"readonly without opt-in allows", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := AdmitInvestigationOptIn(args, tc.readonly, tc.optIn); (err != nil) != tc.wantErr {
				t.Fatalf("AdmitInvestigationOptIn = %v, wantErr %t", err, tc.wantErr)
			}
		})
	}
}

func TestDecodeWorkerReportNormalization(t *testing.T) {
	raw := json.RawMessage(`{
		"kind": " DONE ",
		"text": "Completed checks",
		"phase": " Waiting ",
		"verdict": " PASS ",
		"evidence": ["go test ./... ok"],
		"criteria": [{"number": 1, "state": " MET ", "evidence": "verified", "artifacts": [{"kind": " FILE ", "path": "/tmp/a.log"}]}],
		"wait_state": {"waiting_on": " EXTERNAL ", "wait_target": {"kind": " PR ", "ref": "PR #42"}, "reason": "CI running"}
	}`)
	args, err := DecodeWorkerReport(raw)
	if err != nil {
		t.Fatalf("DecodeWorkerReport failed: %v", err)
	}
	if args.Kind != "done" || args.Phase == nil || *args.Phase != "waiting" || args.Verdict != "pass" {
		t.Fatalf("normalized enums = kind:%q phase:%v verdict:%q", args.Kind, args.Phase, args.Verdict)
	}
	if len(args.Criteria) != 1 || args.Criteria[0].State != "met" || len(args.Criteria[0].Artifacts) != 1 || args.Criteria[0].Artifacts[0].Kind != "file" {
		t.Fatalf("normalized criteria = %+v", args.Criteria)
	}
	if args.Wait == nil || args.Wait.WaitingOn != "external" || args.Wait.Target.Kind != "pr" || args.Wait.Target.Ref != "PR #42" {
		t.Fatalf("normalized wait_state = %+v", args.Wait)
	}

	// Whitespace-only phase normalizes to omitted.
	blankPhase, err := DecodeWorkerReport(json.RawMessage(`{"kind":"done","text":"ok","phase":"   "}`))
	if err != nil {
		t.Fatalf("blank phase failed: %v", err)
	}
	if blankPhase.Phase != nil {
		t.Fatalf("blank phase = %v, want nil", blankPhase.Phase)
	}

	// Invalid wait_state.until keeps "invalid JSON" and explains RFC 3339 format.
	_, err = DecodeWorkerReport(json.RawMessage(`{"kind":"progress","text":"ok","phase":"waiting","wait_state":{"waiting_on":"date","wait_target":{"ref":"release"},"reason":"window","until":"not-a-timestamp"}}`))
	if err == nil {
		t.Fatal("expected error for invalid wait_state.until")
	}
	msg := FormatReportArgsError(err).Error()
	for _, want := range []string{"invalid JSON", "RFC 3339"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q missing %q", msg, want)
		}
	}
}

func TestWorkerReportActionableErrors(t *testing.T) {
	// Ordinary writable task passing findings stays rejected with explicit omit guidance.
	args, err := DecodeWorkerReport(json.RawMessage(`{"kind":"done","text":"finished","findings":[{"id":"f1"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	err = AdmitInvestigationOptIn(args, false, false)
	if err == nil {
		t.Fatal("expected ordinary writable task with findings to be rejected")
	}
	for _, want := range []string{"multi_issue_report", "omit", `"findings"`, `"text"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("opt-in error %q missing %q", err.Error(), want)
		}
	}
	if args.Findings == nil || len(*args.Findings) != 1 {
		t.Fatalf("findings must not be silently dropped on refusal, got %v", args.Findings)
	}

	if err := ValidateReportKind("invalid"); err == nil || !strings.Contains(err.Error(), "kind must be progress, question, blocked or done") {
		t.Fatalf("ValidateReportKind = %v, want actionable enum hint", err)
	}
	if _, err := ValidateReportText("   "); err == nil || !strings.Contains(err.Error(), `example: {"kind":"progress"`) {
		t.Fatalf("ValidateReportText = %v, want actionable example", err)
	}
}
