---- MODULE SyncDriver ----
(* Bounded TLA+ model of persona-core SyncDriver (native/app-core/crates/persona-core/src/sync). *)

EXTENDS Naturals, TLC

CONSTANTS StrictSuspend

MaxGen      == 2
MaxBackoff  == 20
MaxSuspend  == 1
Configs     == 1..2
SeqMax      == 1
SeqNone     == 2
SeqToks     == 0..2
StreamToks  == {"none", "empty", "a", "b"}

VARIABLES
  cfg, cursor_present, cursor_stream, cursor_seq,
  socket, generation, resumed, stalled, rejected, restart_notice,
  backoff, drop_origin, drop_restart, drop_grace_over,
  background, suspended, network_up,
  shown, reconnect, grace, phase_timer, suspend_timers

vars == <<cfg, cursor_present, cursor_stream, cursor_seq,
          socket, generation, resumed, stalled, rejected, restart_notice,
          backoff, drop_origin, drop_restart, drop_grace_over,
          background, suspended, network_up,
          shown, reconnect, grace, phase_timer, suspend_timers>>

Init ==
  /\ cfg = 0
  /\ cursor_present = FALSE
  /\ cursor_stream = "a"
  /\ cursor_seq = 0
  /\ socket = "idle"
  /\ generation = 0
  /\ resumed = FALSE
  /\ stalled = FALSE
  /\ rejected = FALSE
  /\ restart_notice = FALSE
  /\ backoff = 1
  /\ drop_origin = 0
  /\ drop_restart = FALSE
  /\ drop_grace_over = FALSE
  /\ background = FALSE
  /\ suspended = FALSE
  /\ network_up = TRUE
  /\ shown = "online"
  /\ reconnect = 0
  /\ grace = 0
  /\ phase_timer = FALSE
  /\ suspend_timers = 0

HasHandle == socket \in {"connecting", "connected"}
HasDrop == drop_origin /= 0
InGrace == HasDrop /\ ~drop_grace_over
OpenBlockedBySuspend == IF StrictSuspend THEN suspended ELSE FALSE
CanOpenNow == ~OpenBlockedBySuspend

NextGen(allowed) == generation + (IF allowed THEN 1 ELSE 0)
NextSocket(allowed) == IF allowed THEN "connecting" ELSE socket
NextReconnect(allowed) == IF allowed THEN 0 ELSE reconnect
NextStalled(allowed) == IF allowed THEN FALSE ELSE stalled
NextResumed(allowed) == IF allowed THEN FALSE ELSE resumed

MaxSeq(a, b) == IF a > b THEN a ELSE b
SuspendSocketAfter == "idle"
FirstRejected(first, prior) == IF first THEN FALSE ELSE prior
NextBackoff(b) == IF b * 2 > MaxBackoff THEN MaxBackoff ELSE b * 2

CurrentPhase ==
  IF socket = "idle" THEN "online"
  ELSE IF ~network_up THEN "waiting"
  ELSE IF InGrace \/ (socket = "connected" /\ ~stalled) THEN "online"
  ELSE IF rejected THEN "rejected"
  ELSE "connecting"

DeferPhase ==
  /\ shown' = "online"
  /\ phase_timer' = TRUE

PhaseUpdate ==
  /\ IF socket' = "idle"
     THEN /\ shown' = "online"
          /\ phase_timer' = FALSE
     ELSE IF ~network_up'
          THEN IF shown /= "online" \/ (drop_origin' /= 0 /\ drop_grace_over')
               THEN /\ shown' = "waiting"
                    /\ phase_timer' = FALSE
               ELSE DeferPhase
          ELSE IF (drop_origin' /= 0 /\ ~drop_grace_over') \/ (socket' = "connected" /\ ~stalled')
               THEN /\ shown' = "online"
                    /\ phase_timer' = FALSE
               ELSE IF rejected'
                    THEN IF shown /= "online" \/ (drop_origin' /= 0 /\ drop_grace_over')
                         THEN /\ shown' = "rejected"
                              /\ phase_timer' = FALSE
                         ELSE DeferPhase
                    ELSE IF shown /= "online" \/ (drop_origin' /= 0 /\ drop_grace_over')
                         THEN /\ shown' = "connecting"
                              /\ phase_timer' = FALSE
                         ELSE DeferPhase

ConnectBase(c) ==
  /\ c \in Configs
  /\ (~OpenBlockedBySuspend => generation < MaxGen)
  /\ cfg' = c
  /\ cursor_present' = IF cfg /= c THEN FALSE ELSE cursor_present
  /\ cursor_stream' = IF cfg /= c THEN "a" ELSE cursor_stream
  /\ cursor_seq' = IF cfg /= c THEN 0 ELSE cursor_seq
  /\ rejected' = FALSE
  /\ backoff' = 1
  /\ socket' = NextSocket(CanOpenNow)
  /\ generation' = NextGen(CanOpenNow)
  /\ reconnect' = NextReconnect(CanOpenNow)
  /\ stalled' = NextStalled(CanOpenNow)
  /\ resumed' = NextResumed(CanOpenNow)
  /\ UNCHANGED <<drop_origin, drop_restart, drop_grace_over,
                 background, suspended, network_up, restart_notice,
                 grace, suspend_timers>>
Connect(c) == ConnectBase(c) /\ PhaseUpdate

RenewCredentialBase(old, new) ==
  /\ old \in Configs /\ new \in Configs /\ old /= new
  /\ cfg = old
  /\ LET renew_open == socket /= "idle" /\ CanOpenNow
     IN
     /\ (renew_open => generation < MaxGen)
     /\ cfg' = new
     /\ rejected' = FALSE
     /\ backoff' = IF socket /= "idle" THEN 1 ELSE backoff
     /\ socket' = NextSocket(renew_open)
     /\ generation' = NextGen(renew_open)
     /\ reconnect' = NextReconnect(renew_open)
     /\ stalled' = NextStalled(renew_open)
     /\ resumed' = NextResumed(renew_open)
     /\ UNCHANGED <<cursor_present, cursor_stream, cursor_seq,
                    drop_origin, drop_restart, drop_grace_over,
                    background, suspended, network_up, restart_notice,
                    grace, suspend_timers>>
RenewCredential(old, new) == RenewCredentialBase(old, new) /\ PhaseUpdate

ForegroundBase ==
  /\ LET reset == cfg /= 0 /\ ~HasHandle
         fg_open == reset
     IN
     /\ (fg_open => generation < MaxGen)
     /\ background' = FALSE
     /\ suspended' = FALSE
     /\ backoff' = IF reset THEN 1 ELSE backoff
     /\ socket' = NextSocket(fg_open)
     /\ generation' = NextGen(fg_open)
     /\ reconnect' = NextReconnect(fg_open)
     /\ stalled' = NextStalled(fg_open)
     /\ resumed' = NextResumed(fg_open)
     /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                    rejected, restart_notice, drop_origin, drop_restart,
                    drop_grace_over, network_up, grace, suspend_timers>>
Foreground == ForegroundBase /\ PhaseUpdate

BackgroundBase ==
  /\ generation < MaxGen
  /\ background' = TRUE
  /\ suspended' = TRUE
  /\ reconnect' = 0
  /\ grace' = 0
  /\ drop_origin' = 0
  /\ drop_restart' = FALSE
  /\ drop_grace_over' = FALSE
  /\ restart_notice' = FALSE
  /\ generation' = generation + 1
  /\ socket' = SuspendSocketAfter
  /\ stalled' = FALSE
  /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                 resumed, rejected, backoff, network_up, suspend_timers>>
Background == BackgroundBase /\ PhaseUpdate

WakePushBase ==
  /\ cfg /= 0
  /\ suspend_timers < MaxSuspend
  /\ LET reset == cfg /= 0 /\ ~HasHandle
         wake_open == reset
     IN
     /\ (wake_open => generation < MaxGen)
     /\ suspended' = FALSE
     /\ suspend_timers' = suspend_timers + 1
     /\ backoff' = IF reset THEN 1 ELSE backoff
     /\ socket' = NextSocket(wake_open)
     /\ generation' = NextGen(wake_open)
     /\ reconnect' = NextReconnect(wake_open)
     /\ stalled' = NextStalled(wake_open)
     /\ resumed' = NextResumed(wake_open)
     /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                    rejected, restart_notice, drop_origin, drop_restart,
                    drop_grace_over, background, network_up, grace>>
WakePush == WakePushBase /\ PhaseUpdate

EnsureConnectedBase ==
  /\ LET reset == cfg /= 0 /\ ~HasHandle
         ec_open == reset /\ CanOpenNow
     IN
     /\ (ec_open => generation < MaxGen)
     /\ backoff' = IF reset THEN 1 ELSE backoff
     /\ socket' = NextSocket(ec_open)
     /\ generation' = NextGen(ec_open)
     /\ reconnect' = NextReconnect(ec_open)
     /\ stalled' = NextStalled(ec_open)
     /\ resumed' = NextResumed(ec_open)
     /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                    rejected, restart_notice, drop_origin, drop_restart,
                    drop_grace_over, background, suspended, network_up,
                    grace, suspend_timers>>
EnsureConnected == EnsureConnectedBase /\ PhaseUpdate

ReconnectNowBase ==
  /\ cfg /= 0
  /\ LET rn_open == CanOpenNow /\ (socket /= "connected" \/ stalled)
     IN
     /\ (rn_open => generation < MaxGen)
     /\ backoff' = 1
     /\ socket' = NextSocket(rn_open)
     /\ generation' = NextGen(rn_open)
     /\ reconnect' = NextReconnect(rn_open)
     /\ stalled' = NextStalled(rn_open)
     /\ resumed' = NextResumed(rn_open)
     /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                    rejected, restart_notice, drop_origin, drop_restart,
                    drop_grace_over, background, suspended, network_up,
                    grace, suspend_timers>>
ReconnectNow == ReconnectNowBase /\ PhaseUpdate

NetworkPathUpBase ==
  /\ network_up = FALSE
  /\ LET rn_open == cfg /= 0 /\ CanOpenNow /\ (socket /= "connected" \/ stalled)
     IN
     /\ (rn_open => generation < MaxGen)
     /\ network_up' = TRUE
     /\ backoff' = IF cfg /= 0 THEN 1 ELSE backoff
     /\ socket' = NextSocket(rn_open)
     /\ generation' = NextGen(rn_open)
     /\ reconnect' = NextReconnect(rn_open)
     /\ stalled' = NextStalled(rn_open)
     /\ resumed' = NextResumed(rn_open)
     /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                    rejected, restart_notice, drop_origin, drop_restart,
                    drop_grace_over, background, suspended, grace, suspend_timers>>
NetworkPathUp == NetworkPathUpBase /\ PhaseUpdate

NetworkPathDownBase ==
  /\ network_up = TRUE
  /\ network_up' = FALSE
  /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                 socket, generation, resumed, stalled, rejected, restart_notice,
                 backoff, drop_origin, drop_restart, drop_grace_over,
                 background, suspended, reconnect, grace, suspend_timers>>
NetworkPathDown == NetworkPathDownBase /\ PhaseUpdate

FrameFirst == socket /= "connected"

FrameHelloBase(stream, seq, resumedFlag) ==
  /\ stream \in StreamToks /\ seq \in 0..SeqMax /\ resumedFlag \in BOOLEAN
  /\ HasHandle
  /\ LET first == FrameFirst
         base_notice == IF first THEN FALSE ELSE restart_notice
         stream_present == stream /= "none" /\ stream /= "empty"
         hello_resumed == resumedFlag /\ stream_present /\ stream = (IF cursor_present THEN cursor_stream ELSE "")
         cursor_present_after == IF stream_present THEN TRUE ELSE FALSE
         cursor_stream_after == IF stream_present THEN stream ELSE "a"
         cursor_seq_after ==
           IF ~stream_present THEN 0
           ELSE IF cursor_present /\ stream = cursor_stream THEN
             IF hello_resumed THEN cursor_seq ELSE MaxSeq(cursor_seq, seq)
           ELSE seq
     IN
     /\ cursor_present' = cursor_present_after
     /\ cursor_stream' = cursor_stream_after
     /\ cursor_seq' = cursor_seq_after
     /\ resumed' = hello_resumed
     /\ restart_notice' = base_notice
     /\ socket' = IF first THEN "connected" ELSE socket
     /\ backoff' = IF first THEN 1 ELSE backoff
     /\ rejected' = FirstRejected(first, rejected)
     /\ drop_origin' = IF first THEN 0 ELSE drop_origin
     /\ drop_restart' = IF first THEN FALSE ELSE drop_restart
     /\ drop_grace_over' = IF first THEN FALSE ELSE drop_grace_over
     /\ grace' = IF first THEN 0 ELSE grace
     /\ UNCHANGED <<cfg, generation, stalled, background, suspended, network_up, reconnect, suspend_timers>>
FrameHello(stream, seq, resumedFlag) == FrameHelloBase(stream, seq, resumedFlag) /\ PhaseUpdate

FrameBroadcastBase(seq) ==
  /\ seq \in SeqToks
  /\ HasHandle
  /\ LET first == FrameFirst
         base_notice == IF first THEN FALSE ELSE restart_notice
         cursor_seq_after ==
           IF cursor_present /\ seq /= SeqNone THEN MaxSeq(cursor_seq, seq) ELSE cursor_seq
     IN
     /\ cursor_seq' = cursor_seq_after
     /\ restart_notice' = base_notice
     /\ socket' = IF first THEN "connected" ELSE socket
     /\ backoff' = IF first THEN 1 ELSE backoff
     /\ rejected' = FirstRejected(first, rejected)
     /\ drop_origin' = IF first THEN 0 ELSE drop_origin
     /\ drop_restart' = IF first THEN FALSE ELSE drop_restart
     /\ drop_grace_over' = IF first THEN FALSE ELSE drop_grace_over
     /\ grace' = IF first THEN 0 ELSE grace
     /\ UNCHANGED <<cfg, cursor_present, cursor_stream, generation, resumed, stalled,
                    background, suspended, network_up, reconnect, suspend_timers>>
FrameBroadcast(seq) == FrameBroadcastBase(seq) /\ PhaseUpdate

FrameRestartingBase(seq) ==
  /\ seq \in SeqToks
  /\ HasHandle
  /\ LET first == FrameFirst
         cursor_seq_after ==
           IF cursor_present /\ seq /= SeqNone THEN MaxSeq(cursor_seq, seq) ELSE cursor_seq
     IN
     /\ cursor_seq' = cursor_seq_after
     /\ restart_notice' = TRUE
     /\ socket' = IF first THEN "connected" ELSE socket
     /\ backoff' = IF first THEN 1 ELSE backoff
     /\ rejected' = FirstRejected(first, rejected)
     /\ drop_origin' = IF first THEN 0 ELSE drop_origin
     /\ drop_restart' = IF first THEN FALSE ELSE drop_restart
     /\ drop_grace_over' = IF first THEN FALSE ELSE drop_grace_over
     /\ grace' = IF first THEN 0 ELSE grace
     /\ UNCHANGED <<cfg, cursor_present, cursor_stream, generation, resumed, stalled,
                    background, suspended, network_up, reconnect, suspend_timers>>
FrameRestarting(seq) == FrameRestartingBase(seq) /\ PhaseUpdate

FramePrivateBase ==
  /\ HasHandle
  /\ LET first == FrameFirst
         base_notice == IF first THEN FALSE ELSE restart_notice
     IN
     /\ restart_notice' = base_notice
     /\ socket' = IF first THEN "connected" ELSE socket
     /\ backoff' = IF first THEN 1 ELSE backoff
     /\ rejected' = FirstRejected(first, rejected)
     /\ drop_origin' = IF first THEN 0 ELSE drop_origin
     /\ drop_restart' = IF first THEN FALSE ELSE drop_restart
     /\ drop_grace_over' = IF first THEN FALSE ELSE drop_grace_over
     /\ grace' = IF first THEN 0 ELSE grace
     /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq, generation, resumed, stalled,
                    background, suspended, network_up, reconnect, suspend_timers>>
FramePrivate == FramePrivateBase /\ PhaseUpdate

SocketHealthBase(stalledFlag) ==
  /\ stalledFlag \in BOOLEAN
  /\ socket = "connected"
  /\ stalled' = stalledFlag
  /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq, socket,
                 generation, resumed, rejected, restart_notice,
                 backoff, drop_origin, drop_restart, drop_grace_over,
                 background, suspended, network_up, reconnect, grace, suspend_timers>>
SocketHealth(stalledFlag) == SocketHealthBase(stalledFlag) /\ PhaseUpdate

SocketFailedBase(closeRestart, rejectedFlag) ==
  /\ closeRestart \in BOOLEAN /\ rejectedFlag \in BOOLEAN
  /\ HasHandle
  /\ LET restart == restart_notice \/ closeRestart
         created == drop_origin = 0 /\ socket = "connected"
         extended == drop_origin /= 0 /\ restart /\ ~drop_restart
         new_origin == IF created THEN generation ELSE drop_origin
         new_restart == IF created THEN restart ELSE IF extended THEN TRUE ELSE drop_restart
         new_grace_over == IF created THEN FALSE ELSE drop_grace_over
         new_grace == IF created THEN new_origin
                      ELSE IF extended /\ ~drop_grace_over THEN drop_origin
                      ELSE grace
         new_backoff == IF new_origin = 0 THEN NextBackoff(backoff) ELSE backoff
     IN
     /\ restart_notice' = FALSE
     /\ drop_origin' = new_origin
     /\ drop_restart' = new_restart
     /\ drop_grace_over' = new_grace_over
     /\ grace' = new_grace
     /\ backoff' = new_backoff
     /\ socket' = "failed"
     /\ rejected' = rejectedFlag
     /\ stalled' = FALSE
     /\ reconnect' = generation
     /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                    generation, resumed, background, suspended, network_up, suspend_timers>>
SocketFailed(closeRestart, rejectedFlag) == SocketFailedBase(closeRestart, rejectedFlag) /\ PhaseUpdate

TickReconnectBase ==
  /\ reconnect /= 0
  /\ reconnect = generation
  /\ LET tick_open == CanOpenNow
     IN
     /\ (tick_open => generation < MaxGen)
     /\ reconnect' = 0
     /\ socket' = NextSocket(tick_open)
     /\ generation' = NextGen(tick_open)
     /\ stalled' = NextStalled(tick_open)
     /\ resumed' = NextResumed(tick_open)
     /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                    rejected, restart_notice, backoff, drop_origin, drop_restart,
                    drop_grace_over, background, suspended, network_up, grace, suspend_timers>>
TickReconnect == TickReconnectBase /\ PhaseUpdate

TickGraceBase ==
  /\ grace /= 0
  /\ grace' = 0
  /\ drop_grace_over' = IF drop_origin = grace THEN TRUE ELSE drop_grace_over
  /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                 socket, generation, resumed, stalled, rejected, restart_notice,
                 backoff, drop_origin, drop_restart, background, suspended,
                 network_up, reconnect, suspend_timers>>
TickGrace == TickGraceBase /\ PhaseUpdate

TickPhase ==
  /\ phase_timer
  /\ phase_timer' = FALSE
  /\ shown' = CurrentPhase
  /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                 socket, generation, resumed, stalled, rejected, restart_notice,
                 backoff, drop_origin, drop_restart, drop_grace_over,
                 background, suspended, network_up, reconnect, grace, suspend_timers>>

TickSuspendBase ==
  /\ suspend_timers > 0
  /\ IF background
     THEN /\ generation < MaxGen
          /\ suspended' = TRUE
          /\ reconnect' = 0
          /\ grace' = 0
          /\ drop_origin' = 0
          /\ drop_restart' = FALSE
          /\ drop_grace_over' = FALSE
          /\ restart_notice' = FALSE
          /\ generation' = generation + 1
          /\ socket' = SuspendSocketAfter
          /\ stalled' = FALSE
          /\ suspend_timers' = suspend_timers - 1
          /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                         resumed, rejected, backoff, background, network_up>>
     ELSE /\ suspend_timers' = suspend_timers - 1
          /\ UNCHANGED <<cfg, cursor_present, cursor_stream, cursor_seq,
                         socket, generation, resumed, stalled, rejected, restart_notice,
                         backoff, drop_origin, drop_restart, drop_grace_over,
                         background, suspended, network_up, reconnect, grace>>
TickSuspend == TickSuspendBase /\ PhaseUpdate

AtBoundTerminal ==
  generation = MaxGen /\ ~suspended /\ socket \in {"idle", "failed"} /\ ~network_up

Quiesce ==
  /\ AtBoundTerminal
  /\ UNCHANGED vars

Next ==
  \/ (\E c \in Configs : Connect(c))
  \/ (\E old \in Configs : \E new \in Configs : RenewCredential(old, new))
  \/ Foreground
  \/ Background
  \/ WakePush
  \/ EnsureConnected
  \/ ReconnectNow
  \/ NetworkPathUp
  \/ NetworkPathDown
  \/ (\E stream \in StreamToks : \E seq \in 0..SeqMax : \E rf \in BOOLEAN : FrameHello(stream, seq, rf))
  \/ (\E seq \in SeqToks : FrameBroadcast(seq))
  \/ (\E seq \in SeqToks : FrameRestarting(seq))
  \/ FramePrivate
  \/ (\E s \in BOOLEAN : SocketHealth(s))
  \/ (\E cr \in BOOLEAN : \E rj \in BOOLEAN : SocketFailed(cr, rj))
  \/ TickReconnect
  \/ TickGrace
  \/ TickPhase
  \/ TickSuspend
  \/ Quiesce

NormalNext ==
  \/ (\E c \in Configs : Connect(c))
  \/ (\E old \in Configs : \E new \in Configs : RenewCredential(old, new))
  \/ Foreground
  \/ Background
  \/ WakePush
  \/ EnsureConnected
  \/ ReconnectNow
  \/ NetworkPathUp
  \/ NetworkPathDown
  \/ (\E stream \in StreamToks : \E seq \in 0..SeqMax : \E rf \in BOOLEAN : FrameHello(stream, seq, rf))
  \/ (\E seq \in SeqToks : FrameBroadcast(seq))
  \/ (\E seq \in SeqToks : FrameRestarting(seq))
  \/ FramePrivate
  \/ (\E s \in BOOLEAN : SocketHealth(s))
  \/ TickPhase
  \/ TickSuspend
  \/ Quiesce

Spec == Init /\ [][Next]_vars

I1_ReconnectFence ==
  reconnect = (IF socket = "failed" THEN generation ELSE 0)

I2_GraceFence ==
  grace = (IF (drop_origin /= 0 /\ ~drop_grace_over) THEN drop_origin ELSE 0)

I3_StalledConnected ==
  stalled => (socket = "connected")

I4_SuspendedIdle ==
  suspended => (socket = "idle")

I5_ConnectedNotRejected ==
  (socket = "connected") => ~rejected

I6_ShownMatchesPhase ==
  (shown /= "online") => (shown = CurrentPhase)

I7_PhaseTimerGate ==
  phase_timer <=> (shown = "online" /\ CurrentPhase /= "online" /\ ~(drop_origin /= 0 /\ drop_grace_over))

I8_ResumedNeedsCursor ==
  resumed => (cursor_present \/ suspended)

I9_SuspendedBackground ==
  suspended => background

I10_DropOriginFence ==
  drop_origin <= generation

I11_BackoffBound ==
  backoff >= 1 /\ backoff <= MaxBackoff

AllSafe ==
  /\ I1_ReconnectFence
  /\ I2_GraceFence
  /\ I3_StalledConnected
  /\ I4_SuspendedIdle
  /\ I5_ConnectedNotRejected
  /\ I6_ShownMatchesPhase
  /\ I7_PhaseTimerGate
  /\ I8_ResumedNeedsCursor
  /\ I9_SuspendedBackground
  /\ I10_DropOriginFence
  /\ I11_BackoffBound

ProbeConnected == ~(socket = "connected" /\ generation = 1 /\ cursor_present /\ cursor_stream = "a")
ProbeRejectedFailed == ~(socket = "failed" /\ rejected /\ generation = 1)
ProbeDropInGrace == ~(socket = "failed" /\ drop_origin /= 0 /\ ~drop_grace_over /\ drop_restart)
ProbeGraceOver == ~(drop_origin /= 0 /\ drop_grace_over)
ProbeSuspended == ~(suspended /\ background /\ socket = "idle")
ProbeResumed == ~(resumed /\ cursor_present /\ cursor_stream = "a" /\ cursor_seq = 1)
ProbeStalled == ~(stalled /\ socket = "connected")
ProbePhaseShown == ~(shown = "connecting" /\ phase_timer = FALSE)
ProbeRestartNotice == ~(restart_notice /\ socket = "connected")
ProbeBackoffGrown == ~(backoff = 4)

====
