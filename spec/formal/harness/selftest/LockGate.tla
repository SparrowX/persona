------------------------------ MODULE LockGate ------------------------------
EXTENDS Naturals

CONSTANT Strict

VARIABLES gate, holder

vars == <<gate, holder>>

Init ==
  /\ gate = "open"
  /\ holder = 0

Acquire ==
  /\ gate = "open"
  /\ gate' = "locked"
  /\ holder' = IF Strict THEN 1 ELSE 0

Release ==
  /\ gate = "locked"
  /\ gate' = "open"
  /\ holder' = 0

Next ==
  \/ Acquire
  \/ Release

I1_Exclusive == (gate = "locked") => (holder = 1)
I2_OpenFree == (gate = "open") => (holder = 0)
AllSafe == I1_Exclusive /\ I2_OpenFree

ProbeLocked == ~(gate = "locked")

=============================================================================
