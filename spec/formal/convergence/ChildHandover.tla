------------------------------ MODULE ChildHandover ------------------------------
(* Bounded TLA+ model of the blue-green Hub child-mode handover probation
   rollback protocol in server/internal/hubedge/handover_child.go.

   The model covers the bounded core state machine of ChildProbationTracker:

   * MarkConfirmed: a healthy confirmation wins unless failure already won.
   * MarkFailed: an early probation failure wins unless confirmation already
     won, records the failure, and closes the Wake channel.
   * Wake: reports a closed Wake channel exactly after failure.
   * ShouldHaltRespawn: an eligible one-shot probation child that exits before
     confirming atomically turns pending into failed, aborts the Hub hold once,
     and reports true; a repeat call after failure still reports true without a
     second abort; an ineligible call (no rollback, takeback spec, or evidence
     of confirmation) reports false without changing state.
   * EvaluateConfirmStep: a healthy child (database and bus connected and the
     hold released) confirms before the deadline check; an unhealthy child past
     its deadline fails closed with a rollback reason; an unhealthy or holding
     child before its deadline waits; after failure every evaluation returns a
     rollback reason, while an already-confirmed tracker stays confirmed.

   Strict = TRUE models the current Go guards. Strict = FALSE is the ablation
   that lets confirmation win after failure and must be caught by TLC.

   The bounded state space records only the tracker fields and the last return
   value observed from each explicit production call. There is no unbounded
   counter: abortCalls reaches at most 1 under the guards and is bounded at 2
   so a mutated guard has a finite counterexample. *)

EXTENDS Naturals, TLC

CONSTANT Strict

VARIABLES
  confirmed,      (* ChildProbationTracker.Confirmed() *)
  failed,         (* ChildProbationTracker.Failed() *)
  wakeClosed,     (* Wake() channel observed closed *)
  abortCalls,     (* abortHold callback invocations: 0..2 *)
  lastConfirm,    (* MarkConfirmed() return: "none" | "true" | "false" *)
  lastFail,       (* MarkFailed() return: "none" | "true" | "false" *)
  lastHalt,       (* ShouldHaltRespawn() return: "none" | "true" | "false" *)
  lastEval,       (* EvaluateConfirmStep() result: "none" | "confirmed" | "rollback" | "wait" *)
  lastWake        (* Wake() observation: "none" | "open" | "closed" *)

vars == <<confirmed, failed, wakeClosed, abortCalls,
          lastConfirm, lastFail, lastHalt, lastEval, lastWake>>

Init ==
  /\ confirmed = FALSE
  /\ failed = FALSE
  /\ wakeClosed = FALSE
  /\ abortCalls = 0
  /\ lastConfirm = "none"
  /\ lastFail = "none"
  /\ lastHalt = "none"
  /\ lastEval = "none"
  /\ lastWake = "none"

(* Confirmation call: MarkConfirmed returns true and records confirmation unless
   failure already won; a failed tracker refuses without changing state. *)
ConfirmCall ==
  /\ confirmed' = IF failed /\ Strict THEN confirmed ELSE TRUE
  /\ lastConfirm' = IF failed THEN "false" ELSE "true"
  /\ UNCHANGED <<failed, wakeClosed, abortCalls, lastFail, lastHalt, lastEval, lastWake>>

(* Failure call: MarkFailed records failure and closes Wake once; a confirmed
   or already-failed tracker refuses without changing state. *)
FailCall ==
  /\ failed' = (failed \/ (~confirmed /\ ~failed))
  /\ wakeClosed' = (wakeClosed \/ (~confirmed /\ ~failed))
  /\ lastFail' = IF confirmed \/ failed THEN "false" ELSE "true"
  /\ UNCHANGED <<confirmed, abortCalls, lastConfirm, lastHalt, lastEval, lastWake>>

(* Wake call: the channel is closed exactly when failure was recorded. *)
WakeCall ==
  /\ wakeClosed' = IF failed THEN TRUE ELSE wakeClosed
  /\ lastWake' = IF failed THEN "closed" ELSE "open"
  /\ UNCHANGED <<confirmed, failed, abortCalls, lastConfirm, lastFail, lastHalt, lastEval>>

(* ShouldHaltRespawn for the eligible one-shot probation child while the
   tracker is not failed: a pending tracker fails and aborts the hold once; an
   already-confirmed tracker reports false without failing or aborting. *)
HaltEligible ==
  /\ failed = FALSE
  /\ abortCalls < 2
  /\ failed' = IF confirmed THEN failed ELSE TRUE
  /\ wakeClosed' = IF confirmed THEN wakeClosed ELSE TRUE
  /\ abortCalls' = IF confirmed THEN abortCalls ELSE abortCalls + 1
  /\ lastHalt' = IF confirmed THEN "false" ELSE "true"
  /\ UNCHANGED <<confirmed, lastConfirm, lastFail, lastEval, lastWake>>

(* ShouldHaltRespawn after failure already won: MarkFailed returns false and
   the call still returns true, without calling abortHold a second time. *)
HaltRepeat ==
  /\ failed = TRUE
  /\ abortCalls < 2
  /\ lastHalt' = "true"
  /\ abortCalls' = abortCalls
  /\ UNCHANGED <<confirmed, failed, wakeClosed, lastConfirm, lastFail, lastEval, lastWake>>

(* ShouldHaltRespawn when rollback is unavailable, the spec is a takeback or
   malformed, or confirmation evidence already exists: always false and inert. *)
HaltIneligible ==
  /\ lastHalt' = "false"
  /\ UNCHANGED <<confirmed, failed, wakeClosed, abortCalls, lastConfirm, lastFail, lastEval, lastWake>>

EvalHealthyOutcome == IF failed THEN "rollback" ELSE "confirmed"

(* EvaluateConfirmStep with a healthy child (database and bus connected and the
   hold released): confirms unless failure already won. *)
EvalHealthy ==
  /\ lastEval' = EvalHealthyOutcome
  /\ confirmed' = IF failed THEN confirmed ELSE TRUE
  /\ UNCHANGED <<failed, wakeClosed, abortCalls, lastConfirm, lastFail, lastHalt, lastWake>>

(* EvaluateConfirmStep with an unhealthy or holding child before its deadline:
   waits, or reports rollback once failure already won. *)
EvalWait ==
  /\ lastEval' = IF failed THEN "rollback" ELSE "wait"
  /\ UNCHANGED <<confirmed, failed, wakeClosed, abortCalls, lastConfirm, lastFail, lastHalt, lastWake>>

(* EvaluateConfirmStep at or after the deadline while the child is not healthy:
   a pending tracker fails closed with a rollback reason, a confirmed tracker
   stays confirmed, and an already-failed tracker reports rollback. *)
EvalTimeout ==
  /\ lastEval' = IF failed THEN "rollback" ELSE (IF confirmed THEN "confirmed" ELSE "rollback")
  /\ failed' = IF failed \/ confirmed THEN failed ELSE TRUE
  /\ wakeClosed' = IF failed \/ confirmed THEN wakeClosed ELSE TRUE
  /\ UNCHANGED <<confirmed, abortCalls, lastConfirm, lastFail, lastHalt, lastWake>>

Next ==
  \/ ConfirmCall
  \/ FailCall
  \/ WakeCall
  \/ HaltEligible
  \/ HaltRepeat
  \/ HaltIneligible
  \/ EvalHealthy
  \/ EvalWait
  \/ EvalTimeout

(* Happy path: a healthy child confirms and stays confirmed; no failure edge. *)
NormalNext ==
  \/ EvalHealthy
  \/ EvalWait
  \/ WakeCall

I1_MutualExclusion == ~(confirmed /\ failed)
I2_FailedClosesWake == failed => wakeClosed
I3_AbortAtMostOnce == abortCalls <= 1
I4_HaltRequiresFailure == (lastHalt = "true") => failed
I5_EvalConfirmedMeansConfirmed == (lastEval = "confirmed") => (confirmed /\ ~failed)
I6_EvalRollbackMeansFailed == (lastEval = "rollback") => failed

AllSafe ==
  /\ I1_MutualExclusion
  /\ I2_FailedClosesWake
  /\ I3_AbortAtMostOnce
  /\ I4_HaltRequiresFailure
  /\ I5_EvalConfirmedMeansConfirmed
  /\ I6_EvalRollbackMeansFailed

ProbeConfirmed == ~(confirmed = TRUE /\ lastEval = "confirmed")
ProbeTimeoutFailed == ~(failed = TRUE /\ wakeClosed = TRUE /\ lastEval = "rollback" /\ abortCalls = 0)
ProbeHaltAborted == ~(failed = TRUE /\ abortCalls = 1 /\ lastHalt = "true" /\ lastEval = "none")
ProbeRepeatHalt == ~(failed = TRUE /\ abortCalls = 0 /\ lastHalt = "true" /\ lastFail = "true")
ProbeFailedRollback == ~(failed = TRUE /\ lastEval = "rollback" /\ lastFail = "true")
ProbeConfirmedBlocksHalt == ~(confirmed = TRUE /\ failed = FALSE /\ lastHalt = "false" /\ abortCalls = 0)

=============================================================================
