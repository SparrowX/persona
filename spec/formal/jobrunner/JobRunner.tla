------------------------------ MODULE JobRunner ------------------------------
(* Bounded TLA+ model of server/internal/extmgr/jobrunner.

   The model covers the storage queue job runner state machine and its
   persistence contract in server/internal/extmgr/storage/queue.go:

   * Enqueue adds one pending job with a due or future not_before deadline.
   * A queue must be declared dispatch=true, the runner enabled, an extension
     generation active, and a free concurrency slot available before Claim
     moves a due pending job to a unique live lease.
   * Ack completes a live leased job; Retry returns it to pending with
     either an immediate due not_before equal to now (pending_due, directly
     reclaimable on the same clock tick) or a future not_before
     (pending_future); DeadLetter (unknown outcome or dispatch error)
     freezes it as unknown; LeaseExpire freezes an expired lease as unknown
     and never replays it.
   * Retry also records ghost retry history (j1Retried, j2Retried), tracked
     across transitions and restarts, so a pending job reached by a real Retry
     transition is distinguishable from one merely enqueued with pending state
     (non-vacuous Retried probes). This is a model-only ghost variable, not a
     persisted storage.Job column: the Go trace driver records it when it
     observes a real RetryOutcome returning a job to pending, alongside the
     persisted Attempts counter.
   * DisableExtension / DisableRunner / EnableExtension fence in-flight and
     pending work. A fenced dispatch that never invoked the target releases
     its unstarted lease back to pending; a fenced dispatch that already
     invoked the target freezes its lease as unknown. Stale-generation outcome
     writes are refused.
   * FencePreviousRuns freezes leases owned by a prior run as unknown, and
     Restart models snapshot/restore into a new single-writer runner: all
     persisted job states survive, in-flight slots are dropped, and the new
     owner fences prior leases before dispatching pending work.

   Exact storage job state strings: pending, leased, unknown, completed.
   pending_due and pending_future are the two bounded pending projections:
   not_before <= now and not_before > now.
   Lease and run metadata on frozen unknown jobs is dropped in the
   abstraction; no dispatch reads it.

   Bounds (documented in README.md):
     Two jobs (j1, j2), MaxConc = 1 active dispatch slot, generation counter
     up to 2, lease tokens up to 4, and two restart owner transitions
     m1 -> m2 -> m3 so an old run token never repeats (no owner ABA).

   Strict = TRUE models the production generation fence. Strict = FALSE is
   the ablation that lets a stale generation complete a live lease. *)

EXTENDS Naturals, TLC

CONSTANT Strict

Jobs == {"j1", "j2"}
MaxConc == 1

VARIABLES
  runnerEnabled, gen, genActive, declared, owner, leaseSeq, fencedOnce,
  j1State, j2State,
  j1Lease, j2Lease,
  j1Run, j2Run,
  j1ClaimGen, j2ClaimGen,
  j1DoneGen, j2DoneGen,
  j1Slot, j2Slot,
  j1End, j2End,
  j1Retried, j2Retried

vars == <<runnerEnabled, gen, genActive, declared, owner, leaseSeq, fencedOnce,
          j1State, j2State, j1Lease, j2Lease, j1Run, j2Run,
          j1ClaimGen, j2ClaimGen, j1DoneGen, j2DoneGen,
          j1Slot, j2Slot, j1End, j2End, j1Retried, j2Retried>>

Init ==
  /\ runnerEnabled = FALSE
  /\ gen = 0
  /\ genActive = FALSE
  /\ declared = FALSE
  /\ owner = "m1"
  /\ leaseSeq = 0
  /\ fencedOnce = FALSE
  /\ j1State = "none"
  /\ j2State = "none"
  /\ j1Lease = 0
  /\ j2Lease = 0
  /\ j1Run = "none"
  /\ j2Run = "none"
  /\ j1ClaimGen = 0
  /\ j2ClaimGen = 0
  /\ j1DoneGen = 0
  /\ j2DoneGen = 0
  /\ j1Slot = FALSE
  /\ j2Slot = FALSE
  /\ j1End = "none"
  /\ j2End = "none"
  /\ j1Retried = FALSE
  /\ j2Retried = FALSE

(* ---------------------------------------------------------------------------
   Helpers
   --------------------------------------------------------------------------- *)

ActiveCount == (IF j1Slot THEN 1 ELSE 0) + (IF j2Slot THEN 1 ELSE 0)

StateOf(j) == IF j = "j1" THEN j1State ELSE j2State
LeaseOf(j) == IF j = "j1" THEN j1Lease ELSE j2Lease
RunOf(j) == IF j = "j1" THEN j1Run ELSE j2Run
ClaimGenOf(j) == IF j = "j1" THEN j1ClaimGen ELSE j2ClaimGen
DoneGenOf(j) == IF j = "j1" THEN j1DoneGen ELSE j2DoneGen
SlotOf(j) == IF j = "j1" THEN j1Slot ELSE j2Slot
EndOf(j) == IF j = "j1" THEN j1End ELSE j2End

SetJState(j, v) ==
  /\ j1State' = IF j = "j1" THEN v ELSE j1State
  /\ j2State' = IF j = "j2" THEN v ELSE j2State

SetJLease(j, v) ==
  /\ j1Lease' = IF j = "j1" THEN v ELSE j1Lease
  /\ j2Lease' = IF j = "j2" THEN v ELSE j2Lease

SetJRun(j, v) ==
  /\ j1Run' = IF j = "j1" THEN v ELSE j1Run
  /\ j2Run' = IF j = "j2" THEN v ELSE j2Run

SetJClaimGen(j, v) ==
  /\ j1ClaimGen' = IF j = "j1" THEN v ELSE j1ClaimGen
  /\ j2ClaimGen' = IF j = "j2" THEN v ELSE j2ClaimGen

SetJDoneGen(j, v) ==
  /\ j1DoneGen' = IF j = "j1" THEN v ELSE j1DoneGen
  /\ j2DoneGen' = IF j = "j2" THEN v ELSE j2DoneGen

SetJSlot(j, v) ==
  /\ j1Slot' = IF j = "j1" THEN v ELSE j1Slot
  /\ j2Slot' = IF j = "j2" THEN v ELSE j2Slot

SetJEnd(j, v) ==
  /\ j1End' = IF j = "j1" THEN v ELSE j1End
  /\ j2End' = IF j = "j2" THEN v ELSE j2End

SetJRetried(j, v) ==
  /\ j1Retried' = IF j = "j1" THEN v ELSE j1Retried
  /\ j2Retried' = IF j = "j2" THEN v ELSE j2Retried

(* ---------------------------------------------------------------------------
   Runner and declaration lifecycle
   --------------------------------------------------------------------------- *)

EnableRunner ==
  /\ ~runnerEnabled
  /\ runnerEnabled' = TRUE
  /\ UNCHANGED <<gen, genActive, declared, owner, leaseSeq, fencedOnce,
                 j1State, j2State, j1Lease, j2Lease, j1Run, j2Run,
                 j1ClaimGen, j2ClaimGen, j1DoneGen, j2DoneGen,
                 j1Slot, j2Slot, j1End, j2End, j1Retried, j2Retried>>

DisableRunner ==
  /\ runnerEnabled
  /\ runnerEnabled' = FALSE
  /\ genActive' = FALSE
  /\ UNCHANGED <<gen, declared, owner, leaseSeq, fencedOnce,
                 j1State, j2State, j1Lease, j2Lease, j1Run, j2Run,
                 j1ClaimGen, j2ClaimGen, j1DoneGen, j2DoneGen,
                 j1Slot, j2Slot, j1End, j2End, j1Retried, j2Retried>>

EnableExtension ==
  /\ runnerEnabled
  /\ gen < 2
  /\ gen' = gen + 1
  /\ genActive' = TRUE
  /\ UNCHANGED <<runnerEnabled, declared, owner, leaseSeq, fencedOnce,
                 j1State, j2State, j1Lease, j2Lease, j1Run, j2Run,
                 j1ClaimGen, j2ClaimGen, j1DoneGen, j2DoneGen,
                 j1Slot, j2Slot, j1End, j2End, j1Retried, j2Retried>>

DisableExtension ==
  /\ genActive
  /\ genActive' = FALSE
  /\ UNCHANGED <<runnerEnabled, gen, declared, owner, leaseSeq, fencedOnce,
                 j1State, j2State, j1Lease, j2Lease, j1Run, j2Run,
                 j1ClaimGen, j2ClaimGen, j1DoneGen, j2DoneGen,
                 j1Slot, j2Slot, j1End, j2End, j1Retried, j2Retried>>

DeclareQueue ==
  /\ ~declared
  /\ declared' = TRUE
  /\ UNCHANGED <<runnerEnabled, gen, genActive, owner, leaseSeq, fencedOnce,
                 j1State, j2State, j1Lease, j2Lease, j1Run, j2Run,
                 j1ClaimGen, j2ClaimGen, j1DoneGen, j2DoneGen,
                 j1Slot, j2Slot, j1End, j2End, j1Retried, j2Retried>>

(* ---------------------------------------------------------------------------
   Enqueue and clock progression
   --------------------------------------------------------------------------- *)

Enqueue(j, due) ==
  /\ j \in Jobs
  /\ StateOf(j) = "none"
  /\ SetJState(j, IF due THEN "pending_due" ELSE "pending_future")
  /\ UNCHANGED <<runnerEnabled, gen, genActive, declared, owner, leaseSeq, fencedOnce,
                 j1Lease, j2Lease, j1Run, j2Run,
                 j1ClaimGen, j2ClaimGen, j1DoneGen, j2DoneGen,
                 j1Slot, j2Slot, j1End, j2End, j1Retried, j2Retried>>

ClockAdvance(j) ==
  /\ j \in Jobs
  /\ StateOf(j) = "pending_future"
  /\ SetJState(j, "pending_due")
  /\ UNCHANGED <<runnerEnabled, gen, genActive, declared, owner, leaseSeq, fencedOnce,
                 j1Lease, j2Lease, j1Run, j2Run,
                 j1ClaimGen, j2ClaimGen, j1DoneGen, j2DoneGen,
                 j1Slot, j2Slot, j1End, j2End, j1Retried, j2Retried>>

(* ---------------------------------------------------------------------------
   Claim, concurrency bound and refusal
   --------------------------------------------------------------------------- *)

Claim(j) ==
  /\ j \in Jobs
  /\ runnerEnabled
  /\ genActive
  /\ declared
  /\ StateOf(j) = "pending_due"
  /\ ActiveCount < MaxConc  (* concurrency bound *)
  /\ leaseSeq < 4
  /\ SetJState(j, "leased")
  /\ SetJLease(j, leaseSeq + 1)  (* assign lease token *)
  /\ SetJRun(j, owner)
  /\ SetJClaimGen(j, gen)
  /\ SetJDoneGen(j, 0)
  /\ SetJSlot(j, TRUE)
  /\ leaseSeq' = leaseSeq + 1
  /\ UNCHANGED <<runnerEnabled, gen, genActive, declared, owner, fencedOnce,
                 j1End, j2End, j1Retried, j2Retried>>

ClaimRefused ==
  /\ ~(runnerEnabled /\ genActive /\ declared /\
       (\E j \in Jobs : StateOf(j) = "pending_due") /\
       ActiveCount < MaxConc /\ leaseSeq < 4)
  /\ UNCHANGED vars

(* ---------------------------------------------------------------------------
   Live lease outcomes
   --------------------------------------------------------------------------- *)

Ack(j) ==
  /\ j \in Jobs
  /\ (StateOf(j) = "leased" /\ SlotOf(j))  (* live lease guard *)
  /\ runnerEnabled
  /\ genActive
  /\ (ClaimGenOf(j) = gen \/ ~Strict)  (* generation fence *)
  /\ SetJState(j, "completed")
  /\ SetJLease(j, 0)
  /\ SetJRun(j, "none")
  /\ SetJDoneGen(j, gen)
  /\ SetJSlot(j, FALSE)
  /\ SetJEnd(j, IF EndOf(j) = "none" THEN "completed" ELSE EndOf(j))
  /\ UNCHANGED <<runnerEnabled, gen, genActive, declared, owner, leaseSeq, fencedOnce,
                 j1ClaimGen, j2ClaimGen, j1Retried, j2Retried>>

Retry(j, due) ==
  /\ j \in Jobs
  /\ StateOf(j) = "leased" /\ SlotOf(j)
  /\ runnerEnabled
  /\ genActive
  /\ ClaimGenOf(j) = gen
  /\ SetJState(j, IF due THEN "pending_due" ELSE "pending_future")
  /\ SetJRetried(j, TRUE)
  /\ SetJLease(j, 0)
  /\ SetJRun(j, "none")
  /\ SetJClaimGen(j, 0)
  /\ SetJDoneGen(j, 0)
  /\ SetJSlot(j, FALSE)  (* release slot on retry *)
  /\ UNCHANGED <<runnerEnabled, gen, genActive, declared, owner, leaseSeq, fencedOnce,
                 j1End, j2End>>

DeadLetter(j) ==
  /\ j \in Jobs
  /\ StateOf(j) = "leased" /\ SlotOf(j)
  /\ runnerEnabled
  /\ genActive
  /\ ClaimGenOf(j) = gen
  /\ SetJState(j, "unknown")  (* unknown outcome freezes dead letter *)
  /\ SetJLease(j, 0)
  /\ SetJRun(j, "none")
  /\ SetJDoneGen(j, 0)
  /\ SetJSlot(j, FALSE)
  /\ SetJEnd(j, IF EndOf(j) = "none" THEN "unknown" ELSE EndOf(j))
  /\ UNCHANGED <<runnerEnabled, gen, genActive, declared, owner, leaseSeq, fencedOnce,
                 j1ClaimGen, j2ClaimGen, j1Retried, j2Retried>>

LeaseExpire(j) ==
  /\ j \in Jobs
  /\ StateOf(j) = "leased"
  /\ SetJState(j, "unknown")  (* lease expiry freezes unknown *)
  /\ SetJLease(j, 0)
  /\ SetJRun(j, "none")
  /\ SetJDoneGen(j, 0)
  /\ SetJSlot(j, FALSE)
  /\ SetJEnd(j, IF EndOf(j) = "none" THEN "expired" ELSE EndOf(j))
  /\ UNCHANGED <<runnerEnabled, gen, genActive, declared, owner, leaseSeq, fencedOnce,
                 j1ClaimGen, j2ClaimGen, j1Retried, j2Retried>>

(* ---------------------------------------------------------------------------
   Generation fencing
   --------------------------------------------------------------------------- *)

ReleaseUnstarted(j) ==
  /\ j \in Jobs
  /\ StateOf(j) = "leased" /\ SlotOf(j)
  /\ ~(runnerEnabled /\ genActive /\ ClaimGenOf(j) = gen)
  /\ SetJState(j, "pending_due")
  /\ SetJLease(j, 0)
  /\ SetJRun(j, "none")
  /\ SetJClaimGen(j, 0)
  /\ SetJDoneGen(j, 0)
  /\ SetJSlot(j, FALSE)
  /\ UNCHANGED <<runnerEnabled, gen, genActive, declared, owner, leaseSeq, fencedOnce,
                 j1End, j2End, j1Retried, j2Retried>>

FencedOutcome(j) ==
  /\ j \in Jobs
  /\ StateOf(j) = "leased" /\ SlotOf(j)
  /\ ~(runnerEnabled /\ genActive /\ ClaimGenOf(j) = gen)
  /\ SetJState(j, "unknown")  (* fenced outcome freezes unknown *)
  /\ SetJLease(j, 0)
  /\ SetJRun(j, "none")
  /\ SetJDoneGen(j, 0)
  /\ SetJSlot(j, FALSE)
  /\ SetJEnd(j, IF EndOf(j) = "none" THEN "fenced" ELSE EndOf(j))
  /\ UNCHANGED <<runnerEnabled, gen, genActive, declared, owner, leaseSeq, fencedOnce,
                 j1ClaimGen, j2ClaimGen, j1Retried, j2Retried>>

StaleOutcome(j) ==
  /\ j \in Jobs
  /\ StateOf(j) /= "none"
  /\ (StateOf(j) /= "leased" \/ ~SlotOf(j))
  /\ UNCHANGED vars

(* ---------------------------------------------------------------------------
   Restart recovery
   --------------------------------------------------------------------------- *)

FencePreviousRuns ==
  /\ ~fencedOnce \/ (\E j \in Jobs : StateOf(j) = "leased" /\ RunOf(j) /= owner)
  /\ j1State' = IF (j1State = "leased" /\ j1Run /= owner) THEN "unknown" ELSE j1State
  /\ j2State' = IF (j2State = "leased" /\ j2Run /= owner) THEN "unknown" ELSE j2State
  /\ j1Lease' = IF (j1State = "leased" /\ j1Run /= owner) THEN 0 ELSE j1Lease
  /\ j2Lease' = IF (j2State = "leased" /\ j2Run /= owner) THEN 0 ELSE j2Lease
  /\ j1Run' = IF (j1State = "leased" /\ j1Run /= owner) THEN "none" ELSE j1Run
  /\ j2Run' = IF (j2State = "leased" /\ j2Run /= owner) THEN "none" ELSE j2Run
  /\ j1ClaimGen' = j1ClaimGen
  /\ j2ClaimGen' = j2ClaimGen
  /\ j1DoneGen' = IF (j1State = "leased" /\ j1Run /= owner) THEN 0 ELSE j1DoneGen
  /\ j2DoneGen' = IF (j2State = "leased" /\ j2Run /= owner) THEN 0 ELSE j2DoneGen
  /\ j1Slot' = IF (j1State = "leased" /\ j1Run /= owner) THEN FALSE ELSE j1Slot
  /\ j2Slot' = IF (j2State = "leased" /\ j2Run /= owner) THEN FALSE ELSE j2Slot
  /\ j1End' = IF (j1State = "leased" /\ j1Run /= owner) /\ j1End = "none" THEN "unknown" ELSE j1End
  /\ j2End' = IF (j2State = "leased" /\ j2Run /= owner) /\ j2End = "none" THEN "unknown" ELSE j2End
  /\ fencedOnce' = TRUE
  /\ UNCHANGED <<runnerEnabled, gen, genActive, declared, owner, leaseSeq,
                 j1Retried, j2Retried>>

Restart ==
  /\ owner /= "m3"
  /\ owner' = IF owner = "m1" THEN "m2" ELSE "m3"  (* restart advances owner *)
  /\ runnerEnabled' = FALSE
  /\ genActive' = FALSE
  /\ declared' = FALSE
  /\ fencedOnce' = FALSE
  /\ j1Slot' = FALSE
  /\ j2Slot' = FALSE
  /\ UNCHANGED <<gen, leaseSeq,
                 j1State, j2State, j1Lease, j2Lease, j1Run, j2Run,
                 j1ClaimGen, j2ClaimGen, j1DoneGen, j2DoneGen, j1End, j2End,
                 j1Retried, j2Retried>>

(* ---------------------------------------------------------------------------
   Next
   --------------------------------------------------------------------------- *)

Next ==
  \/ EnableRunner
  \/ DisableRunner
  \/ EnableExtension
  \/ DisableExtension
  \/ DeclareQueue
  \/ (\E j \in Jobs : Enqueue(j, TRUE))
  \/ (\E j \in Jobs : Enqueue(j, FALSE))
  \/ (\E j \in Jobs : ClockAdvance(j))
  \/ (\E j \in Jobs : Claim(j))
  \/ ClaimRefused
  \/ (\E j \in Jobs : Ack(j))
  \/ (\E j \in Jobs : Retry(j, TRUE))
  \/ (\E j \in Jobs : Retry(j, FALSE))
  \/ (\E j \in Jobs : DeadLetter(j))
  \/ (\E j \in Jobs : LeaseExpire(j))
  \/ (\E j \in Jobs : ReleaseUnstarted(j))
  \/ (\E j \in Jobs : FencedOutcome(j))
  \/ (\E j \in Jobs : StaleOutcome(j))
  \/ FencePreviousRuns
  \/ Restart

(* Happy-path graph: lifecycle, due enqueue, claim, ack, stale no-op and
   restart. Refusal keeps every state live so deadlock checking stays on. *)
NormalNext ==
  \/ EnableRunner
  \/ EnableExtension
  \/ DeclareQueue
  \/ (\E j \in Jobs : Enqueue(j, TRUE))
  \/ (\E j \in Jobs : Claim(j))
  \/ ClaimRefused
  \/ (\E j \in Jobs : Ack(j))
  \/ (\E j \in Jobs : StaleOutcome(j))
  \/ Restart

Spec == Init /\ [][Next]_vars

(* ---------------------------------------------------------------------------
   Safety invariants (AllSafe)
   --------------------------------------------------------------------------- *)

I1_ConcurrencyBound ==
  ActiveCount <= MaxConc

I2_UniqueLease ==
  /\ (j1State = "leased") <=> (j1Lease /= 0 /\ j1Run /= "none")
  /\ (j2State = "leased") <=> (j2Lease /= 0 /\ j2Run /= "none")
  /\ (j1State /= "leased") => (j1Lease = 0 /\ j1Run = "none" /\ ~j1Slot)
  /\ (j2State /= "leased") => (j2Lease = 0 /\ j2Run = "none" /\ ~j2Slot)
  /\ (j1Slot => (j1State = "leased" /\ j1Run = owner))
  /\ (j2Slot => (j2State = "leased" /\ j2Run = owner))
  /\ (j1State = "leased" => j1ClaimGen > 0)
  /\ (j2State = "leased" => j2ClaimGen > 0)
  /\ ((j1State = "leased" /\ j2State = "leased") => (j1Lease /= j2Lease))

I3_TerminalIrreversible ==
  /\ (j1End = "completed") => (j1State = "completed")
  /\ (j2End = "completed") => (j2State = "completed")
  /\ (j1End = "unknown") => (j1State = "unknown")
  /\ (j2End = "unknown") => (j2State = "unknown")

I4_GenerationFence ==
  /\ ((j1State = "completed" /\ j1ClaimGen > 0) => (j1DoneGen = j1ClaimGen /\ j1DoneGen > 0))
  /\ ((j2State = "completed" /\ j2ClaimGen > 0) => (j2DoneGen = j2ClaimGen /\ j2DoneGen > 0))
  /\ (j1End = "fenced") => (j1State = "unknown" /\ ~j1Slot)
  /\ (j2End = "fenced") => (j2State = "unknown" /\ ~j2Slot)

I5_RestartRecovery ==
  fencedOnce => (\A j \in Jobs : (StateOf(j) = "leased" => (RunOf(j) = owner /\ SlotOf(j))))

I6_LeaseExpiryNoReplay ==
  /\ (j1End = "expired") => (j1State = "unknown" /\ ~j1Slot)
  /\ (j2End = "expired") => (j2State = "unknown" /\ ~j2Slot)

AllSafe ==
  /\ I1_ConcurrencyBound
  /\ I2_UniqueLease
  /\ I3_TerminalIrreversible
  /\ I4_GenerationFence
  /\ I5_RestartRecovery
  /\ I6_LeaseExpiryNoReplay

(* ---------------------------------------------------------------------------
   Reachability probes (negated targets; TLC finds the shortest witness)
   --------------------------------------------------------------------------- *)

ProbeQueued == ~(j1State = "pending_due")
ProbeClaimed == ~(j1State = "leased" /\ j1Slot /\ j1Run = "m1" /\ j1ClaimGen = 1)
ProbeAcked == ~(j1State = "completed" /\ j1End = "completed" /\ ~j1Slot)
ProbeRetried == ~(j1State = "pending_future" /\ j1End = "none" /\ j1Retried)
ProbeRetriedDue == ~(j1State = "pending_due" /\ j1End = "none" /\ j1Retried)
ProbeDeadLettered == ~(j1State = "unknown" /\ j1End = "unknown")
ProbeExpired == ~(j1State = "unknown" /\ j1End = "expired")
ProbeFenced == ~(j1State = "unknown" /\ j1End = "fenced")
ProbeRestartFenced == ~(owner = "m2" /\ fencedOnce /\ j1State = "unknown" /\ j1End = "unknown")

=============================================================================
