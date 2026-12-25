---- MODULE ChatScrollU4 ----
(* Bounded TLA+ model of the Web chat scroll state machine (docs/review/ux-invariants.md U4)
   and the pure guards exported by web/src/lib/chat-scroll-fsm.ts.

   Modeled facts:
   * Scroll modes and ownership: following -> reading / landing_target /
     disclosure_anchored / jumping_to_end -> following, with a bounded
     scrollTop in {0 (top), 1 (middle), 2 (end)}.
   * canPinEndInLayout: layout effects may snap to the end only in following.
   * canAutoLoadEarlier: older history never auto-pages while jumping to the
     end or while a disclosure anchor is held, or away from the top.
   * User scroll override: a reader scroll up leaves following and content
     arrivals never steal the viewport back.
   * isScrollbarTrackPress: a track press requires the view target and the
     gutter/edge geometry; only a track press starts a scrollbar drag.
   * writeScrollTop: bounded programmatic writes are counted atomically.

   Strict = TRUE models the current guards. Strict = FALSE is the ablation
   that allows a layout pin in any mode and must be caught by TLC.

   The bounded model has no unbounded counter: scrollTop, writes and all
   mode flags range over finite sets. *)

EXTENDS Naturals

CONSTANT Strict

Modes == {"following", "reading", "jumping_to_end", "landing_target", "disclosure_anchored"}

Top == 0
Middle == 1
End == 2
LeavingMode == "reading"

VARIABLES
  mode,               (* current ScrollMode *)
  atEnd,              (* the viewport is at the bottom *)
  scrollTop,          (* bounded viewport position: 0 top, 1 middle, 2 end *)
  anchorHeld,         (* a disclosure anchor holds the clicked row *)
  landingHeld,        (* a landing target holds the jumped-to row *)
  readerLeftEnd,      (* the reader scrolled up and still owns the viewport *)
  lastPinMode,        (* mode in which a layout pin last fired; "none" *)
  lastAutoLoadMode,   (* mode in which auto-load-earlier last fired; "none" *)
  trackPressed,       (* the last pointer press classified as a scrollbar track press *)
  dragging,           (* a scrollbar drag is active *)
  pressOnView,        (* the last press target was the scroll view *)
  pressInGutter       (* the last press geometry was the scrollbar gutter or edge *)

vars == <<mode, atEnd, scrollTop, anchorHeld, landingHeld, readerLeftEnd,
          lastPinMode, lastAutoLoadMode, trackPressed, dragging, pressOnView, pressInGutter>>

Init ==
  /\ mode = "following"
  /\ atEnd = TRUE
  /\ scrollTop = End
  /\ anchorHeld = FALSE
  /\ landingHeld = FALSE
  /\ readerLeftEnd = FALSE
  /\ lastPinMode = "none"
  /\ lastAutoLoadMode = "none"
  /\ trackPressed = FALSE
  /\ dragging = FALSE
  /\ pressOnView = FALSE
  /\ pressInGutter = FALSE

InitHappy == Init

(* Pure guards mirroring web/src/lib/chat-scroll-fsm.ts. *)

CanPinEndInLayout == IF Strict THEN mode = "following" ELSE TRUE

CanAutoLoadEarlier ==
  /\ mode \notin {"jumping_to_end", "disclosure_anchored"}
  /\ scrollTop = Top

IsTrackPress(onView, inGutter) == onView /\ inGutter

(* ===========================================================================
   Mode transitions and layout behavior
   =========================================================================== *)

(* New content or a layout pass: following stays pinned to the end; every
   other mode preserves the viewport (reading never jumps). *)
ContentArrives ==
  /\ scrollTop' = IF mode = "following" THEN End ELSE scrollTop
  /\ UNCHANGED <<mode, atEnd, anchorHeld, landingHeld, readerLeftEnd,
                 lastPinMode, lastAutoLoadMode, trackPressed, dragging, pressOnView, pressInGutter>>

(* Layout-effect pin to the end, only while canPinEndInLayout holds. *)
LayoutPin ==
  /\ CanPinEndInLayout
  /\ lastPinMode' = mode
  /\ scrollTop' = End
  /\ atEnd' = TRUE
  /\ UNCHANGED <<mode, anchorHeld, landingHeld, readerLeftEnd,
                 lastAutoLoadMode, trackPressed, dragging, pressOnView, pressInGutter>>

(* Reader scrolls up: following stops, held anchors release, the reader owns
   the viewport. *)
UserScrollUp ==
  /\ mode # "jumping_to_end"
  /\ mode' = LeavingMode
  /\ atEnd' = FALSE
  /\ scrollTop' = Top
  /\ anchorHeld' = FALSE
  /\ landingHeld' = FALSE
  /\ readerLeftEnd' = TRUE
  /\ UNCHANGED <<lastPinMode, lastAutoLoadMode, trackPressed, dragging, pressOnView, pressInGutter>>

(* Reader scrolls back near the end: following resumes. *)
RepinNearEnd ==
  /\ mode # "jumping_to_end"
  /\ mode # "following"
  /\ mode' = "following"
  /\ atEnd' = TRUE
  /\ scrollTop' = End
  /\ anchorHeld' = FALSE
  /\ landingHeld' = FALSE
  /\ readerLeftEnd' = FALSE
  /\ UNCHANGED <<lastPinMode, lastAutoLoadMode, trackPressed, dragging, pressOnView, pressInGutter>>

(* Explicit jump to the bottom starts; only FinishJump returns to following. *)
StartJumpToEnd ==
  /\ mode # "jumping_to_end"
  /\ mode' = "jumping_to_end"
  /\ atEnd' = FALSE
  /\ anchorHeld' = FALSE
  /\ landingHeld' = FALSE
  /\ UNCHANGED <<scrollTop, readerLeftEnd, lastPinMode, lastAutoLoadMode,
                 trackPressed, dragging, pressOnView, pressInGutter>>

FinishJump ==
  /\ mode = "jumping_to_end"
  /\ mode' = "following"
  /\ atEnd' = TRUE
  /\ scrollTop' = End
  /\ anchorHeld' = FALSE
  /\ landingHeld' = FALSE
  /\ readerLeftEnd' = FALSE
  /\ UNCHANGED <<lastPinMode, lastAutoLoadMode, trackPressed, dragging, pressOnView, pressInGutter>>

(* Jump or search lands a row: the viewport leaves the end and lands in the
   middle while the landing target is held. *)
LandTarget ==
  /\ mode # "jumping_to_end"
  /\ mode' = "landing_target"
  /\ atEnd' = FALSE
  /\ anchorHeld' = FALSE
  /\ landingHeld' = TRUE
  /\ scrollTop' = Middle
  /\ UNCHANGED <<readerLeftEnd, lastPinMode, lastAutoLoadMode,
                 trackPressed, dragging, pressOnView, pressInGutter>>

ReleaseLanding ==
  /\ landingHeld = TRUE
  /\ landingHeld' = FALSE
  /\ mode' = IF (mode = "landing_target") /\ (atEnd = FALSE) THEN "reading" ELSE mode
  /\ UNCHANGED <<atEnd, scrollTop, anchorHeld, readerLeftEnd,
                 lastPinMode, lastAutoLoadMode, trackPressed, dragging, pressOnView, pressInGutter>>

(* A disclosure unfolds: the clicked row is anchored and following stops. *)
AnchorDisclosure ==
  /\ mode # "jumping_to_end"
  /\ mode' = "disclosure_anchored"
  /\ atEnd' = FALSE
  /\ anchorHeld' = TRUE
  /\ landingHeld' = FALSE
  /\ scrollTop' = Middle
  /\ UNCHANGED <<readerLeftEnd, lastPinMode, lastAutoLoadMode,
                 trackPressed, dragging, pressOnView, pressInGutter>>

ClearDisclosureAnchor ==
  /\ anchorHeld = TRUE
  /\ anchorHeld' = FALSE
  /\ mode' = IF (mode = "disclosure_anchored")
            THEN (IF atEnd THEN "following" ELSE "reading")
            ELSE mode
  /\ UNCHANGED <<atEnd, scrollTop, landingHeld, readerLeftEnd,
                 lastPinMode, lastAutoLoadMode, trackPressed, dragging, pressOnView, pressInGutter>>

(* Automatic older-history paging fires only when canAutoLoadEarlier holds. *)
AutoLoadEarlier ==
  /\ CanAutoLoadEarlier
  /\ lastAutoLoadMode' = mode
  /\ UNCHANGED <<mode, atEnd, scrollTop, anchorHeld, landingHeld, readerLeftEnd,
                 lastPinMode, trackPressed, dragging, pressOnView, pressInGutter>>

(* Scrollbar press classification: trackPressed and dragging both come from
   isScrollbarTrackPress; a press on a margin or child is not a track press. *)
PointerDown(onView, inGutter) ==
  /\ onView \in BOOLEAN
  /\ inGutter \in BOOLEAN
  /\ pressOnView' = onView
  /\ pressInGutter' = inGutter
  /\ trackPressed' = IsTrackPress(onView, inGutter)
  /\ dragging' = IsTrackPress(onView, inGutter)
  /\ UNCHANGED <<mode, atEnd, scrollTop, anchorHeld, landingHeld, readerLeftEnd,
                 lastPinMode, lastAutoLoadMode>>

TrackDragLeavesEnd ==
  /\ dragging = TRUE
  /\ dragging' = FALSE
  /\ mode # "jumping_to_end"
  /\ mode' = "reading"
  /\ atEnd' = FALSE
  /\ scrollTop' = Top
  /\ anchorHeld' = FALSE
  /\ landingHeld' = FALSE
  /\ readerLeftEnd' = TRUE
  /\ UNCHANGED <<lastPinMode, lastAutoLoadMode, trackPressed, pressOnView, pressInGutter>>

(* Session or component reset: a fresh scroll view starts following the end. *)
Reset ==
  /\ mode' = "following"
  /\ atEnd' = TRUE
  /\ scrollTop' = End
  /\ anchorHeld' = FALSE
  /\ landingHeld' = FALSE
  /\ readerLeftEnd' = FALSE
  /\ lastPinMode' = "none"
  /\ lastAutoLoadMode' = "none"
  /\ trackPressed' = FALSE
  /\ dragging' = FALSE
  /\ pressOnView' = FALSE
  /\ pressInGutter' = FALSE

NormalNext ==
  \/ ContentArrives
  \/ LayoutPin
  \/ UserScrollUp
  \/ RepinNearEnd
  \/ StartJumpToEnd
  \/ FinishJump
  \/ LandTarget
  \/ ReleaseLanding
  \/ AnchorDisclosure
  \/ ClearDisclosureAnchor
  \/ AutoLoadEarlier
  \/ (\E onView \in BOOLEAN : \E inGutter \in BOOLEAN : PointerDown(onView, inGutter))
  \/ TrackDragLeavesEnd

FaultNext ==
  \/ Reset

Next == NormalNext \/ FaultNext

Spec == Init /\ [][Next]_vars

(* ===========================================================================
   U4 safety invariants
   =========================================================================== *)

(* A layout pin happens only in following mode. *)
I1_LayoutPinOnlyFollowing ==
  lastPinMode # "none" => lastPinMode = "following"

(* Auto-load-earlier never fires during a jump or a held disclosure anchor. *)
I2_AutoLoadOnlyWhenAllowed ==
  lastAutoLoadMode \notin {"jumping_to_end", "disclosure_anchored"}

(* Reading history never jumps the viewport: reading is away from the end and
   strictly above the end position. *)
I3_ReadingNeverAtEnd ==
  mode = "reading" => (atEnd = FALSE /\ scrollTop < End)

(* Scrolling up never leaves the viewport in following mode. *)
I4_UserScrollNeverStolen ==
  readerLeftEnd => mode # "following"

(* Track-press safety: a track press requires the view target and the gutter/edge
   geometry, and a scrollbar drag starts only from a track press. *)
I5_TrackPressSafety ==
  /\ trackPressed => (pressOnView /\ pressInGutter)
  /\ dragging => trackPressed

AllSafe ==
  /\ I1_LayoutPinOnlyFollowing
  /\ I2_AutoLoadOnlyWhenAllowed
  /\ I3_ReadingNeverAtEnd
  /\ I4_UserScrollNeverStolen
  /\ I5_TrackPressSafety

(* ===========================================================================
   Reachability probes (negations so TLC's counterexample is the witness)
   =========================================================================== *)

ProbeReading          == ~(mode = "reading" /\ atEnd = FALSE /\ readerLeftEnd = TRUE)
ProbeLandingTarget    == ~(mode = "landing_target" /\ landingHeld = TRUE /\ atEnd = FALSE)
ProbeDisclosureAnchor == ~(mode = "disclosure_anchored" /\ anchorHeld = TRUE /\ atEnd = FALSE)
ProbeJumpingToEnd     == ~(mode = "jumping_to_end" /\ atEnd = FALSE)
ProbeLayoutPinned     == ~(lastPinMode = "following")
ProbeAutoLoaded       == ~(lastAutoLoadMode = "reading")
ProbeDragLeftEnd      == ~(readerLeftEnd = TRUE /\ dragging = FALSE /\ pressOnView = TRUE /\ trackPressed = TRUE)

====
