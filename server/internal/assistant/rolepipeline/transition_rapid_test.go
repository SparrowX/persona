package rolepipeline

// Property tests for pipeline stage transitions: bounds, rework caps, terminal
// absorption and fail-closed rejection. Pure and deterministic: no clock, IO,
// goroutines or database. Oracles come from the stated invariants.

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func rapidTransitionRoles() []assistantwire.CollaborationRole {
	return []assistantwire.CollaborationRole{
		FromTier("codeinsight", assistantwire.ModelTier{Launcher: "claude", DisplayName: "Code Insight"}),
		FromTier("dev", assistantwire.ModelTier{Launcher: "isoline-claude", DisplayName: "Developer"}),
		FromTier("review", assistantwire.ModelTier{Launcher: "claude", DisplayName: "Reviewer"}),
	}
}

var rapidStageRoles = []string{"@codeinsight", "@dev", "@review"}

func rapidNormalize(t *rapid.T, stages []assistantwire.RolePipelineStage, maxRework *int, defaultMax int) (*assistantwire.RolePipeline, error) {
	return Normalize("todo-1", "Rapid pipeline", assistantwire.RolePipelineStartRequest{
		Stages: stages, MaxReworkRounds: maxRework,
	}, defaultMax, time.Unix(1_700_000_000, 0).UTC(), rapidTransitionRoles())
}

func rapidFullHead(n int, letter byte) string {
	if letter > 'f' {
		letter = 'a' + (letter-'a')%6
	}
	return strings.Repeat(string(letter), n)
}

func rapidValidState(state assistantwire.RolePipelineState) bool {
	for _, s := range assistantwire.RolePipelineStates {
		if state == s {
			return true
		}
	}
	return false
}

func rapidActiveState(state assistantwire.RolePipelineState) bool {
	return state == assistantwire.RolePipelineRunning || state == assistantwire.RolePipelineStateRework
}

type rapidPipelineSnapshot struct {
	state                                   assistantwire.RolePipelineState
	current, rounds, max, attempts, reworks int
	finalPassed                             bool
}

func rapidSnapshot(p *assistantwire.RolePipeline) rapidPipelineSnapshot {
	return rapidPipelineSnapshot{
		state: p.State, current: p.Current, rounds: p.ReworkRounds, max: p.MaxReworkRounds,
		attempts: len(p.Attempts), reworks: len(p.Reworks), finalPassed: FinalPassed(p),
	}
}

func rapidCheckInvariants(rt *rapid.T, p *assistantwire.RolePipeline, before rapidPipelineSnapshot, prevMax int) {
	rt.Helper()
	if len(p.Stages) == 0 || p.Current < 0 || p.Current >= len(p.Stages) {
		rt.Fatalf("current stage out of bounds: current=%d stages=%d", p.Current, len(p.Stages))
	}
	if !rapidValidState(p.State) {
		rt.Fatalf("invalid pipeline state %q", p.State)
	}
	if p.ReworkRounds < 0 || p.MaxReworkRounds < p.ReworkRounds {
		rt.Fatalf("rework cap violated: rounds=%d max=%d", p.ReworkRounds, p.MaxReworkRounds)
	}
	if p.MaxReworkRounds < prevMax {
		rt.Fatalf("max rework rounds decreased: %d -> %d", prevMax, p.MaxReworkRounds)
	}
	if len(p.Reworks) != p.ReworkRounds {
		rt.Fatalf("reworks ledger length %d != rework rounds %d", len(p.Reworks), p.ReworkRounds)
	}
	for i, rw := range p.Reworks {
		if rw.Round != i+1 {
			rt.Fatalf("rework %d round = %d, want %d", i, rw.Round, i+1)
		}
		if rw.FromStage < 0 || rw.FromStage >= len(p.Stages) || rw.ToStage < 0 || rw.ToStage >= len(p.Stages) {
			rt.Fatalf("rework %d stages out of bounds: %+v", i, rw)
		}
		if rw.FromStage == 0 && rw.ToStage != 0 || rw.FromStage != 0 && rw.ToStage >= rw.FromStage {
			rt.Fatalf("rework %d target %d is not earlier than source %d", i, rw.ToStage, rw.FromStage)
		}
	}
	if len(p.Attempts) > 40 {
		rt.Fatalf("attempts ledger grew past bound: %d", len(p.Attempts))
	}
	for i, a := range p.Attempts {
		if a.StageIndex < 0 || a.StageIndex >= len(p.Stages) {
			rt.Fatalf("attempt %d names out-of-range stage %d", i, a.StageIndex)
		}
		if a.Round < 1 {
			rt.Fatalf("attempt %d has round %d", i, a.Round)
		}
		if !a.Accepted && a.Reason == "" {
			rt.Fatalf("attempt %d was refused without a reason: %+v", i, a)
		}
	}
	if before.finalPassed && !FinalPassed(p) {
		rt.Fatalf("final pass regressed: state=%q current=%d attempts=%+v", p.State, p.Current, p.Attempts)
	}
}

func rapidValidReceipt(rt *rapid.T, p *assistantwire.RolePipeline) assistantwire.RolePipelineReceipt {
	rt.Helper()
	st := p.Stages[p.Current]
	head := rapidFullHead(rapid.SampledFrom([]int{40, 64}).Draw(rt, "head_len"), byte('a'+rapid.IntRange(0, 5).Draw(rt, "head_letter")))
	if st.Contract.Commit {
		if want := LastProducedHead(p); want != "" && rapid.Bool().Draw(rt, "head_keep") {
			head = want
		} else if rapid.Bool().Draw(rt, "head_wrong") && want != "" {
			head = rapidFullHead(40, rapid.SampledFrom([]byte{'a', 'b', 'c', 'd', 'e', 'f'}).Draw(rt, "wrong_head"))
			if head == want {
				head = rapidFullHead(64, 'f')
			}
		}
	}
	in := assistantwire.RolePipelineReceipt{
		StageIndex: p.Current,
		Kind:       assistantwire.RoleReceiptDone,
		Head:       head,
		Verdict:    assistantwire.RoleVerdictPass,
		Findings:   []string{rapid.SampledFrom([]string{"", "missing test", "  ", "missing test", "leak"}).Draw(rt, "finding")},
	}
	if st.Contract.Artifact || !st.Contract.Commit && !st.Contract.Verdict && rapid.Bool().Draw(rt, "artifact") {
		in.ArtifactRef = "artifacts/findings.md"
	}
	if st.Contract.Summary || !st.Contract.Commit && !st.Contract.Artifact && !st.Contract.Verdict {
		in.Summary = "summary of the stage"
	}
	if st.Contract.Verdict {
		in.Verdict = rapid.SampledFrom([]string{assistantwire.RoleVerdictPass, assistantwire.RoleVerdictPass, assistantwire.RoleVerdictChanges}).Draw(rt, "verdict")
		if in.Verdict == assistantwire.RoleVerdictChanges && rapid.Bool().Draw(rt, "rework_target") {
			target := rapid.IntRange(0, max(p.Current, 0)).Draw(rt, "target")
			in.ReworkToStage = &target
		}
	}
	if !st.Contract.Commit {
		in.Head = ""
	}
	return in
}

func rapidRandomReceipt(rt *rapid.T, p *assistantwire.RolePipeline) assistantwire.RolePipelineReceipt {
	rt.Helper()
	in := assistantwire.RolePipelineReceipt{
		StageIndex:  rapid.IntRange(-1, len(p.Stages)+1).Draw(rt, "stage_index"),
		Kind:        assistantwire.RoleReceiptKind(rapid.SampledFrom([]string{"", "done", "blocked", "maybe"}).Draw(rt, "kind")),
		Head:        rapid.SampledFrom([]string{"", "abc123", strings.Repeat("a", 39), rapidFullHead(40, 'f')}).Draw(rt, "head"),
		ArtifactRef: rapid.SampledFrom([]string{"", "doc.md"}).Draw(rt, "artifact"),
		Verdict:     rapid.SampledFrom([]string{"", "pass", "changes", "maybe"}).Draw(rt, "verdict"),
		Summary:     rapid.SampledFrom([]string{"", "summary"}).Draw(rt, "summary"),
		Findings:    rapid.SliceOfN(rapid.SampledFrom([]string{"", " finding ", "finding"}), 0, 3).Draw(rt, "findings"),
	}
	if rapid.Bool().Draw(rt, "rework_ptr") {
		target := rapid.IntRange(-1, len(p.Stages)+1).Draw(rt, "rework_to")
		in.ReworkToStage = &target
	}
	return in
}

// Stage transitions stay in bounds, rework rounds never pass the cap, terminal
// states absorb input, and every refused receipt leaves the document's
// progression fields unchanged.
func TestRapidStageTransitionsBoundsReworkCapAndTerminalAbsorption(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	rapid.Check(t, func(rt *rapid.T) {
		stageCount := rapid.IntRange(1, 4).Draw(rt, "stage_count")
		stages := make([]assistantwire.RolePipelineStage, stageCount)
		for i := range stages {
			stages[i] = assistantwire.RolePipelineStage{
				Role:   assistantwire.CollaborationRoleSlug(rapid.SampledFrom(rapidStageRoles).Draw(rt, "role")),
				Prompt: fmt.Sprintf("do stage %d", i),
			}
		}
		maxRounds := rapid.IntRange(0, 3).Draw(rt, "max_rounds")
		defaultMax := rapid.IntRange(0, 3).Draw(rt, "default_max")
		p, err := rapidNormalize(rt, stages, &maxRounds, defaultMax)
		if err != nil {
			rt.Fatalf("Normalize(valid request) error = %v", err)
		}
		if len(p.Stages) != stageCount || p.State != assistantwire.RolePipelineRunning || p.Current != 0 ||
			p.ReworkRounds != 0 || p.MaxReworkRounds != maxRounds || len(p.Attempts) != 0 || len(p.Reworks) != 0 {
			rt.Fatalf("normalized pipeline = %+v", p)
		}
		prevMax := p.MaxReworkRounds
		before := rapidSnapshot(p)
		step := 0
		for range rapid.IntRange(1, 24).Draw(rt, "steps") {
			step++
			switch rapid.SampledFrom([]string{"decide", "decide", "decide", "decide", "resume", "close"}).Draw(rt, "op") {
			case "decide":
				var in assistantwire.RolePipelineReceipt
				if rapid.IntRange(0, 9).Draw(rt, "bias") < 7 {
					in = rapidValidReceipt(rt, p)
				} else {
					in = rapidRandomReceipt(rt, p)
				}
				snap := rapidSnapshot(p)
				active := rapidActiveState(p.State)
				stage := p.Stages[p.Current]
				dec, err := Decide(p, in, now)
				switch {
				case !active:
					if !errors.Is(err, ErrInvalid) {
						rt.Fatalf("step %d: Decide on non-active state %q error = %v, want ErrInvalid", step, p.State, err)
					}
					if got := rapidSnapshot(p); got != snap {
						rt.Fatalf("step %d: refused receipt changed a non-active pipeline: %+v -> %+v", step, snap, got)
					}
					if dec.NextStage != snap.current || dec.State != snap.state {
						rt.Fatalf("step %d: refusal decision = %+v, want state/current of the snapshot", step, dec)
					}
				case err != nil:
					if !errors.Is(err, ErrInvalid) {
						rt.Fatalf("step %d: Decide error = %v, want ErrInvalid", step, err)
					}
					if p.State != snap.state || p.Current != snap.current ||
						p.ReworkRounds != snap.rounds || p.MaxReworkRounds != snap.max || len(p.Reworks) != snap.reworks {
						rt.Fatalf("step %d: refused receipt moved progression fields: %+v", step, p)
					}
					if len(p.Attempts) != snap.attempts && len(p.Attempts) != snap.attempts+1 {
						rt.Fatalf("step %d: refused receipt appended %d attempts", step, len(p.Attempts)-snap.attempts)
					}
					if len(p.Attempts) == snap.attempts+1 {
						last := p.Attempts[len(p.Attempts)-1]
						if last.Accepted || last.Reason == "" || last.StageIndex != snap.current || last.Round != snap.rounds+1 {
							rt.Fatalf("step %d: refused attempt = %+v", step, last)
						}
					}
					if dec.NextStage != snap.current || dec.State != snap.state {
						rt.Fatalf("step %d: refusal decision = %+v, want state/current of the snapshot", step, dec)
					}
				default:
					wantAttempts := min(snap.attempts+1, 40)
					if len(p.Attempts) != wantAttempts {
						rt.Fatalf("step %d: accepted receipt attempts = %d, want %d", step, len(p.Attempts), wantAttempts)
					}
					if dec.NextStage != p.Current || dec.State != p.State {
						rt.Fatalf("step %d: decision = %+v, pipeline current=%d state=%q", step, dec, p.Current, p.State)
					}
					last := p.Attempts[len(p.Attempts)-1]
					if in.Kind == assistantwire.RoleReceiptBlocked {
						if last.Accepted || p.State != assistantwire.RolePipelineNeedsUser || p.Current != snap.current ||
							p.ReworkRounds != snap.rounds || len(p.Reworks) != snap.reworks || dec.Accepted || dec.Reason != "blocked" {
							rt.Fatalf("step %d: blocked receipt = attempt %+v state=%q decision %+v", step, last, p.State, dec)
						}
					} else if stage.Contract.Verdict && strings.TrimSpace(in.Verdict) == assistantwire.RoleVerdictChanges {
						if !last.Accepted {
							rt.Fatalf("step %d: changes verdict attempt not accepted: %+v", step, last)
						}
						if snap.rounds >= snap.max {
							if dec.Rework || p.State != assistantwire.RolePipelineNeedsUser || p.ReworkRounds != snap.rounds ||
								len(p.Reworks) != snap.reworks || last.Reason != "rework budget exhausted" ||
								p.Current != snap.current || dec.Reason != "rework budget exhausted" {
								rt.Fatalf("step %d: exhausted budget path = state=%q rounds=%d/%d decision %+v attempt %+v",
									step, p.State, p.ReworkRounds, p.MaxReworkRounds, dec, last)
							}
						} else {
							if !dec.Rework || p.State != assistantwire.RolePipelineStateRework ||
								p.ReworkRounds != snap.rounds+1 || len(p.Reworks) != snap.reworks+1 ||
								p.MaxReworkRounds != snap.max || dec.ReworkRound != p.ReworkRounds ||
								p.Current > snap.current || p.Current == snap.current && snap.current != 0 {
								rt.Fatalf("step %d: rework path = state=%q current=%d rounds=%d max=%d decision %+v",
									step, p.State, p.Current, p.ReworkRounds, p.MaxReworkRounds, dec)
							}
							rw := p.Reworks[len(p.Reworks)-1]
							if rw.FromStage != snap.current || rw.ToStage != p.Current || rw.Round != p.ReworkRounds || rw.At != now {
								rt.Fatalf("step %d: rework record %+v", step, rw)
							}
						}
					} else {
						if !last.Accepted || !dec.Accepted || dec.Rework {
							rt.Fatalf("step %d: pass path attempt %+v decision %+v", step, last, dec)
						}
						if snap.current == len(p.Stages)-1 {
							if p.State != assistantwire.RolePipelinePendingReview || !dec.WaitReview || dec.NextStage != snap.current ||
								p.Current != snap.current || !FinalPassed(p) {
								rt.Fatalf("step %d: final pass = state=%q current=%d decision %+v finalPassed=%v",
									step, p.State, p.Current, dec, FinalPassed(p))
							}
						} else {
							if p.State != assistantwire.RolePipelineRunning || p.Current != snap.current+1 ||
								dec.NextStage != p.Current || dec.WaitReview || dec.State != p.State {
								rt.Fatalf("step %d: stage advance = state=%q current=%d (was %d) decision %+v",
									step, p.State, p.Current, snap.current, dec)
							}
						}
					}
				}
			case "resume":
				snap := rapidSnapshot(p)
				active := rapidActiveState(p.State)
				rework, err := PrepareResume(p, now)
				switch {
				case snap.state != assistantwire.RolePipelineNeedsUser:
					if !errors.Is(err, ErrInvalid) {
						rt.Fatalf("step %d: PrepareResume on state %q error = %v, want ErrInvalid", step, snap.state, err)
					}
					if p.State != snap.state || p.Current != snap.current ||
						p.ReworkRounds != snap.rounds || p.MaxReworkRounds != snap.max {
						rt.Fatalf("step %d: refused resume mutated pipeline", step)
					}
				case err != nil:
					if !errors.Is(err, ErrInvalid) {
						rt.Fatalf("step %d: PrepareResume error = %v, want ErrInvalid", step, err)
					}
					if p.State != assistantwire.RolePipelineNeedsUser || p.Current != snap.current ||
						p.ReworkRounds != snap.rounds || p.MaxReworkRounds != snap.max || len(p.Reworks) != snap.reworks {
						rt.Fatalf("step %d: failed resume mutated pipeline", step)
					}
				case rework:
					if p.State != assistantwire.RolePipelineStateRework || p.ReworkRounds != snap.rounds+1 ||
						len(p.Reworks) != snap.reworks+1 || p.MaxReworkRounds < p.ReworkRounds ||
						p.MaxReworkRounds != max(snap.max, p.ReworkRounds) || p.Current > snap.current {
						rt.Fatalf("step %d: resumed rework = state=%q current=%d rounds=%d/%d", step, p.State, p.Current, p.ReworkRounds, p.MaxReworkRounds)
					}
					rw := p.Reworks[len(p.Reworks)-1]
					if rw.FromStage != snap.current || rw.ToStage != p.Current || rw.Round != p.ReworkRounds {
						rt.Fatalf("step %d: resume rework record %+v", step, rw)
					}
				default:
					if !rapidActiveState(p.State) || p.ReworkRounds != snap.rounds || p.MaxReworkRounds != snap.max ||
						p.Current != snap.current || len(p.Reworks) != snap.reworks {
						rt.Fatalf("step %d: plain resume = state=%q current=%d rounds=%d", step, p.State, p.Current, p.ReworkRounds)
					}
					if active {
						rt.Fatalf("step %d: PrepareResume succeeded from active state", step)
					}
				}
			case "close":
				snap := rapidSnapshot(p)
				wasTerminal := p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled
				closed := CloseForTask(p, "task_closed", now)
				if closed == wasTerminal {
					rt.Fatalf("step %d: CloseForTask returned %v on state %q", step, closed, snap.state)
				}
				if closed && (p.State != assistantwire.RolePipelineCancelled || p.ClosedReason != "task_closed" ||
					p.Current != snap.current || p.ReworkRounds != snap.rounds || len(p.Reworks) != snap.reworks) {
					rt.Fatalf("step %d: close changed progression: %+v", step, p)
				}
			}
			rapidCheckInvariants(rt, p, before, prevMax)
			if p.State == assistantwire.RolePipelineCancelled {
				// Terminal absorption: earned by CloseForTask above; the next
				// Decide must fail closed and leave the document intact.
				closedSnap := rapidSnapshot(p)
				if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: p.Current, Kind: assistantwire.RoleReceiptBlocked, Summary: "x"}, now); !errors.Is(err, ErrInvalid) {
					rt.Fatalf("step %d: Decide on cancelled pipeline error = %v, want ErrInvalid", step, err)
				}
				if got := rapidSnapshot(p); got != closedSnap {
					rt.Fatalf("step %d: cancelled pipeline accepted a receipt: %+v -> %+v", step, closedSnap, got)
				}
			}
			prevMax = p.MaxReworkRounds
			before = rapidSnapshot(p)
		}
	})
}

// Invalid transitions fail closed: wrong/terminal state, delivery conflict,
// non-current stage, unknown kind, missing contract evidence and an out-of-range
// rework target are all refused without moving state or the rework counter.
func TestRapidDecideRefusesInvalidTransitions(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	rapid.Check(t, func(rt *rapid.T) {
		// A pipeline with an artifact stage, a commit stage and a verdict stage.
		maxRounds := rapid.IntRange(1, 4).Draw(rt, "max_rounds")
		p, err := rapidNormalize(rt, []assistantwire.RolePipelineStage{
			{Role: "@codeinsight", Prompt: "investigate"},
			{Role: "@dev", Prompt: "implement"},
			{Role: "@review", Prompt: "review"},
		}, &maxRounds, 1)
		if err != nil {
			rt.Fatalf("Normalize error = %v", err)
		}
		switch rapid.SampledFrom([]string{"delivery", "state", "stage", "kind", "artifact", "commit_head", "verdict", "summary", "rework_target"}).Draw(rt, "scenario") {
		case "delivery":
			cp := Clone(p)
			cp.Delivery = &assistantwire.RoleStageDelivery{Target: assistantwire.RolePipelineStageSession{StageIndex: 0}}
			snap := rapidSnapshot(cp)
			if _, err := Decide(cp, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "a"}, now); !errors.Is(err, ErrConflict) {
				rt.Fatalf("delivery conflict error = %v, want ErrConflict", err)
			}
			if got := rapidSnapshot(cp); got != snap || cp.Delivery == nil || len(cp.Attempts) != snap.attempts {
				rt.Fatalf("delivery conflict mutated pipeline: %+v", got)
			}
		case "state":
			cp := Clone(p)
			cp.State = rapid.SampledFrom([]assistantwire.RolePipelineState{
				assistantwire.RolePipelineReady, assistantwire.RolePipelinePendingReview,
				assistantwire.RolePipelineCompleted, assistantwire.RolePipelineNeedsUser, assistantwire.RolePipelineCancelled,
			}).Draw(rt, "state")
			snap := rapidSnapshot(cp)
			if _, err := Decide(cp, assistantwire.RolePipelineReceipt{StageIndex: cp.Current, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "a"}, now); !errors.Is(err, ErrInvalid) {
				rt.Fatalf("state %q error = %v, want ErrInvalid", cp.State, err)
			}
			if got := rapidSnapshot(cp); got != snap || len(cp.Attempts) != snap.attempts {
				rt.Fatalf("non-active state mutated: %+v -> %+v", snap, got)
			}
		case "stage":
			bad := (p.Current + rapid.IntRange(1, len(p.Stages)-1).Draw(rt, "offset")) % len(p.Stages)
			snap := rapidSnapshot(p)
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: bad, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "a"}, now); !errors.Is(err, ErrInvalid) {
				rt.Fatalf("wrong stage_index %d (current %d) error = %v, want ErrInvalid", bad, p.Current, err)
			}
			if got := rapidSnapshot(p); got != snap {
				rt.Fatalf("wrong stage_index mutated: %+v -> %+v", snap, got)
			}
		case "kind":
			bad := rapid.SampledFrom([]assistantwire.RoleReceiptKind{"", "maybe", "DONE", "blocked?"}).Draw(rt, "kind")
			snap := rapidSnapshot(p)
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: p.Current, Kind: bad, ArtifactRef: "a", Summary: "s"}, now); !errors.Is(err, ErrInvalid) {
				rt.Fatalf("invalid kind %q error = %v, want ErrInvalid", bad, err)
			}
			if got := rapidSnapshot(p); got != snap {
				rt.Fatalf("invalid kind mutated: %+v -> %+v", snap, got)
			}
		case "artifact":
			snap := rapidSnapshot(p)
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Summary: "s"}, now); !errors.Is(err, ErrInvalid) {
				rt.Fatalf("missing artifact_ref error = %v, want ErrInvalid", err)
			}
			if p.State != assistantwire.RolePipelineState(snap.state) || p.Current != snap.current || p.ReworkRounds != snap.rounds || len(p.Reworks) != snap.reworks {
				rt.Fatalf("missing artifact_ref moved pipeline: %+v", p)
			}
		case "commit_head":
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "a"}, now); err != nil {
				rt.Fatalf("advance to commit stage: %v", err)
			}
			head := rapid.SampledFrom([]string{"", "abc123", strings.Repeat("a", 39), strings.Repeat("g", 40)}).Draw(rt, "bad_head")
			snap := rapidSnapshot(p)
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head}, now); !errors.Is(err, ErrInvalid) {
				rt.Fatalf("invalid commit head %q error = %v, want ErrInvalid", head, err)
			}
			if p.State != assistantwire.RolePipelineState(snap.state) || p.Current != snap.current || p.ReworkRounds != snap.rounds {
				rt.Fatalf("invalid commit head moved pipeline: %+v", p)
			}
		case "verdict":
			head := rapidFullHead(40, 'a')
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "a"}, now); err != nil {
				rt.Fatalf("advance to commit stage: %v", err)
			}
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head}, now); err != nil {
				rt.Fatalf("advance to verdict stage: %v", err)
			}
			bad := rapid.SampledFrom([]string{"", "maybe", "PASS", "passes"}).Draw(rt, "bad_verdict")
			snap := rapidSnapshot(p)
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head, Verdict: bad}, now); !errors.Is(err, ErrInvalid) {
				rt.Fatalf("invalid verdict %q error = %v, want ErrInvalid", bad, err)
			}
			if p.State != assistantwire.RolePipelineState(snap.state) || p.Current != snap.current || p.ReworkRounds != snap.rounds {
				rt.Fatalf("invalid verdict moved pipeline: %+v", p)
			}
		case "summary":
			custom, err := rapidNormalize(rt, []assistantwire.RolePipelineStage{{Role: "@dev", Kind: assistantwire.RoleStageCustom, Contract: assistantwire.RolePipelineStageContract{Summary: true}, Prompt: "summarize"}}, nil, 1)
			if err != nil {
				rt.Fatalf("Normalize(custom) error = %v", err)
			}
			snap := rapidSnapshot(custom)
			if _, err := Decide(custom, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: strings.Repeat("a", 40)}, now); !errors.Is(err, ErrInvalid) {
				rt.Fatalf("missing summary/artifact error = %v, want ErrInvalid", err)
			}
			if got := rapidSnapshot(custom); got.state != snap.state || got.current != snap.current || got.rounds != snap.rounds {
				rt.Fatalf("missing summary moved pipeline: %+v", got)
			}
		case "rework_target":
			// Reaching the verdict stage with budget left; an out-of-range
			// rework target is refused fail-closed.
			head := rapidFullHead(40, 'a')
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "a"}, now); err != nil {
				rt.Fatalf("advance to commit stage: %v", err)
			}
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head}, now); err != nil {
				rt.Fatalf("advance to verdict stage: %v", err)
			}
			bad := rapid.SampledFrom([]int{-3, -1, 2, 3, 9}).Draw(rt, "bad_target")
			snap := rapidSnapshot(p)
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: head,
				Verdict: assistantwire.RoleVerdictChanges, ReworkToStage: &bad}, now); !errors.Is(err, ErrInvalid) {
				rt.Fatalf("invalid rework_to_stage %d error = %v, want ErrInvalid", bad, err)
			}
			if p.State != assistantwire.RolePipelineState(snap.state) || p.Current != snap.current ||
				p.ReworkRounds != snap.rounds || len(p.Reworks) != snap.reworks || p.ReworkRounds != 0 {
				rt.Fatalf("invalid rework_to_stage moved pipeline: %+v", p)
			}
		}
	})
}

// Normalize bounds hold: stage count is 1..6, rework budget 0..10, role slugs
// and kinds are closed, and invalid requests are refused without a document.
func TestRapidNormalizeBounds(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	roles := rapidTransitionRoles()
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(1, 6).Draw(rt, "count")
		stages := make([]assistantwire.RolePipelineStage, count)
		for i := range stages {
			stages[i] = assistantwire.RolePipelineStage{
				Role:   assistantwire.CollaborationRoleSlug(rapid.SampledFrom(rapidStageRoles).Draw(rt, "role")),
				Prompt: "prompt " + fmt.Sprint(i),
			}
		}
		var maxPtr *int
		if rapid.Bool().Draw(rt, "explicit_max") {
			v := rapid.IntRange(0, reworksMost).Draw(rt, "max")
			maxPtr = &v
		}
		defaultMax := rapid.IntRange(0, reworksMost).Draw(rt, "default_max")
		p, err := Normalize("todo-1", "Title", assistantwire.RolePipelineStartRequest{Stages: stages, MaxReworkRounds: maxPtr}, defaultMax, now, roles)
		if err != nil {
			rt.Fatalf("Normalize(valid) error = %v", err)
		}
		wantMax := defaultMax
		if maxPtr != nil {
			wantMax = *maxPtr
		}
		if len(p.Stages) != count || p.MaxReworkRounds != wantMax || p.State != assistantwire.RolePipelineRunning ||
			p.Current != 0 || p.ReworkRounds != 0 || len(p.Attempts) != 0 || len(p.Reworks) != 0 {
			rt.Fatalf("normalized bounds wrong: %+v", p)
		}
		for i, st := range p.Stages {
			if !ValidRoleSlug(string(st.Role)) || !ValidKind(string(st.Kind)) || st.Prompt == "" || ContractIsZero(st.Contract) {
				rt.Fatalf("stage %d invalid: %+v", i, st)
			}
			if st.Kind == assistantwire.RoleStageReview || st.Kind == assistantwire.RoleStageVerify {
				if !st.Contract.Verdict {
					rt.Fatalf("verdict stage %d lacks verdict contract: %+v", i, st)
				}
			}
			if st.ReadOnly && (st.Worktree || st.Kind == assistantwire.RoleStageImplement) {
				rt.Fatalf("read-only stage %d writes: %+v", i, st)
			}
		}

		// Out-of-range counts and budgets are refused.
		badCount := rapid.SampledFrom([]int{0, stagesMost + 1, stagesMost + 3}).Draw(rt, "bad_count")
		badStages := make([]assistantwire.RolePipelineStage, badCount)
		for i := range badStages {
			badStages[i] = assistantwire.RolePipelineStage{Role: "@dev", Prompt: "p"}
		}
		if _, err := Normalize("todo-1", "Title", assistantwire.RolePipelineStartRequest{Stages: badStages}, 1, now, roles); !errors.Is(err, ErrInvalid) {
			rt.Fatalf("stage count %d error = %v, want ErrInvalid", badCount, err)
		}
		badMax := rapid.SampledFrom([]int{-5, -1, reworksMost + 1, 99}).Draw(rt, "bad_max")
		if _, err := Normalize("todo-1", "Title", assistantwire.RolePipelineStartRequest{Stages: stages, MaxReworkRounds: &badMax}, 1, now, roles); !errors.Is(err, ErrInvalid) {
			rt.Fatalf("max rework %d error = %v, want ErrInvalid", badMax, err)
		}

		// Invalid stage shapes fail closed.
		cases := []assistantwire.RolePipelineStage{
			{Role: "@ghost", Prompt: "p"}, // unknown role
			{Role: "@dev", Prompt: "   "}, // empty prompt
			{Role: "@dev", Kind: assistantwire.RolePipelineStageKind("deploy"), Prompt: "p"}, // unknown kind
		}
		for _, bad := range cases {
			if p, err := Normalize("todo-1", "Title", assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{bad}}, 1, now, roles); !errors.Is(err, ErrInvalid) || p != nil {
				rt.Fatalf("invalid stage %+v = (%+v, %v), want nil and ErrInvalid", bad, p, err)
			}
		}
	})
}

// PrepareResume's exhausted-changes rework branch and its plain re-entry branch
// are exercised at high frequency by constructing NeedsUser states from real
// Decide transitions instead of waiting for rare random walks.
func TestRapidPrepareResumeBranches(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	rapid.Check(t, func(rt *rapid.T) {
		maxRounds := rapid.IntRange(0, 2).Draw(rt, "max_rounds")
		stages := []assistantwire.RolePipelineStage{
			{Role: "@dev", Prompt: "implement"},
			{Role: "@review", Prompt: "review"},
		}
		p, err := rapidNormalize(rt, stages, &maxRounds, maxRounds)
		if err != nil {
			rt.Fatalf("Normalize error = %v", err)
		}
		head := rapidFullHead(40, byte('a'+rapid.IntRange(0, 5).Draw(rt, "head")))
		if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: head}, now); err != nil {
			rt.Fatalf("advance to verdict stage error = %v", err)
		}
		if p.Current != 1 {
			rt.Fatalf("current = %d, want verdict stage 1", p.Current)
		}
		rounds := 0
		for {
			rounds++
			if rounds > maxRounds+3 {
				rt.Fatal("rework budget exhaustion did not terminate")
			}
			dec, err := Decide(p, assistantwire.RolePipelineReceipt{
				StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: head,
				Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"finding"},
			}, now)
			if err != nil {
				rt.Fatalf("changes verdict error = %v", err)
			}
			if dec.Rework {
				if p.Current != 0 || p.State != assistantwire.RolePipelineStateRework {
					rt.Fatalf("rework state = %q current=%d, want rework at stage 0", p.State, p.Current)
				}
				head = rapidFullHead(40, byte('a'+rapid.IntRange(0, 5).Draw(rt, "rework_head")))
				if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: head}, now); err != nil {
					rt.Fatalf("re-advance to verdict stage error = %v", err)
				}
				if p.Current != 1 {
					rt.Fatalf("current after rework = %d, want 1", p.Current)
				}
				continue
			}
			if p.State != assistantwire.RolePipelineNeedsUser || dec.Reason != "rework budget exhausted" {
				rt.Fatalf("exhausted pipeline = state=%q decision=%+v", p.State, dec)
			}
			break
		}
		before := rapidSnapshot(p)
		if p.Current != 1 || p.ReworkRounds != p.MaxReworkRounds {
			rt.Fatalf("before resume: current=%d rounds=%d max=%d", p.Current, p.ReworkRounds, p.MaxReworkRounds)
		}
		rework, err := PrepareResume(p, now)
		if err != nil || !rework {
			rt.Fatalf("exhausted PrepareResume = (%v, %v), want (true, nil)", rework, err)
		}
		if p.State != assistantwire.RolePipelineStateRework || p.Current != 0 ||
			p.ReworkRounds != before.rounds+1 || len(p.Reworks) != before.reworks+1 ||
			p.MaxReworkRounds != max(before.max, p.ReworkRounds) || p.UpdatedAt != now {
			rt.Fatalf("resumed rework = state=%q current=%d rounds=%d max=%d (was %+v)", p.State, p.Current, p.ReworkRounds, p.MaxReworkRounds, before)
		}
		last := p.Reworks[len(p.Reworks)-1]
		if last.FromStage != 1 || last.ToStage != 0 || last.Round != p.ReworkRounds || last.At != now {
			rt.Fatalf("resumed rework record = %+v", last)
		}
		if _, err := PrepareResume(p, now); !errors.Is(err, ErrInvalid) {
			rt.Fatalf("second PrepareResume from rework error = %v, want ErrInvalid", err)
		}

		// Non-exhausted re-entry from a blocked receipt: fresh needs_user returns
		// running, and needs_user after a rework back to the current stage
		// returns rework.
		plainMax := rapid.IntRange(1, 2).Draw(rt, "plain_max")
		q, err := rapidNormalize(rt, stages, &plainMax, plainMax)
		if err != nil {
			rt.Fatalf("Normalize error = %v", err)
		}
		plainHead := rapidFullHead(40, byte('a'+rapid.IntRange(0, 5).Draw(rt, "plain_head")))
		afterRework := rapid.Bool().Draw(rt, "after_rework")
		if afterRework {
			if _, err := Decide(q, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, Head: plainHead}, now); err != nil {
				rt.Fatalf("advance error = %v", err)
			}
			dec, err := Decide(q, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: plainHead, Verdict: assistantwire.RoleVerdictChanges}, now)
			if err != nil || !dec.Rework {
				rt.Fatalf("rework error = %v decision=%+v", err, dec)
			}
			if _, err := Decide(q, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptBlocked, Summary: "blocked"}, now); err != nil {
				rt.Fatalf("blocked receipt error = %v", err)
			}
		} else if _, err := Decide(q, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptBlocked, Summary: "blocked"}, now); err != nil {
			rt.Fatalf("blocked receipt error = %v", err)
		}
		if q.State != assistantwire.RolePipelineNeedsUser {
			rt.Fatalf("blocked pipeline state = %q", q.State)
		}
		qBefore := rapidSnapshot(q)
		plainRework, err := PrepareResume(q, now)
		if err != nil || plainRework {
			rt.Fatalf("plain PrepareResume = (%v, %v), want (false, nil)", plainRework, err)
		}
		wantState := assistantwire.RolePipelineState(assistantwire.RolePipelineRunning)
		if afterRework {
			wantState = assistantwire.RolePipelineStateRework
		}
		if q.State != wantState || q.Current != qBefore.current || q.ReworkRounds != qBefore.rounds ||
			q.MaxReworkRounds != qBefore.max || len(q.Reworks) != qBefore.reworks || q.UpdatedAt != now {
			rt.Fatalf("plain resume = state=%q current=%d rounds=%d max=%d, want %q", q.State, q.Current, q.ReworkRounds, q.MaxReworkRounds, wantState)
		}
	})
}
