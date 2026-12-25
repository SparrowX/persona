---- MODULE EventBus ----
(* Bounded TLA+ model of the durable subscription lifecycle in
   server/internal/extmgr/eventbus/bus.go and store.go.

   The model covers:
     - startup recording: SubscribeStart, PublishStarting into a bounded
       starting buffer, StartupLoadRestore (restore + rebuildGap +
       capacity-shrink overflow), StartupDrainAndCommit (drainLocked evicting
       older pending on startup overflow, contiguous dropped range, buffered
       append into the active queue) and StartupAbort;
     - active durable enqueue and bounded overflow (appendLocked): the
       in-flight head occupies one queue slot, is never evicted, and a
       capacity-1 queue with an in-flight head overflows the new event itself;
     - worker delivery order (nextDelivery): retry in-flight first, then a
       ready gap, then promote the oldest pending event; dispatch-time guard
       and generation fencing (bus.go run/generationAllowed) before notify;
       NotifyAck, NotifyRetry, GuardOrStaleDrop, DeliverGapStart and
       DeliverGapAck (including partial ackGap after concurrent overflow
       widened the gap);
     - durable persistence under Store.Save (state() snapshot) and restart
       recovery across Close (clearInflight) and a new bus subscribing from
       the persisted snapshot (restore + rebuildGap, preserving a restored
       in-flight head below floor before the gap that follows it).

   Generation timing follows bus.go:783-817 and 864-879. The worker promotes
   the head and runs guard/generationAllowed before calling notify. When the
   observed current generation is nonzero and the subscription is unbound
   (gen = 0), the dispatch adopts it (gen' = cur_gen); a different nonzero
   generation is stale. Once notify is in flight, ack commits without
   re-checking generation (a SetGeneration while notify is in flight does not
   undo an authorized dispatch), while a failed notify re-enters dispatch and
   re-checks guard/generationAllowed before retrying.

   Bounds: capacity in {1, 2} (CAP = 2), sequence numbers assigned in
   1..MAX_SEQ = 5 (next_seq in 0..NEXT_MAX = 6), generations in {0, 1, 2}, and
   a seeded legacy snapshot may hold up to STORE_CAP = 3 pending events so
   capacity-shrink overflow on restore is reachable. Topic lists are
   abstracted away because they do not affect ordering, capacity or gap
   bookkeeping; one matching host topic is assumed for every subscription.

   StrictInflight = TRUE models appendLocked subtracting the in-flight slot
   from the queue limit. Setting it FALSE is the ablation: overflow can grow
   pending past the capacity bound and violates AllSafe (I1). *)

EXTENDS Naturals, Sequences, TLC

CONSTANTS StrictInflight

CAP       == 2
MAX_SEQ   == 5
NEXT_MAX  == MAX_SEQ + 1
STORE_CAP == 3
CapacityToks == {1, 2}
GENS      == {0, 1, 2}
Phases    == {"idle", "starting", "active", "closed"}

VARIABLES
  phase, origin, capacity, restored, start_len, start_dropped,
  pending, inflight, delivered, floor, gap_from, gap_to, next_seq,
  gap_deliv_to, gen, cur_gen, activate,
  inflight_guard, last_ack_gen, dropped_seq, stale_drop, disp_cur_gen,
  store_present, store_next, store_delivered, store_floor, store_pending

vars == <<phase, origin, capacity, restored, start_len, start_dropped,
          pending, inflight, delivered, floor, gap_from, gap_to, next_seq,
          gap_deliv_to, gen, cur_gen, activate,
          inflight_guard, last_ack_gen, dropped_seq, stale_drop, disp_cur_gen,
          store_present, store_next, store_delivered, store_floor, store_pending>>

(* ---------------------------------------------------------------------------
   Pure helpers matching bus.go line by line
   --------------------------------------------------------------------------- *)

MaxNat(a, b) == IF a > b THEN a ELSE b

EmptySeq == <<>>

SeqContains(seq, x) == \E i \in 1..Len(seq) : seq[i] = x

(* recordDropLocked: advance floor and widen the unreported gap. *)
RecordDrop(fl, gf, gt, sq) ==
  LET nf  == IF sq > fl THEN sq ELSE fl
      ngf == IF gf = 0 THEN sq ELSE IF sq < gf THEN sq ELSE gf
      base == IF gf = 0 THEN nf ELSE gt
      t1  == IF sq > base THEN sq ELSE base
      ngt == IF nf > t1 THEN nf ELSE t1
  IN <<nf, ngf, ngt>>

(* recordDropRangeLocked: advance floor and widen the gap for [from, to]. *)
RecordDropRange(fl, gf, gt, from, to) ==
  LET nf  == IF to > fl THEN to ELSE fl
      ngf == IF gf = 0 THEN from ELSE IF from < gf THEN from ELSE gf
      base == IF gf = 0 THEN nf ELSE gt
      t1  == IF to > base THEN to ELSE base
      ngt == IF nf > t1 THEN nf ELSE t1
  IN <<nf, ngf, ngt>>

(* Trim pending while len(pending) >= limit, recording each oldest drop.
   Callers pass limit >= 1. Returns <<floor, gap_from, gap_to, pending>>. *)
RECURSIVE TrimLimit(_, _, _, _, _)
TrimLimit(fl, gf, gt, pend, limit) ==
  IF Len(pend) < limit
  THEN <<fl, gf, gt, pend>>
  ELSE
    LET d    == RecordDrop(fl, gf, gt, Head(pend))
        rest == TrimLimit(d[1], d[2], d[3], Tail(pend), limit)
    IN <<rest[1], rest[2], rest[3], rest[4]>>

(* appendLocked: assign seq and apply bounded overflow. Appends seq unless
   limit = 0, in which case every pending event and the new event overflow.
   Returns <<floor, gap_from, gap_to, pending>>. *)
AppendOne(fl, gf, gt, pend, sq, limit) ==
  IF limit = 0
  THEN
    LET d == TrimLimit(fl, gf, gt, pend, 1)
        e == RecordDrop(d[1], d[2], d[3], sq)
    IN <<e[1], e[2], e[3], EmptySeq>>
  ELSE
    LET d == TrimLimit(fl, gf, gt, pend, limit)
    IN <<d[1], d[2], d[3], Append(d[4], sq)>>

InflightLimit(cap) == IF StrictInflight THEN cap - 1 ELSE cap

PublishStoresSnapshot == TRUE

(* rebuildGap: scan pending from delivered+1 up to floor. *)
RECURSIVE RebuildScan(_, _, _)
RebuildScan(start, fl, pend) ==
  IF start > fl
  THEN 0
  ELSE IF Len(pend) = 0
       THEN start
       ELSE IF Head(pend) < start
            THEN RebuildScan(start, fl, Tail(pend))
            ELSE IF Head(pend) = start
                 THEN RebuildScan(start + 1, fl, Tail(pend))
                 ELSE start

RebuildGapFrom(del, fl, pend) ==
  IF del >= fl
  THEN 0
  ELSE
    LET s == RebuildScan(del + 1, fl, pend)
    IN IF s > fl THEN 0 ELSE s

(* restore: nextSeq from stored value and pending, then rebuildGap, then
   capacity-shrink drops. Returns
   <<next_seq, delivered, floor, gap_from, gap_to, pending>>. *)
RestoreNext(sp, sn) ==
  LET mx == IF Len(sp) = 0 THEN 0
           ELSE IF Len(sp) = 1 THEN sp[1]
           ELSE IF Len(sp) = 2 THEN MaxNat(sp[1], sp[2])
           ELSE MaxNat(MaxNat(sp[1], sp[2]), sp[3])
      cand == IF sn > mx THEN sn ELSE mx + 1
  IN cand

RestoreState(sp, sn, sd, sf, cap) ==
  LET ns  == RestoreNext(sp, sn)
      gf0 == RebuildGapFrom(sd, sf, sp)
      gt0 == IF gf0 = 0 THEN 0 ELSE sf
      r   == TrimLimit(sf, gf0, gt0, sp, cap + 1)
  IN <<ns, sd, r[1], r[2], r[3], r[4]>>

(* drainLocked buffered append loop with no in-flight head. *)
RECURSIVE DrainBuffered(_, _, _, _, _, _, _)
DrainBuffered(fl, gf, gt, pend, ns, n, cap) ==
  IF n = 0
  THEN <<fl, gf, gt, pend, ns>>
  ELSE
    LET r    == AppendOne(fl, gf, gt, pend, ns, cap)
        rest == DrainBuffered(r[1], r[2], r[3], r[4], ns + 1, n - 1, cap)
    IN <<rest[1], rest[2], rest[3], rest[4], rest[5]>>

(* generationAllowed (bus.go:864-879) at dispatch time: current = 0 is
   allowed only with an activation callback; otherwise an unbound gen adopts
   current and a bound gen must match current. *)
GenAllowed ==
  IF cur_gen = 0
  THEN activate
  ELSE IF gen = 0
       THEN TRUE
       ELSE gen = cur_gen

(* gen after an allowed dispatch: adopt the first nonzero generation. *)
NextGen ==
  IF cur_gen /= 0 /\ gen = 0 THEN cur_gen ELSE gen

HasGap == gap_from /= 0

GapReady == HasGap /\ (IF Len(pending) = 0 THEN TRUE ELSE Head(pending) > gap_from)

DurablePending == IF inflight /= 0 THEN <<inflight>> \o pending ELSE pending

SeqBound == IF next_seq = 0 THEN 0 ELSE next_seq - 1

GapCovered(s) == HasGap /\ gap_from <= s /\ s <= gap_to

MissingSeq(s) == s > delivered /\ ~SeqContains(pending, s) /\ s /= inflight

Accounted(s) == s <= delivered \/ s = inflight \/
                SeqContains(pending, s) \/ GapCovered(s)

AllSeqWithin(seq) ==
  \A i \in 1..Len(seq) : /\ seq[i] >= 1
                         /\ seq[i] <= SeqBound

StrictInc(seq) ==
  Len(seq) >= 2 =>
    \A i \in 1..(Len(seq) - 1) : seq[i] < seq[i + 1]

AllAbove(seq, d) ==
  \A i \in 1..Len(seq) : seq[i] > d

(* ---------------------------------------------------------------------------
   Initial state and lifecycle actions
   --------------------------------------------------------------------------- *)

Init ==
  /\ phase = "idle"
  /\ origin = "fresh"
  /\ capacity = 0
  /\ restored = FALSE
  /\ start_len = 0
  /\ start_dropped = 0
  /\ pending = <<>>
  /\ inflight = 0
  /\ delivered = 0
  /\ floor = 0
  /\ gap_from = 0
  /\ gap_to = 0
  /\ next_seq = 0
  /\ gap_deliv_to = 0
  /\ gen = 0
  /\ cur_gen = 1
  /\ activate = FALSE
  /\ inflight_guard = 0
  /\ last_ack_gen = 0
  /\ dropped_seq = 0
  /\ stale_drop = FALSE
  /\ disp_cur_gen = 0
  /\ store_present = FALSE
  /\ store_next = 0
  /\ store_delivered = 0
  /\ store_floor = 0
  /\ store_pending = <<>>

(* Seed a valid legacy persisted snapshot whose pending queue exceeds CAP so
   StartupLoadRestore's capacity-shrink overflow is reachable. *)
SeedLegacySnapshot ==
  /\ phase = "idle"
  /\ ~store_present
  /\ store_present' = TRUE
  /\ store_next' = 4
  /\ store_delivered' = 0
  /\ store_floor' = 0
  /\ store_pending' = <<1, 2, 3>>
  /\ UNCHANGED <<stale_drop, origin, phase, capacity, restored, start_len, start_dropped,
                 pending, inflight, delivered, floor, gap_from, gap_to,
                 next_seq, gap_deliv_to, gen, cur_gen, activate,
                 inflight_guard, last_ack_gen, dropped_seq, disp_cur_gen>>

SubscribeStart ==
  \E c \in CapacityToks, act \in BOOLEAN :
    /\ phase = "idle"
    /\ phase' = "starting"
    /\ origin' = "fresh"
    /\ capacity' = c
    /\ restored' = FALSE
    /\ start_len' = 0
    /\ start_dropped' = 0
    /\ pending' = <<>>
    /\ inflight' = 0
    /\ inflight_guard' = 0
    /\ delivered' = 0
    /\ floor' = 0
    /\ gap_from' = 0
    /\ gap_to' = 0
    /\ next_seq' = 0
    /\ gap_deliv_to' = 0
    /\ gen' = 0
    /\ activate' = act
    /\ last_ack_gen' = 0
    /\ dropped_seq' = 0
    /\ stale_drop' = FALSE
    /\ disp_cur_gen' = 0
    /\ UNCHANGED <<cur_gen, store_present, store_next, store_delivered,
                   store_floor, store_pending>>

(* bufferLocked: append to the bounded startup buffer, dropping the oldest
   buffered event and counting it when the buffer is full. *)
PublishStarting ==
  /\ phase = "starting"
  /\ start_len + start_dropped < MAX_SEQ
  /\ (IF start_len < capacity
      THEN /\ start_len' = start_len + 1
           /\ start_dropped' = start_dropped
      ELSE /\ start_len' = start_len
           /\ start_dropped' = start_dropped + 1)
  /\ UNCHANGED <<stale_drop, origin, phase, capacity, restored, pending, inflight, delivered,
                 floor, gap_from, gap_to, next_seq, gap_deliv_to, gen,
                 cur_gen, activate, inflight_guard, last_ack_gen,
                 dropped_seq, disp_cur_gen, store_present, store_next,
                 store_delivered, store_floor, store_pending>>

(* restore + rebuildGap + capacity-shrink overflow after Store.Load. *)
StartupLoadRestore ==
  /\ phase = "starting"
  /\ restored = FALSE
  /\ LET sp == IF store_present THEN store_pending ELSE <<>>
         sn == IF store_present THEN store_next ELSE 0
         sd == IF store_present THEN store_delivered ELSE 0
         sf == IF store_present THEN store_floor ELSE 0
         r  == RestoreState(sp, sn, sd, sf, capacity)
     IN /\ restored' = TRUE
        /\ next_seq' = r[1]
        /\ delivered' = r[2]
        /\ floor' = r[3]
        /\ gap_from' = r[4]
        /\ gap_to' = r[5]
        /\ pending' = r[6]
        /\ inflight' = 0
        /\ inflight_guard' = 0
        /\ gap_deliv_to' = 0
        /\ gen' = 0
        /\ last_ack_gen' = 0
        /\ dropped_seq' = 0
        /\ stale_drop' = FALSE
        /\ disp_cur_gen' = 0
        /\ UNCHANGED <<origin, phase, capacity, start_len, start_dropped, cur_gen,
                       activate, store_present, store_next,
                       store_delivered, store_floor, store_pending>>

(* drainLocked: on startup overflow evict all restored pending, record the
   contiguous dropped range, append retained buffered events through the
   bounded queue rule, persist the snapshot and move to active. *)
StartupDrainAndCommit ==
  /\ phase = "starting"
  /\ restored
  /\ next_seq + start_dropped + start_len <= NEXT_MAX
  /\ LET d0 == IF start_dropped > 0
                THEN LET e  == TrimLimit(floor, gap_from, gap_to, pending, 1)
                         fr == next_seq
                         to == next_seq + start_dropped - 1
                         g  == RecordDropRange(e[1], e[2], e[3], fr, to)
                     IN <<g[1], g[2], g[3], <<>>, to + 1>>
                ELSE <<floor, gap_from, gap_to, pending, next_seq>>
         d1 == DrainBuffered(d0[1], d0[2], d0[3], d0[4], d0[5], start_len, capacity)
     IN /\ phase' = "active"
        /\ origin' = IF start_dropped > 0 THEN "startup_overflow" ELSE "fresh"
        /\ restored' = FALSE
        /\ pending' = d1[4]
        /\ floor' = d1[1]
        /\ gap_from' = d1[2]
        /\ gap_to' = d1[3]
        /\ next_seq' = d1[5]
        /\ start_len' = 0
        /\ start_dropped' = 0
        /\ inflight' = 0
        /\ inflight_guard' = 0
        /\ gap_deliv_to' = 0
        /\ gen' = 0
        /\ last_ack_gen' = 0
        /\ dropped_seq' = 0
        /\ stale_drop' = FALSE
        /\ disp_cur_gen' = 0
        /\ store_present' = TRUE
        /\ store_next' = d1[5]
        /\ store_delivered' = delivered
        /\ store_floor' = d1[1]
        /\ store_pending' = d1[4]
        /\ UNCHANGED <<capacity, delivered, cur_gen, activate>>

(* abortStarting: drop buffered events, free the ID for another Subscribe. *)
StartupAbort ==
  /\ phase = "starting"
  /\ phase' = "idle"
  /\ origin' = "fresh"
  /\ capacity' = 0
  /\ restored' = FALSE
  /\ start_len' = 0
  /\ start_dropped' = 0
  /\ pending' = <<>>
  /\ inflight' = 0
  /\ inflight_guard' = 0
  /\ delivered' = 0
  /\ floor' = 0
  /\ gap_from' = 0
  /\ gap_to' = 0
  /\ next_seq' = 0
  /\ gap_deliv_to' = 0
  /\ gen' = 0
  /\ last_ack_gen' = 0
  /\ dropped_seq' = 0
  /\ stale_drop' = FALSE
  /\ disp_cur_gen' = 0
  /\ UNCHANGED <<cur_gen, activate, store_present, store_next,
                 store_delivered, store_floor, store_pending>>

(* Active durable enqueue through appendLocked and Store.Save. *)
PublishActive ==
  /\ phase = "active"
  /\ next_seq <= MAX_SEQ
  /\ LET recseq == next_seq
         nseq   == next_seq + 1
         lim    == IF inflight /= 0 THEN InflightLimit(capacity) ELSE capacity
         r      == AppendOne(floor, gap_from, gap_to, pending, recseq, lim)
     IN /\ next_seq' = nseq
        /\ pending' = r[4]
        /\ floor' = r[1]
        /\ gap_from' = r[2]
        /\ gap_to' = r[3]
        /\ store_present' = PublishStoresSnapshot
        /\ store_next' = nseq
        /\ store_delivered' = delivered
        /\ store_floor' = r[1]
        /\ store_pending' = IF inflight /= 0 THEN <<inflight>> \o r[4] ELSE r[4]
        /\ inflight_guard' = inflight_guard
        /\ stale_drop' = FALSE
        /\ UNCHANGED <<origin, phase, capacity, restored, start_len, start_dropped,
                       inflight, delivered, gap_deliv_to, gen, cur_gen,
                       activate, last_ack_gen, dropped_seq, disp_cur_gen>>

(* nextDelivery priority: existing in-flight is retried; a ready gap comes
   next; otherwise the oldest pending event is promoted to in-flight. After
   nextDelivery the worker runs guard and generationAllowed (bus.go:783-792)
   before notify, so an allowed promotion adopts the first nonzero generation
   and records the observed cur_gen at dispatch. *)
PromoteInflight ==
  /\ phase = "active"
  /\ inflight = 0
  /\ gap_deliv_to = 0
  /\ ~GapReady
  /\ Len(pending) > 0
  /\ GenAllowed
  /\ inflight' = Head(pending)
  /\ inflight_guard' = Head(pending)
  /\ pending' = Tail(pending)
  /\ gen' = NextGen
  /\ disp_cur_gen' = cur_gen
  /\ stale_drop' = FALSE
  /\ UNCHANGED <<origin, phase, capacity, restored, start_len, start_dropped,
                 delivered, floor, gap_from, gap_to, next_seq, gap_deliv_to,
                 cur_gen, activate, last_ack_gen, dropped_seq,
                 store_present, store_next, store_delivered, store_floor,
                 store_pending>>

(* Notify succeeded: s.ack(seq) commits directly (bus.go:816-817) without
   re-checking generation, so a SetGeneration during notify leaves gen at the
   dispatch-adopted value and last_ack_gen records that bound generation. *)
NotifyAck ==
  /\ phase = "active"
  /\ gap_deliv_to = 0
  /\ inflight /= 0
  /\ LET seq == inflight
         nd  == IF seq > delivered THEN seq ELSE delivered
     IN /\ inflight' = 0
        /\ inflight_guard' = 0
        /\ delivered' = nd
        /\ last_ack_gen' = gen
        /\ disp_cur_gen' = 0
        /\ stale_drop' = FALSE
        /\ store_present' = TRUE
        /\ store_next' = next_seq
        /\ store_delivered' = nd
        /\ store_floor' = floor
        /\ store_pending' = pending
        /\ UNCHANGED <<origin, phase, capacity, restored, start_len, start_dropped,
                       pending, floor, gap_from, gap_to, next_seq,
                       gap_deliv_to, gen, cur_gen, activate, dropped_seq>>

(* Transient notify failure followed by a retry dispatch: nextDelivery returns
   the same in-flight head, then guard and generationAllowed run again before
   the next notify call. If the generation changed while notify was in flight
   and no longer matches the bound gen, GuardOrStaleDrop takes over instead. *)
NotifyRetry ==
  /\ phase = "active"
  /\ gap_deliv_to = 0
  /\ inflight /= 0
  /\ GenAllowed
  /\ gen' = NextGen
  /\ disp_cur_gen' = cur_gen
  /\ stale_drop' = FALSE
  /\ UNCHANGED <<origin, phase, capacity, restored, start_len, start_dropped,
                 pending, inflight, delivered, floor, gap_from, gap_to,
                 next_seq, gap_deliv_to, cur_gen, activate,
                 inflight_guard, last_ack_gen, dropped_seq,
                 store_present, store_next, store_delivered,
                 store_floor, store_pending>>

(* Guard failure (guard runs before generationAllowed and does not adopt gen)
   or generationAllowed mismatch: drop the candidate event and advance
   delivered so a restart never re-delivers it. When no in-flight head exists
   the worker promotes and drops pending[0] without calling notify. The ghost
   stale_drop is TRUE only when the drop is chosen on the generation-disallowed
   branch (~GenAllowed); a guard-only drop where GenAllowed holds stays FALSE. *)
GuardOrStaleDrop ==
  /\ phase = "active"
  /\ gap_deliv_to = 0
  /\ \/ inflight /= 0
     \/ (~GapReady /\ Len(pending) > 0)
  /\ LET seq == IF inflight /= 0 THEN inflight ELSE Head(pending)
         nd  == IF seq > delivered THEN seq ELSE delivered
         np  == IF inflight /= 0 THEN pending ELSE Tail(pending)
     IN /\ inflight' = 0
        /\ inflight_guard' = 0
        /\ pending' = np
        /\ delivered' = nd
        /\ dropped_seq' = seq
        /\ stale_drop' \in (IF ~GenAllowed THEN BOOLEAN ELSE {FALSE})
        /\ gen' = gen
        /\ disp_cur_gen' = 0
        /\ store_present' = TRUE
        /\ store_next' = next_seq
        /\ store_delivered' = nd
        /\ store_floor' = floor
        /\ store_pending' = np
        /\ UNCHANGED <<origin, phase, capacity, restored, start_len, start_dropped,
                       floor, gap_from, gap_to, next_seq, gap_deliv_to,
                       cur_gen, activate, last_ack_gen>>

(* nextDelivery returns a gap clone while leaving s.gap in place; concurrent
   overflow may widen s.gap before DeliverGapAck uses the snapshot's to. *)
DeliverGapStart ==
  /\ phase = "active"
  /\ inflight = 0
  /\ gap_deliv_to = 0
  /\ GapReady
  /\ gap_deliv_to' = gap_to
  /\ stale_drop' = FALSE
  /\ UNCHANGED <<origin, phase, capacity, restored, start_len, start_dropped,
                 pending, inflight, delivered, floor, gap_from, gap_to,
                 next_seq, gen, cur_gen, activate, inflight_guard,
                 last_ack_gen, dropped_seq, disp_cur_gen, store_present,
                 store_next, store_delivered, store_floor, store_pending>>

DeliverGapAck ==
  /\ phase = "active"
  /\ gap_deliv_to > 0
  /\ LET snap == gap_deliv_to
         ngf  == IF HasGap
                 THEN IF snap >= gap_to THEN 0
                      ELSE IF snap >= gap_from THEN snap + 1
                      ELSE gap_from
                 ELSE 0
         ngt  == IF HasGap
                 THEN IF snap >= gap_to THEN 0 ELSE gap_to
                 ELSE 0
         nd   == IF snap > delivered THEN snap ELSE delivered
         nf   == IF snap > floor THEN snap ELSE floor
     IN /\ gap_from' = ngf
        /\ gap_to' = ngt
        /\ delivered' = nd
        /\ floor' = nf
        /\ gap_deliv_to' = 0
        /\ stale_drop' = FALSE
        /\ store_present' = TRUE
        /\ store_next' = next_seq
        /\ store_delivered' = nd
        /\ store_floor' = nf
        /\ store_pending' = DurablePending
        /\ UNCHANGED <<origin, phase, capacity, restored, start_len, start_dropped,
                       pending, inflight, next_seq, gen, cur_gen, activate,
                       inflight_guard, last_ack_gen, dropped_seq, disp_cur_gen>>

(* Process generation input from the subscriber's active generation callback.
   A no-op report (g = cur_gen) is excluded and only active/starting phases
   observe a meaningful callback change, so this is not a trivial self-loop. *)
SetGeneration ==
  /\ phase \in {"active", "starting"}
  /\ \E g \in GENS :
    /\ g /= cur_gen
    /\ cur_gen' = g
    /\ stale_drop' = FALSE
    /\ UNCHANGED <<origin, phase, capacity, restored, start_len, start_dropped,
                   pending, inflight, delivered, floor, gap_from, gap_to,
                   next_seq, gap_deliv_to, gen, activate, inflight_guard,
                   last_ack_gen, dropped_seq, disp_cur_gen, store_present,
                   store_next, store_delivered, store_floor, store_pending>>

(* Close marks the bus closed and clearInflight returns an unacknowledged
   in-flight event to the front of pending; the durable snapshot persists. *)
Close ==
  /\ phase = "active"
  /\ phase' = "closed"
  /\ inflight' = 0
  /\ inflight_guard' = 0
  /\ pending' = IF inflight /= 0 THEN <<inflight>> \o pending ELSE pending
  /\ gap_deliv_to' = 0
  /\ disp_cur_gen' = 0
  /\ stale_drop' = FALSE
  /\ UNCHANGED <<origin, capacity, restored, start_len, start_dropped, delivered,
                 floor, gap_from, gap_to, next_seq, gen, cur_gen, activate,
                 last_ack_gen, dropped_seq, store_present, store_next,
                 store_delivered, store_floor, store_pending>>

(* A new bus subscribes against the persisted Store snapshot: restore,
   rebuildGap and capacity-shrink, then run as active. *)
Restart ==
  /\ phase = "closed"
  /\ LET sp == IF store_present THEN store_pending ELSE <<>>
         sn == IF store_present THEN store_next ELSE 0
         sd == IF store_present THEN store_delivered ELSE 0
         sf == IF store_present THEN store_floor ELSE 0
         rs == RestoreState(sp, sn, sd, sf, capacity)
     IN /\ phase' = "active"
        /\ origin' = "restarted"
        /\ restored' = FALSE
        /\ next_seq' = rs[1]
        /\ delivered' = rs[2]
        /\ floor' = rs[3]
        /\ gap_from' = rs[4]
        /\ gap_to' = rs[5]
        /\ pending' = rs[6]
        /\ start_len' = 0
        /\ start_dropped' = 0
        /\ inflight' = 0
        /\ inflight_guard' = 0
        /\ gap_deliv_to' = 0
        /\ gen' = 0
        /\ last_ack_gen' = 0
        /\ dropped_seq' = 0
        /\ stale_drop' = FALSE
        /\ disp_cur_gen' = 0
        /\ store_present' = TRUE
        /\ store_next' = rs[1]
        /\ store_delivered' = rs[2]
        /\ store_floor' = rs[3]
        /\ store_pending' = rs[6]
        /\ UNCHANGED <<capacity, cur_gen, activate>>

Next ==
  \/ SeedLegacySnapshot
  \/ SubscribeStart
  \/ PublishStarting
  \/ StartupLoadRestore
  \/ StartupDrainAndCommit
  \/ StartupAbort
  \/ PublishActive
  \/ PromoteInflight
  \/ NotifyAck
  \/ NotifyRetry
  \/ GuardOrStaleDrop
  \/ DeliverGapStart
  \/ DeliverGapAck
  \/ SetGeneration
  \/ Close
  \/ Restart

NormalNext ==
  \/ SubscribeStart
  \/ PublishStarting
  \/ StartupLoadRestore
  \/ StartupDrainAndCommit
  \/ StartupAbort
  \/ PublishActive
  \/ PromoteInflight
  \/ NotifyAck
  \/ DeliverGapStart
  \/ DeliverGapAck
  \/ Close
  \/ Restart

Spec == Init /\ [][Next]_vars

(* ---------------------------------------------------------------------------
   Safety invariants
   --------------------------------------------------------------------------- *)

I1_QueueCapacityBound ==
  /\ capacity \in 0..CAP
  /\ Len(pending) + (IF inflight /= 0 THEN 1 ELSE 0) <= capacity
  /\ start_len >= 0
  /\ start_len <= capacity
  /\ start_len <= CAP
  /\ start_dropped >= 0

I2_SeqOrderAndMonotonicity ==
  /\ next_seq >= 0
  /\ next_seq <= NEXT_MAX
  /\ delivered >= 0
  /\ delivered <= SeqBound
  /\ floor >= 0
  /\ floor <= SeqBound
  /\ AllSeqWithin(pending)
  /\ StrictInc(pending)
  /\ AllAbove(pending, delivered)
  /\ (inflight /= 0 =>
        /\ inflight >= 1
        /\ inflight <= SeqBound
        /\ inflight > delivered
        /\ (Len(pending) = 0 \/ inflight < Head(pending)))

I3_InflightProtectedFromOverflow ==
  /\ inflight = inflight_guard
  /\ (inflight /= 0 => (gap_from = 0 \/ gap_from > inflight))

I4_GapConsistency ==
  /\ ((gap_from = 0) <=> (gap_to = 0))
  /\ (HasGap =>
        /\ gap_from >= 1
        /\ gap_to >= 1
        /\ gap_from <= gap_to
        /\ gap_to = floor
        /\ gap_from > delivered
        /\ \A s \in 1..floor : (MissingSeq(s) => GapCovered(s))
        /\ \A i \in 1..Len(pending) : ~GapCovered(pending[i])
        /\ ~(inflight /= 0 /\ GapCovered(inflight)))
  /\ (~HasGap =>
        /\ gap_to = 0
        /\ \A s \in 1..floor : ~MissingSeq(s))

I5_GenerationFence ==
  /\ (inflight = 0 => disp_cur_gen = 0)
  /\ (inflight /= 0 => (disp_cur_gen = 0 \/ gen = disp_cur_gen))
  /\ (last_ack_gen = 0 \/ last_ack_gen = gen)
  /\ dropped_seq <= delivered

I6_PersistedMonotonicityAndRecovery ==
  /\ ((phase \in {"active", "closed"}) =>
        /\ store_present
        /\ store_next = next_seq
        /\ store_delivered = delivered
        /\ store_floor = floor
        /\ store_pending = DurablePending)
  /\ \A s \in 1..SeqBound : Accounted(s)

AllSafe ==
  /\ I1_QueueCapacityBound
  /\ I2_SeqOrderAndMonotonicity
  /\ I3_InflightProtectedFromOverflow
  /\ I4_GapConsistency
  /\ I5_GenerationFence
  /\ I6_PersistedMonotonicityAndRecovery

(* ---------------------------------------------------------------------------
   Reachability probes: each is the negation of one target state.
   --------------------------------------------------------------------------- *)

ProbeStartupOverflowDrain ==
  ~(phase = "active" /\ origin = "startup_overflow" /\ capacity = 2 /\ restored = FALSE /\
    pending = <<2, 3>> /\ next_seq = 4 /\ delivered = 0 /\
    floor = 1 /\ gap_from = 1 /\ gap_to = 1 /\
    start_len = 0 /\ start_dropped = 0)

ProbeStartupAborted ==
  ~(phase = "idle" /\ capacity = 0 /\ activate = TRUE /\
    pending = <<>> /\ next_seq = 0 /\ store_present = FALSE)

ProbeInflightProtectedOverflow ==
  ~(phase = "active" /\ capacity = 1 /\ inflight = 1 /\
    pending = <<>> /\ delivered = 0 /\ floor = 2 /\
    gap_from = 2 /\ gap_to = 2 /\ next_seq = 3)

ProbePartialGapAck ==
  ~(phase = "active" /\ capacity = 2 /\ delivered = 2 /\ floor = 3 /\
    gap_from = 3 /\ gap_to = 3 /\ pending = <<4, 5>> /\
    next_seq = 6 /\ inflight = 0 /\ gap_deliv_to = 0)

ProbeGenerationFenceDrop ==
  ~(phase = "active" /\ stale_drop = TRUE /\ gen = 1 /\ cur_gen = 2 /\ inflight = 0 /\
    delivered = 1 /\ dropped_seq = 1 /\ last_ack_gen = 0 /\
    pending = <<>> /\ next_seq = 2)

ProbeCapacityShrinkRestore ==
  ~(phase = "starting" /\ restored = TRUE /\ capacity = 2 /\
    next_seq = 4 /\ delivered = 0 /\ floor = 1 /\
    gap_from = 1 /\ gap_to = 1 /\ pending = <<2, 3>> /\
    store_present = TRUE /\ store_next = 4 /\
    store_delivered = 0 /\ store_floor = 0 /\
    store_pending = <<1, 2, 3>>)

ProbeClosedWithInflightHead ==
  ~(phase = "closed" /\ capacity = 2 /\ inflight = 0 /\
    pending = <<1, 4>> /\ delivered = 0 /\ floor = 3 /\
    gap_from = 2 /\ gap_to = 3 /\ next_seq = 5 /\
    store_pending = <<1, 4>>)

(* Direct post-Restart state: Restart rebuilt gap 2..3 from floor 3 while
   retaining restored pending head 1 below floor ahead of tail 4. Reaching
   pending = <<1, 4>> with inflight = 0 and origin = restarted requires the
   store snapshot written while head 1 was in flight, Close returning it to
   pending, and Restart restoring it ahead of the rebuilt gap. *)
ProbeRestartHeadBeforeGap ==
  ~(phase = "active" /\ origin = "restarted" /\ capacity = 2 /\
    inflight = 0 /\ pending = <<1, 4>> /\ delivered = 0 /\
    floor = 3 /\ gap_from = 2 /\ gap_to = 3 /\ next_seq = 5 /\
    gen = 0 /\ gap_deliv_to = 0 /\ restored = FALSE /\
    store_pending = <<1, 4>> /\ store_floor = 3 /\
    store_delivered = 0 /\ store_next = 5)

====
