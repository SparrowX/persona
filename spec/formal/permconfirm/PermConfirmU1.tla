---- MODULE PermConfirmU1 ----
(* Bounded TLA+ model of the permconfirm U1 invariant (docs/review/ux-invariants.md):
   "What you see is what you approve."

   The model covers the bounded core state machine of server/internal/assistant/task/permconfirm:

   * Plan confirmation: a fresh preview carries revision `rev`; the owner sees it
     (`viewedRev`), submits a review that names a revision (`submittedRev`), and
     ConfirmPlanTasks applies it (`keptRev`, `keptConfirm`) before the start guard
     validates it (`started`). A stale, missing, unknown or mismatched revision,
     an unconfirmed unverified row and an unsupported row are refused without
     changing the applied state (SubmitRefused / StartRefused).
   * Owner decision grant: BuildExecutionOffer derives `offerRev`; an owner card
     press verifies the revision and mode and records one grant (`records`,
     `grantRev`, `grantMode`, `grantByDefault`); a replayed answer never records a
     second grant and never replays a different mode; a continuation start checks
     the recorded grant against the current revision (`grantStarted`).

   StrictRev = TRUE models the current Go guards. StrictRev = FALSE is the
   ablation that switches the revision checks off and must be caught by TLC.

   Revisions are abstracted to 1 (first fresh preview) and 2 (after Drift).
   Submitted revisions add 0 (missing) and 3 (unknown or mismatched). There is no
   unbounded counter: `records` can only grow from 0 to 1 under the guards. *)

EXTENDS Naturals, TLC

CONSTANTS StrictRev

SubRevs  == 0..3
Revs     == 1..2
KeptRevs == 0..2
Modes    == {"default", "bypass"}

VARIABLES
  rev,                (* current fresh preview revision: 1..2 *)
  reason,             (* "" | "unverified" | "unsupported" *)
  viewedRev,          (* revision the owner was shown: 0..2 *)
  submittedRev,       (* revision in the owner's submitted review: 0..3 *)
  submittedConfirm,   (* the owner confirmed the unverified row *)
  applyRev,           (* fresh revision observed when the review was applied: 0..2 *)
  keptRev,            (* revision applied to the task: 0..2 *)
  keptConfirm,        (* the applied row is owner_confirmed *)
  started,            (* the task started from the applied confirmation *)
  offerRev,           (* current execution-offer revision: 0..2 *)
  records,            (* recorded execution decisions: 0..1 *)
  grantRev,           (* revision recorded on the decision grant: 0..2 *)
  recordedAtRev,      (* fresh revision when the decision was recorded: 0..2 *)
  grantMode,          (* recorded execution mode: "" | "default" | "bypass" *)
  grantByDefault,     (* the recorded grant was taken by default (must be FALSE) *)
  grantStarted        (* a continuation started from the recorded grant *)

vars == <<rev, reason, viewedRev, submittedRev, submittedConfirm,
          applyRev, keptRev, keptConfirm, started,
          offerRev, records, grantRev, recordedAtRev, grantMode, grantByDefault, grantStarted>>

Init ==
  /\ rev = 1
  /\ reason \in {"", "unverified", "unsupported"}
  /\ viewedRev = 0
  /\ submittedRev = 0
  /\ submittedConfirm = FALSE
  /\ applyRev = 0
  /\ keptRev = 0
  /\ keptConfirm = FALSE
  /\ started = FALSE
  /\ offerRev = 0
  /\ records = 0
  /\ grantRev = 0
  /\ recordedAtRev = 0
  /\ grantMode = ""
  /\ grantByDefault = FALSE
  /\ grantStarted = FALSE

(* The normal gate models the happy path of a ready row. *)
InitHappy == Init /\ reason = ""

(* Revision gates bypassed by the ablation StrictRev = FALSE. *)
ApplyRevisionOK == IF StrictRev THEN submittedRev = rev ELSE TRUE
StartRevisionOK == IF StrictRev THEN keptRev = rev ELSE TRUE
GrantStartRevisionOK == IF StrictRev THEN grantRev = rev ELSE TRUE

StartRowOK == reason # "unverified" \/ keptConfirm

(* ===========================================================================
   Plan confirmation (BuildPlanReview -> CheckConfirmedReview ->
   ConfirmPlanTasks -> CheckStartPreconditions -> ValidateTaskPermissionStart)
   =========================================================================== *)

Preview ==
  /\ viewedRev # rev
  /\ viewedRev' = rev
  /\ UNCHANGED <<rev, reason, submittedRev, submittedConfirm, applyRev, keptRev, keptConfirm, started,
                 offerRev, records, grantRev, recordedAtRev, grantMode, grantByDefault, grantStarted>>

(* The target or settings moved: the fresh preview revision advances to 2 and
   an existing offer revision advances with it. *)
Drift ==
  /\ rev = 1
  /\ started = FALSE
  /\ grantStarted = FALSE
  /\ rev' = 2
  /\ offerRev' = IF offerRev = 0 THEN 0 ELSE 2
  /\ UNCHANGED <<reason, viewedRev, submittedRev, submittedConfirm, applyRev, keptRev, keptConfirm, started,
                 records, grantRev, recordedAtRev, grantMode, grantByDefault, grantStarted>>

SubmitAccepted(s, c) ==
  /\ s \in SubRevs /\ c \in {TRUE, FALSE}
  /\ s = rev
  /\ \/ reason = ""
     \/ reason = "unverified" /\ c
  /\ started = FALSE
  /\ submittedRev' = s
  /\ submittedConfirm' = (reason = "unverified" /\ c)
  /\ UNCHANGED <<rev, reason, viewedRev, applyRev, keptRev, keptConfirm, started,
                 offerRev, records, grantRev, recordedAtRev, grantMode, grantByDefault, grantStarted>>

SubmitRefused(s, c) ==
  /\ s \in SubRevs /\ c \in {TRUE, FALSE}
  /\ \/ s # rev
     \/ reason = "unsupported"
     \/ reason = "unverified" /\ ~c
  /\ started = FALSE
  /\ submittedRev' = s
  /\ submittedConfirm' = IF reason = "unverified" THEN c ELSE FALSE
  /\ UNCHANGED <<rev, reason, viewedRev, applyRev, keptRev, keptConfirm, started,
                 offerRev, records, grantRev, recordedAtRev, grantMode, grantByDefault, grantStarted>>

Apply ==
  /\ started = FALSE
  /\ ApplyRevisionOK
  /\ \/ reason = ""
     \/ reason = "unverified" /\ submittedConfirm
  /\ keptRev' = submittedRev
  /\ applyRev' = rev
  /\ keptConfirm' = (reason = "unverified" /\ submittedConfirm)
  /\ UNCHANGED <<rev, reason, viewedRev, submittedRev, submittedConfirm, started,
                 offerRev, records, grantRev, recordedAtRev, grantMode, grantByDefault, grantStarted>>

StartPass ==
  /\ started = FALSE
  /\ keptRev # 0
  /\ StartRevisionOK
  /\ StartRowOK
  /\ started' = TRUE
  /\ UNCHANGED <<rev, reason, viewedRev, submittedRev, submittedConfirm, applyRev, keptRev, keptConfirm,
                 offerRev, records, grantRev, recordedAtRev, grantMode, grantByDefault, grantStarted>>

StartRefused ==
  /\ started = FALSE
  /\ ~(keptRev # 0 /\ StartRevisionOK /\ StartRowOK)
  /\ UNCHANGED vars

(* ===========================================================================
   Owner decision grant (BuildExecutionOffer -> CheckExecutionMode ->
   ApplyDecisionProvenance -> CheckReplayExecutionMode -> ValidateExecutionGrant)
   =========================================================================== *)

Offer ==
  /\ offerRev = 0
  /\ grantStarted = FALSE
  /\ offerRev' = rev
  /\ UNCHANGED <<rev, reason, viewedRev, submittedRev, submittedConfirm, applyRev, keptRev, keptConfirm, started,
                 records, grantRev, recordedAtRev, grantMode, grantByDefault, grantStarted>>

(* An answer whose revision is unknown, missing or stale is refused without
   recording anything. *)
AnswerStale(s) ==
  /\ s \in SubRevs
  /\ offerRev # 0
  /\ ~(s = offerRev /\ offerRev = rev)
  /\ records = 0
  /\ grantStarted = FALSE
  /\ UNCHANGED vars

(* An answer taken by default (never the owner's own press) is refused. *)
AnswerDefault ==
  /\ offerRev # 0
  /\ records = 0
  /\ grantStarted = FALSE
  /\ UNCHANGED vars

(* An answer on an option that does not grant execution, or in a mode the offer
   does not allow, is refused. *)
AnswerInvalid ==
  /\ offerRev # 0
  /\ records = 0
  /\ grantStarted = FALSE
  /\ UNCHANGED vars

(* The owner's press verifies the displayed revision and mode and records the
   one decision grant. *)
RecordGrant(s, m, d) ==
  /\ s \in SubRevs /\ m \in Modes /\ d \in {TRUE, FALSE}
  /\ reason = ""
  /\ offerRev # 0
  /\ s = offerRev /\ offerRev = rev
  /\ records = 0
  /\ d = FALSE
  /\ grantStarted = FALSE
  /\ records' = records + 1
  /\ grantRev' = s
  /\ recordedAtRev' = rev
  /\ grantMode' = m
  /\ grantByDefault' = d
  /\ UNCHANGED <<rev, reason, viewedRev, submittedRev, submittedConfirm, applyRev, keptRev, keptConfirm, started,
                 offerRev, grantStarted>>

(* Replaying the recorded answer with the same mode is idempotent: no second
   grant is recorded. *)
ReplaySame(m) ==
  /\ m \in Modes
  /\ records = 1
  /\ m = grantMode
  /\ grantStarted = FALSE
  /\ UNCHANGED vars

(* Replaying the recorded answer with another mode is refused. *)
ReplayMismatch(m) ==
  /\ m \in Modes
  /\ records = 1
  /\ m # grantMode
  /\ grantStarted = FALSE
  /\ UNCHANGED vars

GrantStartPass ==
  /\ grantStarted = FALSE
  /\ records = 1
  /\ GrantStartRevisionOK
  /\ grantByDefault = FALSE
  /\ grantMode # ""
  /\ grantStarted' = TRUE
  /\ UNCHANGED <<rev, reason, viewedRev, submittedRev, submittedConfirm, applyRev, keptRev, keptConfirm, started,
                 offerRev, records, grantRev, recordedAtRev, grantMode, grantByDefault>>

GrantStartRefused ==
  /\ grantStarted = FALSE
  /\ ~(records = 1 /\ GrantStartRevisionOK /\ grantByDefault = FALSE /\ grantMode # "")
  /\ UNCHANGED vars

(* Both lifecycles finished: a real exit so the deadlock gate reports no
   unintended terminal. *)
Finish ==
  /\ started = TRUE
  /\ grantStarted = TRUE
  /\ UNCHANGED vars

NormalNext ==
  \/ Preview
  \/ (\E s \in SubRevs : \E c \in {TRUE, FALSE} : SubmitAccepted(s, c))
  \/ Apply
  \/ StartPass
  \/ Offer
  \/ (\E s \in SubRevs : \E m \in Modes : \E d \in {TRUE, FALSE} : RecordGrant(s, m, d))
  \/ (\E m \in Modes : ReplaySame(m))
  \/ GrantStartPass
  \/ Finish

FaultNext ==
  \/ Drift
  \/ (\E s \in SubRevs : \E c \in {TRUE, FALSE} : SubmitRefused(s, c))
  \/ StartRefused
  \/ (\E s \in SubRevs : AnswerStale(s))
  \/ AnswerDefault
  \/ AnswerInvalid
  \/ (\E m \in Modes : ReplayMismatch(m))
  \/ GrantStartRefused

Next == NormalNext \/ FaultNext

Spec == Init /\ [][Next]_vars

(* ===========================================================================
   U1 safety invariants
   =========================================================================== *)

(* What was applied equals what the review approved: ConfirmPlanTasks only
   applies the revision that was current when the owner's review was checked. *)
I1_AppliedMatchesApproved ==
  keptRev # 0 => keptRev = applyRev

(* A started task matches the current preview revision and its confirmation:
   the start guard refuses a missing or stale revision. *)
I2_StartedMatchesCurrentPreview ==
  started =>
    /\ keptRev # 0
    /\ keptRev = rev
    /\ keptConfirm = (reason = "unverified")

(* An unverified row is applied only after the owner's explicit confirmation. *)
I3_ConfirmedUnverifiedApplied ==
  (keptRev # 0 /\ reason = "unverified") => keptConfirm

(* A row blocked as unsupported is never applied. *)
I4_NoUnsupportedApplied ==
  keptRev # 0 => reason # "unsupported"

(* A single decision is recorded once. *)
I5_SingleDecisionRecorded ==
  records <= 1

(* The recorded grant carries the revision and mode that were current at the
   owner's press, and was never taken by default. *)
I6_GrantRecordedAtRevision ==
  records >= 1 =>
    /\ grantRev # 0
    /\ grantRev = recordedAtRev
    /\ grantMode # ""
    /\ grantByDefault = FALSE

(* A continuation starts only from a recorded grant matching the current
   revision and never by default. *)
I7_GrantStartMatchesRecorded ==
  grantStarted =>
    /\ records >= 1
    /\ grantRev = rev
    /\ grantMode # ""
    /\ grantByDefault = FALSE

AllSafe ==
  /\ I1_AppliedMatchesApproved
  /\ I2_StartedMatchesCurrentPreview
  /\ I3_ConfirmedUnverifiedApplied
  /\ I4_NoUnsupportedApplied
  /\ I5_SingleDecisionRecorded
  /\ I6_GrantRecordedAtRevision
  /\ I7_GrantStartMatchesRecorded

(* ===========================================================================
   Reachability probes (each is the negation of a target state, so TLC's
   counterexample is the witness the independent graph check replays)
   =========================================================================== *)

ProbeReadyStarted        == ~(started = TRUE /\ reason = "" /\ keptRev = 1)
ProbeConfirmedStarted    == ~(started = TRUE /\ reason = "unverified" /\ keptConfirm = TRUE)
ProbeUnknownRefusal      == ~(submittedRev = 3)
ProbeDriftedRecovered    == ~(started = TRUE /\ keptRev = 2)
ProbeRecordedGrant       == ~(records = 1 /\ grantRev = 1 /\ grantMode = "default")
ProbeStaleGrantAfterDrift == ~(records = 1 /\ rev = 2 /\ grantRev = 1)
ProbeGrantStarted        == ~(grantStarted = TRUE /\ grantRev = 1)

====
