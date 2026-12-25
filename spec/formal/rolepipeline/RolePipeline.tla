---- MODULE RolePipeline ----
(* Bounded TLA+ model of server/internal/assistant/rolepipeline.

   Two-stage pipeline:
     stage 0: @dev implement (writable, commit-producing, no verdict)
     stage 1: parallel review group with two read-only seats: @review (r) and @qa (q)

   The model covers the pure progression rules (Decide, PrepareResume,
   SyncTaskReviewDetailed, CloseForTask, Complete), the parallel-seat reduction
   (seats, quorum, merged rework, failure, timeout), the durable delivery claim
   and release lifecycle (ClaimDelivery, FinishDelivery, ReconcileDelivery), and
   the EffectiveState / ObservesLive projection relationship.

   Exact stored state strings come from assistantwire:
     running, rework, pending_review, completed, needs_user, cancelled
   Exact seat state strings: pending, running, passed, changes, failed
   Closed reason is abstracted to none or set (any non-empty ClosedReason).
   Exact effective state strings are modeled in EffectiveStateFor.

   Bounds (documented in README.md):
     MaxRounds = 1 initial max_rework_rounds; PrepareResume exhaustion grants
     one extra round up to RoundBound = 2.
     Full commit SHAs are abstracted to one accepted token: a.
     Stage 0's accepted attempts collapse into produced (LastProducedHead).
     Stage 1's locked head is represented once (every seat locks the same SHA).
     ObserveSessions' live classifications are an input to EffectiveStateFor and
       are quantified over (none, receipt_missing, interrupted, usage_limit);
       no last-observation value is stored in the document projection.

   StrictSeats = TRUE models the production all-seats decision. Setting it
   FALSE is the ablation: one passed seat can advance the group. *)

EXTENDS Naturals, TLC

CONSTANTS StrictSeats

MaxRounds   == 1
RoundBound  == 2
SeatRoles   == {"r", "q"}
Heads       == {"none", "a"}
CommitHeads == {"a"}
SeatStates  == {"pending", "running", "passed", "changes", "failed"}
TerminalSeats == {"passed", "changes", "failed"}
ObsToks     == {"none", "receipt_missing", "interrupted", "usage_limit"}
ObservedToks == {"none", "receipt_missing", "interrupted", "usage_limit", "needs_user"}
LiveOnly    == {"receipt_missing", "interrupted", "usage_limit"}
ClosedToks  == {"none", "set"}
States      == {"running", "rework", "pending_review", "completed", "needs_user", "cancelled"}
EffectiveStates == {"ready", "running", "rework", "pending_review", "completed", "needs_user", "cancelled",
                    "receipt_missing", "interrupted", "usage_limit", "failed", "task_waiting", "closed", "blocked"}
FactToks    == {"none", "start_failed", "done", "cancelled", "taken_over", "waiting",
                "decision_open", "session_active", "rework_session", "decision_session"}

VARIABLES
  state, cur, rounds, max_rounds,
  produced, locked,
  seat_r, seat_q,
  delivery, claim_open,
  closed_reason, sealed

vars == <<state, cur, rounds, max_rounds, produced, locked,
          seat_r, seat_q, delivery, claim_open, closed_reason, sealed>>

Init ==
  /\ state = "running"
  /\ cur = 0
  /\ rounds = 0
  /\ max_rounds = MaxRounds
  /\ produced = "none"
  /\ locked = "none"
  /\ seat_r = "pending"
  /\ seat_q = "pending"
  /\ delivery = "none"
  /\ claim_open = 0
  /\ closed_reason = "none"
  /\ sealed = FALSE

(* ---------------------------------------------------------------------------
   State predicates and helpers
   --------------------------------------------------------------------------- *)

Active == state \in {"running", "rework"}
ObservesLive == delivery = "none" /\ Active

SeatState(role) == IF role = "r" THEN seat_r ELSE seat_q
SetR(role, v) == IF role = "r" THEN v ELSE seat_r
SetQ(role, v) == IF role = "q" THEN v ELSE seat_q

SeatsTerminal == seat_r \in TerminalSeats /\ seat_q \in TerminalSeats
AllSeatsPassedFor(nr, nq) ==
  IF StrictSeats
  THEN (nr = "passed" /\ nq = "passed")
  ELSE (nr = "passed" \/ nq = "passed")

FinalPassed ==
  cur = 1 /\ produced /= "none" /\ locked = produced /\ seat_r = "passed" /\ seat_q = "passed"

(* ---------------------------------------------------------------------------
   Parallel reduction: settleParallel(p, st, now)
   Called after one seat changes state (SeatPass, SeatChanges, SeatBlocked,
   Expire) and by Settle after SeatFail. It updates state, cursor, rounds.
   --------------------------------------------------------------------------- *)

SettleState(nr, nq) ==
  LET terminal == nr \in TerminalSeats /\ nq \in TerminalSeats
      allpass == AllSeatsPassedFor(nr, nq)
      anychanges == nr = "changes" \/ nq = "changes"
      resolved_pass == terminal /\ allpass
      resolved_changes == terminal /\ ~allpass /\ anychanges
      resolved_fail == terminal /\ ~allpass /\ ~anychanges
      can_rework == rounds < max_rounds
      next_state ==
        IF resolved_pass THEN "pending_review"
        ELSE IF resolved_changes /\ can_rework THEN "rework"
        ELSE IF resolved_changes \/ resolved_fail THEN "needs_user"
        ELSE state
      next_cur ==
        IF resolved_pass THEN 1
        ELSE IF resolved_changes /\ can_rework THEN 0
        ELSE cur
      next_rounds ==
        IF resolved_changes /\ can_rework THEN rounds + 1 ELSE rounds
  IN
  /\ state' = next_state
  /\ cur' = next_cur
  /\ rounds' = next_rounds
  /\ max_rounds' = max_rounds
  /\ produced' = produced
  /\ locked' = locked

(* ---------------------------------------------------------------------------
   Delivery claim / release (delivery.go)
   delivery is "none" when p.Delivery is nil; otherwise it holds the claim's
   PriorState ("running" or "rework"). claim_open counts outstanding claims.
   --------------------------------------------------------------------------- *)

Claim ==
  /\ Active
  /\ cur = 0
  /\ delivery = "none"
  /\ claim_open = 0
  /\ delivery' = state
  /\ claim_open' = claim_open + 1
  /\ UNCHANGED <<state, cur, rounds, max_rounds, produced, locked,
                 seat_r, seat_q, closed_reason, sealed>>

ClaimRefused ==
  /\ \/ delivery /= "none"
     \/ ~Active
  /\ UNCHANGED vars

FinishDeliveryDone ==
  /\ delivery /= "none"
  /\ state \in {"running", "rework", "needs_user"}
  /\ state' = delivery
  /\ delivery' = "none"
  /\ claim_open' = 0
  /\ UNCHANGED <<cur, rounds, max_rounds, produced, locked,
                 seat_r, seat_q, closed_reason, sealed>>

FinishDeliveryRefusal ==
  /\ delivery /= "none"
  /\ state \in {"running", "rework", "needs_user"}
  /\ state' = "needs_user"
  /\ delivery' = "none"
  /\ claim_open' = 0
  /\ UNCHANGED <<cur, rounds, max_rounds, produced, locked,
                 seat_r, seat_q, closed_reason, sealed>>

FinishDeliverySettled ==
  /\ delivery /= "none"
  /\ state \in {"completed", "cancelled"}
  /\ delivery' = "none"
  /\ claim_open' = 0
  /\ UNCHANGED <<state, cur, rounds, max_rounds, produced, locked,
                 seat_r, seat_q, closed_reason, sealed>>

ReconcileWait ==
  /\ delivery /= "none"
  /\ state \in {"running", "rework"}
  /\ state' = "needs_user"
  /\ UNCHANGED <<cur, rounds, max_rounds, produced, locked,
                 seat_r, seat_q, delivery, claim_open, closed_reason, sealed>>

(* ---------------------------------------------------------------------------
   EffectiveState / ObservesLive (effective.go)
   --------------------------------------------------------------------------- *)

IsStartFailed(f) == f = "start_failed"
IsClosedFact(f) == f \in {"done", "cancelled", "taken_over"}
IsWaiting(f) == f = "waiting"
IsDecisionOpen(f) == f \in {"decision_open", "decision_session"}
IsSessionActive(f) == f \in {"session_active", "rework_session", "decision_session"}
IsReworking(f) == f = "rework_session"

EffectiveStateFor(s, dlv, reason, o, f, passed) ==
  CASE s = "completed" ->
         IF passed THEN "completed" ELSE "closed"
    [] s = "cancelled" ->
         IF reason /= "none" THEN "closed" ELSE "cancelled"
    [] IsStartFailed(f) -> "failed"
    [] IsClosedFact(f) -> "closed"
    [] IsWaiting(f) -> "task_waiting"
    [] s = "needs_user" ->
         IF IsDecisionOpen(f) THEN "needs_user"
         ELSE IF IsSessionActive(f) THEN
           (IF IsReworking(f) THEN "rework" ELSE "running")
         ELSE "blocked"
    [] (dlv = "none" /\ s \in {"running", "rework"}) /\ o /= "none" ->
         IF o = "needs_user" /\ ~IsDecisionOpen(f) THEN "blocked" ELSE o
    [] OTHER -> s

(* ---------------------------------------------------------------------------
   ObserveSessions classification (effective.go)
   A live observation classification is input to EffectiveState; it does not
   mutate the stored document. Observe and ObserveIgnored are projection
   stutters that exist in the transition graph for refinement coverage.
   --------------------------------------------------------------------------- *)

Observe ==
  /\ ObservesLive
  /\ UNCHANGED vars

ObserveIgnored ==
  /\ ~ObservesLive
  /\ UNCHANGED vars

(* ---------------------------------------------------------------------------
   Single-role stage 0 progression (Decide on stage 0)
   --------------------------------------------------------------------------- *)

ImplementPass(h) ==
  /\ h \in CommitHeads
  /\ Active
  /\ delivery = "none"
  /\ cur = 0
  /\ produced' = h
  /\ locked' = h
  /\ cur' = 1
  /\ state' = "running"
  /\ seat_r' = "pending"
  /\ seat_q' = "pending"
  /\ UNCHANGED <<rounds, max_rounds, delivery, claim_open, closed_reason, sealed>>

BlockedStage0 ==
  /\ Active
  /\ delivery = "none"
  /\ cur = 0
  /\ state' = "needs_user"
  /\ UNCHANGED <<cur, rounds, max_rounds, produced, locked,
                 seat_r, seat_q, delivery, claim_open, closed_reason, sealed>>

(* ---------------------------------------------------------------------------
   Parallel stage 1 seat actions (parallel.go)
   --------------------------------------------------------------------------- *)

SeatStart(role) ==
  /\ role \in SeatRoles
  /\ Active
  /\ delivery = "none"
  /\ cur = 1
  /\ SeatState(role) = "pending"
  /\ seat_r' = SetR(role, "running")
  /\ seat_q' = SetQ(role, "running")
  /\ UNCHANGED <<state, cur, rounds, max_rounds, produced, locked,
                 delivery, claim_open, closed_reason, sealed>>

SeatVerdictGuard(role) ==
  /\ role \in SeatRoles
  /\ Active
  /\ delivery = "none"
  /\ cur = 1
  /\ locked /= "none"
  /\ locked = produced
  /\ SeatState(role) \in {"pending", "running"}

SeatPass(role) ==
  /\ SeatVerdictGuard(role)
  /\ seat_r' = SetR(role, "passed")
  /\ seat_q' = SetQ(role, "passed")
  /\ SettleState(SetR(role, "passed"), SetQ(role, "passed"))
  /\ UNCHANGED <<delivery, claim_open, closed_reason, sealed>>

SeatChanges(role) ==
  /\ SeatVerdictGuard(role)
  /\ seat_r' = SetR(role, "changes")
  /\ seat_q' = SetQ(role, "changes")
  /\ SettleState(SetR(role, "changes"), SetQ(role, "changes"))
  /\ UNCHANGED <<delivery, claim_open, closed_reason, sealed>>

SeatFail(role) ==
  /\ role \in SeatRoles
  /\ Active
  /\ delivery = "none"
  /\ cur = 1
  /\ SeatState(role) \in {"pending", "running"}
  /\ seat_r' = SetR(role, "failed")
  /\ seat_q' = SetQ(role, "failed")
  /\ UNCHANGED <<state, cur, rounds, max_rounds, produced, locked,
                 delivery, claim_open, closed_reason, sealed>>

SeatBlocked(role) ==
  /\ role \in SeatRoles
  /\ Active
  /\ delivery = "none"
  /\ cur = 1
  /\ SeatState(role) \in {"pending", "running"}
  /\ seat_r' = SetR(role, "failed")
  /\ seat_q' = SetQ(role, "failed")
  /\ SettleState(SetR(role, "failed"), SetQ(role, "failed"))
  /\ UNCHANGED <<delivery, claim_open, closed_reason, sealed>>

Settle ==
  /\ Active
  /\ delivery = "none"
  /\ cur = 1
  /\ SeatsTerminal
  /\ seat_r' = seat_r
  /\ seat_q' = seat_q
  /\ SettleState(seat_r, seat_q)
  /\ UNCHANGED <<delivery, claim_open, closed_reason, sealed>>

Expire(role) ==
  /\ role \in SeatRoles
  /\ Active
  /\ delivery = "none"
  /\ cur = 1
  /\ SeatState(role) \in {"pending", "running"}
  /\ seat_r' = SetR(role, "failed")
  /\ seat_q' = SetQ(role, "failed")
  /\ SettleState(SetR(role, "failed"), SetQ(role, "failed"))
  /\ UNCHANGED <<delivery, claim_open, closed_reason, sealed>>

(* ---------------------------------------------------------------------------
   PrepareResume (rules.go)
   --------------------------------------------------------------------------- *)

ResumeExhausted ==
  cur = 1 /\ (seat_r = "changes" \/ seat_q = "changes") /\ rounds >= max_rounds

ResumeRework ==
  /\ state = "needs_user"
  /\ delivery = "none"
  /\ ResumeExhausted
  /\ rounds < RoundBound
  /\ rounds' = rounds + 1
  /\ max_rounds' = rounds + 1
  /\ cur' = 0
  /\ state' = "rework"
  /\ UNCHANGED <<produced, locked, seat_r, seat_q, delivery, claim_open, closed_reason, sealed>>

ResumePlain ==
  /\ state = "needs_user"
  /\ delivery = "none"
  /\ ~ResumeExhausted
  /\ state' = (IF cur = 0 /\ rounds > 0 THEN "rework" ELSE "running")
  /\ seat_r' = (IF cur = 1 THEN "pending" ELSE seat_r)
  /\ seat_q' = (IF cur = 1 THEN "pending" ELSE seat_q)
  /\ locked' = (IF cur = 1 THEN produced ELSE locked)
  /\ UNCHANGED <<cur, rounds, max_rounds, produced, delivery, claim_open, closed_reason, sealed>>

ResumeRefused ==
  /\ \/ delivery /= "none"
     \/ state /= "needs_user"
  /\ UNCHANGED vars

(* ---------------------------------------------------------------------------
   Task review / terminal transitions (SyncTaskReviewDetailed, CloseForTask)
   --------------------------------------------------------------------------- *)

Complete ==
  /\ state = "pending_review"
  /\ FinalPassed
  /\ delivery = "none"
  /\ state' = "completed"
  /\ sealed' = TRUE
  /\ UNCHANGED <<cur, rounds, max_rounds, produced, locked,
                 seat_r, seat_q, delivery, claim_open, closed_reason>>

CloseTask ==
  /\ ~(state \in {"completed", "cancelled"})
  /\ state' = "cancelled"
  /\ closed_reason' = "set"
  /\ sealed' = TRUE
  /\ UNCHANGED <<cur, rounds, max_rounds, produced, locked,
                 seat_r, seat_q, delivery, claim_open>>

TaskRework ==
  /\ delivery = "none"
  /\ rounds < max_rounds
  /\ \/ state \in {"pending_review", "needs_user"}
     \/ (Active /\ cur = 1)
     \/ state = "completed"
  /\ rounds' = rounds + 1
  /\ cur' = 0
  /\ state' = "rework"
  /\ produced' = produced
  /\ locked' = (IF cur = 1 THEN "none" ELSE locked)
  /\ seat_r' = (IF cur = 1 THEN "pending" ELSE seat_r)
  /\ seat_q' = (IF cur = 1 THEN "pending" ELSE seat_q)
  /\ sealed' = FALSE
  /\ UNCHANGED <<max_rounds, delivery, claim_open, closed_reason>>

TaskReworkRefused ==
  /\ \/ delivery /= "none"
     \/ state = "cancelled"
     \/ (Active /\ cur = 0)
     \/ (state /= "cancelled" /\ rounds >= max_rounds)
  /\ UNCHANGED vars

(* Refused receipt on any stage/state, including terminal states and while a
   delivery claim is outstanding: Decide returns ErrInvalid or ErrConflict and
   leaves every projection field untouched. *)
DecideRefused ==
  /\ UNCHANGED vars

(* Terminal no-op: CloseForTask on completed/cancelled returns false. *)
Quiesce ==
  /\ state \in {"completed", "cancelled"}
  /\ UNCHANGED vars

(* ---------------------------------------------------------------------------
   Next
   --------------------------------------------------------------------------- *)

Next ==
  \/ Claim
  \/ ClaimRefused
  \/ FinishDeliveryDone
  \/ FinishDeliveryRefusal
  \/ FinishDeliverySettled
  \/ ReconcileWait
  \/ Observe
  \/ ObserveIgnored
  \/ (\E h \in CommitHeads : ImplementPass(h))
  \/ BlockedStage0
  \/ (\E role \in SeatRoles : SeatStart(role))
  \/ (\E role \in SeatRoles : SeatPass(role))
  \/ (\E role \in SeatRoles : SeatChanges(role))
  \/ (\E role \in SeatRoles : SeatFail(role))
  \/ (\E role \in SeatRoles : SeatBlocked(role))
  \/ Settle
  \/ (\E role \in SeatRoles : Expire(role))
  \/ ResumeRework
  \/ ResumePlain
  \/ ResumeRefused
  \/ Complete
  \/ CloseTask
  \/ TaskRework
  \/ TaskReworkRefused
  \/ DecideRefused
  \/ Quiesce

(* Happy-path graph used by cfg/normal.cfg: claim, deliver, observe, pass
   stage 0, run both seats to pass, pending review, complete, terminal no-op. *)
NormalNext ==
  \/ Claim
  \/ ClaimRefused
  \/ FinishDeliveryDone
  \/ Observe
  \/ ObserveIgnored
  \/ (\E h \in CommitHeads : ImplementPass(h))
  \/ (\E role \in SeatRoles : SeatStart(role))
  \/ (\E role \in SeatRoles : SeatPass(role))
  \/ Complete
  \/ TaskRework
  \/ DecideRefused
  \/ Quiesce

Spec == Init /\ [][Next]_vars

(* ---------------------------------------------------------------------------
   Safety invariants (AllSafe)
   --------------------------------------------------------------------------- *)

I1_StageBound ==
  /\ cur \in 0..1
  /\ state \in States

I2_ReworkCap ==
  /\ rounds >= 0
  /\ rounds <= max_rounds
  /\ max_rounds >= MaxRounds
  /\ max_rounds <= RoundBound

I3_ReworkTarget ==
  (state = "rework") => (cur = 0 /\ rounds > 0)

I4_ParallelQuorum ==
  /\ (state \in {"pending_review", "completed"} =>
        (cur = 1 /\ seat_r = "passed" /\ seat_q = "passed"))
  /\ (state = "completed" => FinalPassed)

I5_LockedHeadFence ==
  /\ (locked = "none" \/ locked = produced)
  /\ ((seat_r \in {"passed", "changes"}) => locked /= "none")
  /\ ((seat_q \in {"passed", "changes"}) => locked /= "none")

I6_DeliveryFence ==
  /\ claim_open <= 1
  /\ ((delivery /= "none") <=> (claim_open = 1))
  /\ (delivery /= "none" =>
        (delivery \in {"running", "rework"} /\
         state \in {delivery, "needs_user", "cancelled"}))
  /\ (state = "completed" => delivery = "none")

I7_ObservesLiveFence ==
  /\ (ObservesLive = (delivery = "none" /\ state \in {"running", "rework"}))
  /\ (ObservesLive => delivery = "none")
  /\ (~ObservesLive =>
        (\A o \in ObservedToks : \A f \in FactToks :
           EffectiveStateFor(state, delivery, closed_reason, o, f, FinalPassed) \notin LiveOnly))
  /\ (\A o \in ObservedToks : \A f \in FactToks :
        EffectiveStateFor(state, delivery, closed_reason, o, f, FinalPassed) \in EffectiveStates)

I8_TerminalTruth ==
  /\ (state = "completed" =>
        (FinalPassed /\ closed_reason = "none" /\ delivery = "none"))
  /\ (state = "cancelled" => closed_reason /= "none")
  /\ (sealed => state \in {"completed", "cancelled"})
  /\ ((state \in {"completed", "cancelled"}) => sealed)

AllSafe ==
  /\ I1_StageBound
  /\ I2_ReworkCap
  /\ I3_ReworkTarget
  /\ I4_ParallelQuorum
  /\ I5_LockedHeadFence
  /\ I6_DeliveryFence
  /\ I7_ObservesLiveFence
  /\ I8_TerminalTruth

(* ---------------------------------------------------------------------------
   Reachability probes (negated targets; TLC finds the shortest witness)
   --------------------------------------------------------------------------- *)

ProbeClaimed == ~(state = "running" /\ cur = 0 /\ delivery = "running" /\ claim_open = 1)
ProbeReconcileWaiting == ~(state = "needs_user" /\ delivery = "running" /\ claim_open = 1)
ProbeStageOneLocked == ~(state = "running" /\ cur = 1 /\ produced = "a" /\ locked = "a" /\ seat_r = "pending")
ProbeSeatRunning == ~(cur = 1 /\ seat_r = "running" /\ seat_q = "pending")
ProbePendingReview == ~(state = "pending_review" /\ cur = 1 /\ seat_r = "passed" /\ seat_q = "passed" /\ locked = produced)
ProbeCompleted == ~(state = "completed" /\ sealed /\ FinalPassed /\ closed_reason = "none")
ProbeReworkRound == ~(state = "rework" /\ cur = 0 /\ rounds = 1 /\ max_rounds = 1 /\ seat_r = "changes" /\ seat_q = "changes")
ProbeBudgetExhausted == ~(state = "needs_user" /\ cur = 1 /\ rounds = 1 /\ max_rounds = 1 /\
                          (seat_r = "changes" \/ seat_q = "changes"))
ProbeResumedRework == ~(state = "rework" /\ cur = 0 /\ rounds = 2 /\ max_rounds = 2)
ProbeBlockedNeedsUser == ~(state = "needs_user" /\ cur = 0 /\ rounds = 0 /\ delivery = "none")
ProbeCancelledClosed == ~(state = "cancelled" /\ closed_reason = "set" /\ sealed)
ProbeTaskReworked == ~(state = "rework" /\ cur = 0 /\ rounds = 1 /\ seat_r = "pending" /\ seat_q = "pending" /\ locked = "none")
ProbeExpiredSeat == ~(cur = 1 /\ seat_r = "failed" /\ seat_q = "running")

=============================================================================
