//! Real-code JSONL trace refinement for the bounded SyncDriver TLA+ model
//! (`spec/formal/appcore/SyncDriver.tla`, issue #40625).
//!
//! The test drives the production `persona_core::sync::SyncDriver` through deterministic
//! targeted edge scenarios and seeded randomized scripts, asserts the protocol safety
//! invariants after every step, and optionally exports JSONL checkpoints when
//! `PERSONA_APPCORE_TRACE_DIR` is set (a directory gets one `<scenario>.jsonl` file per
//! scenario; a path ending in `.jsonl` is appended as a multi-stream file).
//!
//! With the environment variable unset the test writes nothing and still runs the full
//! self-check and action-coverage assertions, so `cargo test` stays fast and clean.

use std::collections::{BTreeMap, BTreeSet};
use std::fs::OpenOptions;
use std::io::Write;
use std::path::{Path, PathBuf};

use persona_core::sync::{
    Config, FrameKind, FrameMeta, Jitter, Phase, Socket, State, SyncDriver, SyncEffect, SyncInput, Timer, TimerKind,
};
use serde::{Deserialize, Serialize};

/// Bounded generation budget of the TLA+ model (`MaxGen == 2`).
const MAX_GEN: u64 = 2;
/// Bounded outstanding wake-suspend timers of the TLA+ model (`MaxSuspend == 1`).
const MAX_SUSPEND: usize = 1;
/// Opt-in JSONL trace output path (directory or `.jsonl` file).
const TRACE_ENV: &str = "PERSONA_APPCORE_TRACE_DIR";

/// Action names kept byte-for-byte aligned with the named operators in SyncDriver.tla.
const ACTIONS: [&str; 19] = [
    "Connect",
    "RenewCredential",
    "Foreground",
    "Background",
    "WakePush",
    "EnsureConnected",
    "ReconnectNow",
    "NetworkPathUp",
    "NetworkPathDown",
    "FrameHello",
    "FrameBroadcast",
    "FrameRestarting",
    "FramePrivate",
    "SocketHealth",
    "SocketFailed",
    "TickReconnect",
    "TickGrace",
    "TickPhase",
    "TickSuspend",
];

/// Normalized projection of one checkpoint over the closed TLA+ state vocabulary.
/// Field names and value domains match the variables of SyncDriver.tla exactly.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct TraceState {
    cfg: u8,
    cursor_present: bool,
    cursor_stream: String,
    cursor_seq: u64,
    socket: String,
    generation: u64,
    resumed: bool,
    stalled: bool,
    rejected: bool,
    restart_notice: bool,
    backoff: u64,
    drop_origin: u64,
    drop_restart: bool,
    drop_grace_over: bool,
    background: bool,
    suspended: bool,
    network_up: bool,
    shown: String,
    reconnect: u64,
    grace: u64,
    phase_timer: bool,
    suspend_timers: u64,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct TraceCheckpoint {
    scenario: String,
    seq: usize,
    actions: Vec<String>,
    state: TraceState,
}

/// Small deterministic SplitMix64 generator: same seed, same stream on every machine.
struct Rng(u64);

impl Rng {
    fn new(seed: u64) -> Self {
        Self(seed)
    }

    fn next_u64(&mut self) -> u64 {
        self.0 = self.0.wrapping_add(0x9E37_79B9_7F4A_7C15);
        let mut z = self.0;
        z = (z ^ (z >> 30)).wrapping_mul(0xBF58_476D_1CE4_E5B9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94D0_49BB_1331_11EB);
        z ^ (z >> 31)
    }

    fn below(&mut self, upper: u64) -> u64 {
        assert!(upper > 0, "upper bound must be positive");
        self.next_u64() % upper
    }

    fn chance(&mut self, one_in: u64) -> bool {
        self.below(one_in) == 0
    }

    fn bool(&mut self) -> bool {
        self.next_u64() & 1 == 1
    }

    fn jitter(&mut self) -> Jitter {
        let sample = match self.below(4) {
            0 => 0.0,
            1 => 0.999,
            _ => self.below(1000) as f64 / 1000.0,
        };
        Jitter::try_from(sample).expect("generated jitter is in [0, 1)")
    }
}

fn has_handle(state: &State) -> bool {
    matches!(state.socket, Socket::Connecting | Socket::Connected)
}

fn suspend_timer_count(state: &State) -> usize {
    state
        .timers
        .iter()
        .filter(|timer| timer.kind == TimerKind::Suspend)
        .count()
}

fn timer_of(state: &State, kind: TimerKind) -> Option<Timer> {
    state.timers.iter().copied().find(|timer| timer.kind == kind)
}

/// Mirror of the production `State::phase` derivation, reimplemented from public fields so
/// the test can assert the displayed phase and phase-timer invariants without private access.
fn current_phase(state: &State) -> Phase {
    let in_grace = state.drop.is_some_and(|drop| !drop.grace_over);
    if state.socket == Socket::Idle {
        Phase::Online
    } else if !state.network_up {
        Phase::Waiting
    } else if in_grace || (state.socket == Socket::Connected && !state.stalled) {
        Phase::Online
    } else if state.rejected {
        Phase::Rejected
    } else {
        Phase::Connecting
    }
}

fn socket_token(socket: Socket) -> &'static str {
    match socket {
        Socket::Idle => "idle",
        Socket::Connecting => "connecting",
        Socket::Connected => "connected",
        Socket::Failed => "failed",
    }
}

fn phase_token(phase: Phase) -> &'static str {
    match phase {
        Phase::Online => "online",
        Phase::Waiting => "waiting",
        Phase::Connecting => "connecting",
        Phase::Rejected => "rejected",
    }
}

/// Project the real driver state onto the closed TLA+ vocabulary. Panics on any value outside
/// the bounded model domain so an unmodeled scenario fails closed instead of emitting a trace.
fn observe(state: &State) -> TraceState {
    let cfg = match state.config {
        None => 0,
        Some(Config { hub, credential }) => {
            assert_eq!(hub, 1, "model fixes the hub token to 1");
            match credential {
                1 => 1,
                2 => 2,
                other => panic!("credential {other} outside modeled configs 1..2"),
            }
        }
    };
    let (cursor_present, cursor_stream, cursor_seq) = match &state.cursor {
        None => (false, "a".to_owned(), 0),
        Some(cursor) => {
            assert!(
                cursor.stream == "a" || cursor.stream == "b",
                "cursor stream {:?} outside modeled streams",
                cursor.stream
            );
            assert!(
                (0..=1).contains(&cursor.seq),
                "cursor seq {} outside modeled range 0..1",
                cursor.seq
            );
            (true, cursor.stream.clone(), cursor.seq as u64)
        }
    };
    assert!(
        state.generation <= MAX_GEN,
        "generation {} exceeds modeled bound {MAX_GEN}",
        state.generation
    );
    assert_eq!(state.backoff_ms % 1000, 0, "backoff_ms must be a whole second");
    let backoff = state.backoff_ms / 1000;
    assert!(
        [1, 2, 4, 8, 16, 20].contains(&backoff),
        "backoff units {backoff} outside modeled set"
    );
    let (drop_origin, drop_restart, drop_grace_over) = match state.drop {
        None => (0, false, false),
        Some(drop) => {
            assert!(
                (1..=MAX_GEN).contains(&drop.origin),
                "drop origin {} outside modeled generation bound",
                drop.origin
            );
            (drop.origin, drop.restart, drop.grace_over)
        }
    };
    let mut reconnect = 0;
    let mut reconnect_count = 0;
    let mut grace = 0;
    let mut grace_count = 0;
    let mut phase_count = 0;
    let mut suspend_count = 0;
    for timer in &state.timers {
        match timer.kind {
            TimerKind::Reconnect => {
                reconnect_count += 1;
                reconnect = timer.id;
            }
            TimerKind::Grace => {
                grace_count += 1;
                grace = timer.id;
            }
            TimerKind::Phase => phase_count += 1,
            TimerKind::Suspend => suspend_count += 1,
        }
    }
    assert!(
        reconnect_count <= 1,
        "more than one reconnect timer: {:?}",
        state.timers
    );
    assert!(grace_count <= 1, "more than one grace timer: {:?}", state.timers);
    assert!(phase_count <= 1, "more than one phase timer: {:?}", state.timers);
    assert!(
        suspend_count <= MAX_SUSPEND,
        "suspend timer count {suspend_count} exceeds modeled bound {MAX_SUSPEND}"
    );
    TraceState {
        cfg,
        cursor_present,
        cursor_stream,
        cursor_seq,
        socket: socket_token(state.socket).to_owned(),
        generation: state.generation,
        resumed: state.resumed,
        stalled: state.stalled,
        rejected: state.rejected,
        restart_notice: state.restart_notice,
        backoff,
        drop_origin,
        drop_restart,
        drop_grace_over,
        background: state.background,
        suspended: state.suspended,
        network_up: state.network_up,
        shown: phase_token(state.shown).to_owned(),
        reconnect,
        grace,
        phase_timer: phase_count == 1,
        suspend_timers: suspend_count as u64,
    }
}

/// Assert the real protocol safety invariants (I1-I11 of SyncDriver.tla) after every step.
fn assert_real_invariants(state: &State, previous_generation: u64) {
    assert!(
        state.generation == previous_generation || state.generation == previous_generation + 1,
        "generation jumped from {previous_generation} to {}",
        state.generation
    );
    assert!(
        (1_000..=20_000).contains(&state.backoff_ms),
        "backoff {} out of range",
        state.backoff_ms
    );
    let reconnects: Vec<Timer> = state
        .timers
        .iter()
        .copied()
        .filter(|timer| timer.kind == TimerKind::Reconnect)
        .collect();
    let graces: Vec<Timer> = state
        .timers
        .iter()
        .copied()
        .filter(|timer| timer.kind == TimerKind::Grace)
        .collect();
    let phases: Vec<Timer> = state
        .timers
        .iter()
        .copied()
        .filter(|timer| timer.kind == TimerKind::Phase)
        .collect();
    let suspends: Vec<Timer> = state
        .timers
        .iter()
        .copied()
        .filter(|timer| timer.kind == TimerKind::Suspend)
        .collect();
    assert!(reconnects.len() <= 1, "duplicate reconnect timer: {:?}", state.timers);
    assert!(graces.len() <= 1, "duplicate grace timer: {:?}", state.timers);
    assert!(phases.len() <= 1, "duplicate phase timer: {:?}", state.timers);
    assert!(
        suspends.len() <= MAX_SUSPEND,
        "suspend timer count {} exceeds modeled bound {MAX_SUSPEND}",
        suspends.len()
    );
    // I1: a failed socket owns exactly one reconnect timer fenced to the current generation.
    assert_eq!(
        state.socket == Socket::Failed,
        reconnects.len() == 1,
        "failed socket must own exactly one reconnect timer: {:?}",
        state.timers
    );
    if let Some(timer) = reconnects.first() {
        assert_eq!(
            timer.id, state.generation,
            "reconnect ticket names the current generation"
        );
    }
    // I2: a grace timer exists exactly while a drop is inside its grace window.
    let needs_grace = state.drop.is_some_and(|drop| !drop.grace_over);
    assert_eq!(needs_grace, graces.len() == 1, "grace timer presence follows the drop");
    if let (Some(timer), Some(drop)) = (graces.first(), state.drop) {
        assert_eq!(timer.id, drop.origin, "grace ticket names the drop origin generation");
    }
    // I3: stalled is only meaningful on a connected socket.
    assert!(
        !state.stalled || state.socket == Socket::Connected,
        "stalled outside connected"
    );
    // I4: a suspended driver holds no socket.
    assert!(
        !state.suspended || state.socket == Socket::Idle,
        "suspended with live socket"
    );
    // I5: a connected socket has cleared the rejected handshake flag.
    assert!(
        state.socket != Socket::Connected || !state.rejected,
        "connected socket kept rejected"
    );
    // I6: a non-online displayed phase equals the derived phase.
    let phase = current_phase(state);
    if state.shown != Phase::Online {
        assert_eq!(state.shown, phase, "displayed phase drifted from derived phase");
    }
    // I7: a pending phase timer exists exactly for the deferred online -> non-online edge.
    let grace_over = state.drop.is_some_and(|drop| drop.grace_over);
    let expect_phase_timer = state.shown == Phase::Online && phase != Phase::Online && !grace_over;
    assert_eq!(
        phases.len() == 1,
        expect_phase_timer,
        "phase timer gate mismatch (shown={:?}, phase={:?})",
        state.shown,
        phase
    );
    // I8: resumed replay requires a cursor, unless a suspension is keeping stale resume state.
    assert!(
        !state.resumed || state.cursor.is_some() || state.suspended,
        "resumed without cursor outside suspension"
    );
    // I9: a suspended driver is backgrounded.
    assert!(!state.suspended || state.background, "suspended outside background");
    // I10: a drop's origin generation never exceeds the current generation.
    if let Some(drop) = state.drop {
        assert!(drop.origin <= state.generation, "drop origin ahead of generation");
    }
    // I11 is the backoff range checked above.
}

/// Map one real `SyncDriver::step` input to the matching TLA+ action label.
/// A step whose observed projection did not change records no action (the frontier stays put).
fn trace_actions(
    input: &SyncInput,
    before: &State,
    before_obs: &TraceState,
    after_obs: &TraceState,
    now: u64,
) -> Vec<String> {
    if before_obs == after_obs {
        return Vec::new();
    }
    let handle = has_handle(before);
    match input {
        SyncInput::Connect { .. } => vec!["Connect".to_owned()],
        SyncInput::RenewCredential { .. } => vec!["RenewCredential".to_owned()],
        SyncInput::Foreground => vec!["Foreground".to_owned()],
        SyncInput::Background => vec!["Background".to_owned()],
        SyncInput::WakePush => vec!["WakePush".to_owned()],
        SyncInput::EnsureConnected => vec!["EnsureConnected".to_owned()],
        SyncInput::ReconnectNow => vec!["ReconnectNow".to_owned()],
        SyncInput::NetworkPath { up } => vec![if *up {
            "NetworkPathUp".to_owned()
        } else {
            "NetworkPathDown".to_owned()
        }],
        SyncInput::Frame { generation, meta } => {
            assert!(
                *generation == before.generation && handle,
                "state changed from an unaccepted frame"
            );
            let name = match meta.kind {
                FrameKind::Hello => "FrameHello",
                FrameKind::Broadcast => "FrameBroadcast",
                FrameKind::Restarting => "FrameRestarting",
                FrameKind::PrivateExtension => "FramePrivate",
            };
            vec![name.to_owned()]
        }
        SyncInput::SocketHealth { generation, .. } => {
            assert!(
                *generation == before.generation && before.socket == Socket::Connected,
                "state changed from an unaccepted health report"
            );
            vec!["SocketHealth".to_owned()]
        }
        SyncInput::SocketFailed { generation, .. } => {
            assert!(
                *generation == before.generation && handle,
                "state changed from an unaccepted socket failure"
            );
            vec!["SocketFailed".to_owned()]
        }
        SyncInput::Tick { timer } => {
            assert!(
                now >= timer.at && before.timers.contains(timer),
                "state changed from an early or stale tick"
            );
            let name = match timer.kind {
                TimerKind::Reconnect => {
                    assert_eq!(timer.id, before.generation, "reconnect tick names its generation");
                    "TickReconnect"
                }
                TimerKind::Grace => {
                    assert!(
                        before.drop.is_some_and(|drop| drop.origin == timer.id),
                        "grace tick names the drop origin"
                    );
                    "TickGrace"
                }
                TimerKind::Phase => "TickPhase",
                TimerKind::Suspend => "TickSuspend",
            };
            vec![name.to_owned()]
        }
    }
}

struct ScenarioResult {
    name: String,
    records: Vec<TraceCheckpoint>,
    coverage: BTreeMap<String, usize>,
}

struct ScenarioRunner {
    name: String,
    driver: SyncDriver,
    now: u64,
    records: Vec<TraceCheckpoint>,
    coverage: BTreeMap<String, usize>,
    last_obs: TraceState,
}

impl ScenarioRunner {
    fn new(name: &str) -> Self {
        let driver = SyncDriver::new("trace_refinement".to_owned());
        let state = driver.state();
        assert_real_invariants(state, state.generation);
        let obs = observe(state);
        let records = vec![TraceCheckpoint {
            scenario: name.to_owned(),
            seq: 0,
            actions: Vec::new(),
            state: obs.clone(),
        }];
        Self {
            name: name.to_owned(),
            driver,
            now: 0,
            records,
            coverage: BTreeMap::new(),
            last_obs: obs,
        }
    }

    fn state(&self) -> &State {
        self.driver.state()
    }

    fn step(&mut self, now: u64, input: SyncInput) -> Vec<SyncEffect> {
        let before = self.driver.state().clone();
        let before_obs = self.last_obs.clone();
        let effects = self.driver.step(now, input.clone());
        let after = self.driver.state().clone();
        assert_real_invariants(&after, before.generation);
        assert!(
            after.generation <= MAX_GEN,
            "{}: generation {} exceeded modeled bound {MAX_GEN}",
            self.name,
            after.generation
        );
        let after_obs = observe(&after);
        let actions = trace_actions(&input, &before, &before_obs, &after_obs, now);
        if actions.is_empty() {
            assert_eq!(
                after_obs, before_obs,
                "{}: state changed without a modeled action",
                self.name
            );
        }
        for action in &actions {
            *self.coverage.entry(action.clone()).or_default() += 1;
        }
        self.now = now;
        self.records.push(TraceCheckpoint {
            scenario: self.name.clone(),
            seq: self.records.len(),
            actions,
            state: after_obs.clone(),
        });
        self.last_obs = after_obs;
        effects
    }

    fn step_timer(&mut self, timer: Timer) {
        let now = self.now.max(timer.at);
        self.step(now, SyncInput::Tick { timer });
    }

    fn step_due_timer(&mut self, kind: TimerKind) {
        let timer = timer_of(self.state(), kind)
            .unwrap_or_else(|| panic!("{}: no {kind:?} timer in {:?}", self.name, self.state().timers));
        self.step_timer(timer);
    }

    fn finish(self) -> ScenarioResult {
        ScenarioResult {
            name: self.name,
            records: self.records,
            coverage: self.coverage,
        }
    }
}

fn config(credential: u64) -> Config {
    Config { hub: 1, credential }
}

fn jitter(sample: f64) -> Jitter {
    Jitter::try_from(sample).expect("sample in [0, 1)")
}

fn frame(generation: u64, kind: FrameKind, stream: Option<&str>, seq: Option<i64>, resumed: bool) -> SyncInput {
    SyncInput::Frame {
        generation,
        meta: FrameMeta {
            kind,
            stream: stream.map(str::to_owned),
            seq,
            resumed,
        },
    }
}

fn socket_failed(generation: u64, close_code: Option<u16>, http_status: Option<u16>, closed_quiet: bool) -> SyncInput {
    SyncInput::SocketFailed {
        generation,
        close_code,
        http_status,
        closed_quiet,
        jitter: jitter(0.0),
    }
}

fn assert_single_did_connect_refetch(effects: &[SyncEffect], context: &str) {
    let flags: Vec<bool> = effects
        .iter()
        .filter_map(|effect| match effect {
            SyncEffect::DidConnect { refetch, .. } => Some(*refetch),
            _ => None,
        })
        .collect();
    assert_eq!(flags, vec![true], "{context}: first frame must ask the host to refetch");
}

// ---------------------------------------------------------------------------
// Targeted edge scenarios
// ---------------------------------------------------------------------------

fn scenario_connected_resume_and_stale_frames() -> ScenarioResult {
    let mut r = ScenarioRunner::new("connected_resume_and_stale_frames");
    r.step(0, SyncInput::Connect { config: config(1) });
    // First Broadcast frame connects the socket and clears the handshake state.
    r.step(1, frame(1, FrameKind::Broadcast, None, Some(1), false));
    r.step(2, frame(1, FrameKind::Hello, Some("a"), Some(1), false));
    // Same-stream resumed hello keeps the cursor sequence untouched.
    r.step(3, frame(1, FrameKind::Hello, Some("a"), Some(0), true));
    r.step(4, frame(1, FrameKind::Broadcast, Some("ignored"), Some(1), false));
    r.step(5, frame(1, FrameKind::Broadcast, None, Some(0), false));
    r.step(6, frame(1, FrameKind::PrivateExtension, None, Some(7), false));
    // Out-of-order/stale generation frames, health and failure are ignored.
    r.step(7, frame(0, FrameKind::Hello, Some("b"), Some(0), false));
    r.step(
        8,
        SyncInput::SocketHealth {
            generation: 0,
            stalled: true,
        },
    );
    r.step(9, socket_failed(0, None, Some(401), false));
    // A restarting frame flags the next drop; health toggles stalled only while connected.
    r.step(10, frame(1, FrameKind::Restarting, None, Some(1), false));
    r.step(
        11,
        SyncInput::SocketHealth {
            generation: 1,
            stalled: true,
        },
    );
    r.step(
        12,
        SyncInput::SocketHealth {
            generation: 1,
            stalled: false,
        },
    );
    // Reconnecting with the same config keeps the cursor and opens the next generation.
    r.step(13, SyncInput::Connect { config: config(1) });
    r.step(14, frame(2, FrameKind::Hello, Some("a"), Some(1), true));
    r.finish()
}

fn scenario_backoff_reconnect_rejected() -> ScenarioResult {
    let mut r = ScenarioRunner::new("backoff_reconnect_rejected");
    r.step(0, SyncInput::Connect { config: config(1) });
    r.step(10, socket_failed(1, None, None, false));
    let timer = timer_of(r.state(), TimerKind::Reconnect).expect("reconnect timer after failure");
    // An early tick before the deadline is ignored.
    r.step(timer.at - 1, SyncInput::Tick { timer });
    r.step_timer(timer);
    // A refused handshake on the next generation doubles backoff and sets rejected.
    r.step(r.now, socket_failed(2, None, Some(401), false));
    r.finish()
}

fn scenario_rejected_cleared_on_connect() -> ScenarioResult {
    let mut r = ScenarioRunner::new("rejected_cleared_on_connect");
    r.step(0, SyncInput::Connect { config: config(1) });
    r.step(10, socket_failed(1, None, Some(401), false));
    r.step_due_timer(TimerKind::Reconnect);
    // The first frame of the reopened generation clears rejected and resets backoff.
    r.step(r.now, frame(2, FrameKind::Hello, Some("a"), Some(0), false));
    r.finish()
}

fn scenario_drop_grace_restart_recovery() -> ScenarioResult {
    let mut r = ScenarioRunner::new("drop_grace_restart_recovery");
    r.step(0, SyncInput::Connect { config: config(1) });
    r.step(1, frame(1, FrameKind::Hello, Some("a"), Some(0), false));
    r.step(2, frame(1, FrameKind::Restarting, None, Some(1), false));
    r.step(10, socket_failed(1, None, None, false));
    let grace = timer_of(r.state(), TimerKind::Grace).expect("grace timer after live drop");
    r.step_timer(grace);
    r.step_due_timer(TimerKind::Reconnect);
    // The first frame of the recovered generation ends the drop and resumes the cursor.
    r.step(r.now, frame(2, FrameKind::Hello, Some("a"), Some(1), true));
    r.finish()
}

fn scenario_drop_restart_extended() -> ScenarioResult {
    let mut r = ScenarioRunner::new("drop_restart_extended");
    r.step(0, SyncInput::Connect { config: config(1) });
    r.step(1, frame(1, FrameKind::Hello, Some("a"), Some(0), false));
    r.step(10, socket_failed(1, None, None, false));
    r.step_due_timer(TimerKind::Reconnect);
    // A going-away close on the retry generation extends the same drop into its restart window.
    r.step(r.now, socket_failed(2, Some(1001), None, false));
    r.step_due_timer(TimerKind::Grace);
    r.finish()
}

fn scenario_suspend_wake_network_phase() -> ScenarioResult {
    let mut r = ScenarioRunner::new("suspend_wake_network_phase");
    r.step(0, SyncInput::Background);
    // Connect while suspended updates config but opens nothing.
    r.step(1, SyncInput::Connect { config: config(1) });
    r.step(2, SyncInput::WakePush);
    r.step(3, SyncInput::Foreground);
    r.step_due_timer(TimerKind::Suspend);
    r.step(r.now, frame(2, FrameKind::Hello, Some("a"), Some(0), false));
    // Network loss waits while connected; the phase display is debounced by a timer.
    r.step(r.now, SyncInput::NetworkPath { up: false });
    r.step_due_timer(TimerKind::Phase);
    r.step(r.now, SyncInput::NetworkPath { up: true });
    // A stalled connected socket drops the phase to connecting until the heartbeat recovers.
    r.step(
        r.now,
        SyncInput::SocketHealth {
            generation: 2,
            stalled: true,
        },
    );
    r.step_due_timer(TimerKind::Phase);
    r.step(
        r.now,
        SyncInput::SocketHealth {
            generation: 2,
            stalled: false,
        },
    );
    r.finish()
}

fn scenario_stalled_reconnect_now() -> ScenarioResult {
    let mut r = ScenarioRunner::new("stalled_reconnect_now");
    r.step(0, SyncInput::Connect { config: config(1) });
    r.step(1, frame(1, FrameKind::Hello, Some("a"), Some(0), false));
    r.step(
        2,
        SyncInput::SocketHealth {
            generation: 1,
            stalled: true,
        },
    );
    // ReconnectNow opens a fresh generation only because the connected socket is stalled.
    r.step(3, SyncInput::ReconnectNow);
    r.step(
        4,
        SyncInput::SocketHealth {
            generation: 2,
            stalled: true,
        },
    );
    r.step(5, frame(2, FrameKind::Hello, Some("a"), Some(0), false));
    r.step(6, socket_failed(2, None, None, false));
    r.finish()
}

fn scenario_ensure_connected_after_failure() -> ScenarioResult {
    let mut r = ScenarioRunner::new("ensure_connected_after_failure");
    r.step(0, SyncInput::Connect { config: config(1) });
    r.step(1, socket_failed(1, None, None, false));
    // EnsureConnected supersedes the pending reconnect timer with a fresh generation.
    r.step(2, SyncInput::EnsureConnected);
    r.step(3, frame(2, FrameKind::Hello, Some("a"), Some(0), false));
    r.finish()
}

fn scenario_renew_credential() -> ScenarioResult {
    let mut r = ScenarioRunner::new("renew_credential");
    r.step(0, SyncInput::Connect { config: config(1) });
    r.step(1, frame(1, FrameKind::Hello, Some("a"), Some(1), false));
    r.step(2, SyncInput::RenewCredential { old: 1, new: 2 });
    r.step(3, frame(2, FrameKind::Hello, Some("a"), Some(1), true));
    r.finish()
}

fn scenario_config_change_resets_cursor_while_suspended() -> ScenarioResult {
    let mut r = ScenarioRunner::new("config_change_resets_cursor_while_suspended");
    r.step(0, SyncInput::Connect { config: config(1) });
    r.step(1, frame(1, FrameKind::Hello, Some("a"), Some(1), false));
    r.step(2, frame(1, FrameKind::Hello, Some("a"), Some(1), true));
    r.step(3, SyncInput::Background);
    // A different config resets the cursor, but the suspended open does not clear resumed.
    r.step(4, SyncInput::Connect { config: config(2) });
    r.finish()
}

fn scenario_private_extension_first() -> ScenarioResult {
    let mut r = ScenarioRunner::new("private_extension_first");
    r.step(0, SyncInput::Connect { config: config(1) });
    r.step(1, frame(1, FrameKind::PrivateExtension, None, Some(3), false));
    r.step(2, frame(1, FrameKind::PrivateExtension, None, Some(4), false));
    r.step(3, frame(1, FrameKind::Hello, Some("b"), Some(1), false));
    r.finish()
}

fn scenario_empty_stream_hello_never_resumes() -> ScenarioResult {
    let mut r = ScenarioRunner::new("empty_stream_hello_never_resumes");
    r.step(0, SyncInput::Connect { config: config(1) });
    // A fresh driver has no cursor: an empty-stream resumed hello must not resume.
    let effects = r.step(1, frame(1, FrameKind::Hello, Some(""), Some(0), true));
    assert_eq!(r.state().cursor, None);
    assert!(!r.state().resumed);
    assert_single_did_connect_refetch(&effects, "fresh driver");
    // A valid stream establishes the cursor.
    r.step(2, frame(1, FrameKind::Hello, Some("a"), Some(0), false));
    assert_eq!(
        r.state().cursor.as_ref().map(|cursor| cursor.stream.as_str()),
        Some("a")
    );
    // Reconnecting keeps the cursor; an empty-stream resumed hello clears it and refetches.
    r.step(3, SyncInput::Connect { config: config(1) });
    assert!(r.state().cursor.is_some());
    let effects = r.step(4, frame(2, FrameKind::Hello, Some(""), Some(0), true));
    assert_eq!(r.state().cursor, None);
    assert!(!r.state().resumed);
    assert_single_did_connect_refetch(&effects, "reconnecting driver");
    // The same holds on an established connected socket without a new DidConnect.
    r.step(5, frame(2, FrameKind::Hello, Some("a"), Some(1), false));
    let effects = r.step(6, frame(2, FrameKind::Hello, Some(""), Some(0), true));
    assert_eq!(r.state().cursor, None);
    assert!(!r.state().resumed);
    assert!(
        !effects
            .iter()
            .any(|effect| matches!(effect, SyncEffect::DidConnect { .. }))
    );
    r.finish()
}

// ---------------------------------------------------------------------------
// Seeded randomized scenarios
// ---------------------------------------------------------------------------

fn would_exceed_generation(state: &State, input: &SyncInput) -> bool {
    if state.generation < MAX_GEN {
        return false;
    }
    match input {
        SyncInput::Connect { .. } => !state.suspended,
        SyncInput::RenewCredential { old, new } => {
            state
                .config
                .is_some_and(|config| config.credential == *old && old != new)
                && state.socket != Socket::Idle
                && !state.suspended
        }
        SyncInput::Foreground => state.config.is_some() && !has_handle(state),
        SyncInput::Background => true,
        SyncInput::WakePush => state.config.is_some() && !has_handle(state),
        SyncInput::EnsureConnected => state.config.is_some() && !has_handle(state) && !state.suspended,
        SyncInput::ReconnectNow => {
            state.config.is_some() && !state.suspended && (state.socket != Socket::Connected || state.stalled)
        }
        SyncInput::NetworkPath { up } => {
            *up && !state.network_up
                && state.config.is_some()
                && !state.suspended
                && (state.socket != Socket::Connected || state.stalled)
        }
        SyncInput::Frame { .. } | SyncInput::SocketHealth { .. } | SyncInput::SocketFailed { .. } => false,
        SyncInput::Tick { timer } => {
            if !state.timers.contains(timer) {
                return false;
            }
            match timer.kind {
                TimerKind::Reconnect if timer.id == state.generation => state.config.is_some() && !state.suspended,
                TimerKind::Suspend => state.background,
                _ => false,
            }
        }
    }
}

fn run_random_scenario(seed: u64) -> ScenarioResult {
    let mut rng = Rng::new(0xA100 + seed);
    let mut runner = ScenarioRunner::new(&format!("random_{seed:02}"));
    let mut stale_timers: Vec<Timer> = Vec::new();

    for _ in 0..32 {
        let before = runner.state().clone();
        let mut candidate = match rng.below(14) {
            0 => SyncInput::Connect {
                config: config(1 + rng.below(2)),
            },
            1 => SyncInput::RenewCredential {
                old: 1 + rng.below(2),
                new: 1 + rng.below(2),
            },
            2 => SyncInput::Foreground,
            3 => SyncInput::Background,
            4 => SyncInput::WakePush,
            5 => SyncInput::EnsureConnected,
            6 => SyncInput::ReconnectNow,
            7 => SyncInput::NetworkPath { up: rng.bool() },
            8 => {
                let generation = if rng.chance(4) {
                    if before.generation == 0 {
                        1
                    } else {
                        before.generation - 1
                    }
                } else {
                    before.generation
                };
                let kind = match rng.below(4) {
                    0 => FrameKind::Hello,
                    1 => FrameKind::Broadcast,
                    2 => FrameKind::Restarting,
                    _ => FrameKind::PrivateExtension,
                };
                let stream: Option<String> = match rng.below(4) {
                    0 => Some("a".to_string()),
                    1 => Some("b".to_string()),
                    2 => Some("".to_string()),
                    _ => None,
                };
                let seq = if rng.bool() { Some(rng.below(2) as i64) } else { None };
                frame(generation, kind, stream.as_deref(), seq, rng.bool())
            }
            9 => {
                let generation = if rng.chance(4) {
                    before.generation + 1
                } else {
                    before.generation
                };
                SyncInput::SocketHealth {
                    generation,
                    stalled: rng.bool(),
                }
            }
            10 => {
                let generation = if rng.chance(4) {
                    before.generation + 1
                } else {
                    before.generation
                };
                let close_code = match rng.below(3) {
                    0 => Some(1001),
                    1 => Some(1006),
                    _ => None,
                };
                let http_status = if rng.chance(4) { Some(401) } else { None };
                SyncInput::SocketFailed {
                    generation,
                    close_code,
                    http_status,
                    closed_quiet: rng.bool(),
                    jitter: rng.jitter(),
                }
            }
            11 => {
                // Due or early tick of a real timer when one exists; otherwise a stale ticket.
                if !before.timers.is_empty() && rng.below(4) != 0 {
                    let timer = before.timers[rng.below(before.timers.len() as u64) as usize];
                    if rng.chance(4) && timer.at > runner.now {
                        runner.step(runner.now, SyncInput::Tick { timer });
                        continue;
                    }
                    if would_exceed_generation(&before, &SyncInput::Tick { timer }) {
                        if timer.at > runner.now {
                            runner.step(runner.now, SyncInput::Tick { timer });
                            continue;
                        }
                        SyncInput::SocketHealth {
                            generation: before.generation + 1,
                            stalled: false,
                        }
                    } else {
                        let now = runner.now.max(timer.at).saturating_add(rng.below(4));
                        runner.step(now, SyncInput::Tick { timer });
                        continue;
                    }
                } else {
                    let stale = stale_timers
                        .iter()
                        .copied()
                        .rev()
                        .find(|timer| !before.timers.contains(timer))
                        .unwrap_or(Timer {
                            kind: TimerKind::Suspend,
                            id: 9_999,
                            at: 0,
                        });
                    let now = runner.now.max(stale.at).saturating_add(rng.below(3));
                    runner.step(now, SyncInput::Tick { timer: stale });
                    continue;
                }
            }
            _ => SyncInput::NetworkPath { up: rng.bool() },
        };
        if matches!(candidate, SyncInput::WakePush) && suspend_timer_count(&before) >= MAX_SUSPEND {
            candidate = SyncInput::SocketHealth {
                generation: before.generation + 1,
                stalled: false,
            };
        }
        if would_exceed_generation(&before, &candidate) {
            candidate = SyncInput::SocketHealth {
                generation: before.generation + 1,
                stalled: false,
            };
        }
        let delta = if rng.chance(4) {
            rng.below(500)
        } else {
            rng.below(35_000)
        };
        let now = runner.now.saturating_add(delta);
        runner.step(now, candidate);

        let after = runner.state();
        for timer in &before.timers {
            if !after.timers.contains(timer) {
                stale_timers.push(*timer);
            }
        }
        if stale_timers.len() > 32 {
            stale_timers.remove(0);
        }
    }
    runner.finish()
}

fn all_scenarios() -> Vec<ScenarioResult> {
    let mut results = vec![
        scenario_connected_resume_and_stale_frames(),
        scenario_backoff_reconnect_rejected(),
        scenario_rejected_cleared_on_connect(),
        scenario_drop_grace_restart_recovery(),
        scenario_drop_restart_extended(),
        scenario_suspend_wake_network_phase(),
        scenario_stalled_reconnect_now(),
        scenario_ensure_connected_after_failure(),
        scenario_renew_credential(),
        scenario_config_change_resets_cursor_while_suspended(),
        scenario_private_extension_first(),
        scenario_empty_stream_hello_never_resumes(),
    ];
    for seed in 0..10u64 {
        results.push(run_random_scenario(seed));
    }
    results
}

fn append_jsonl_trace(path: &Path, results: &[ScenarioResult]) {
    if let Some(parent) = path.parent()
        && !parent.as_os_str().is_empty()
    {
        std::fs::create_dir_all(parent).expect("create trace parent dir");
    }
    let mut file = OpenOptions::new()
        .create(true)
        .append(true)
        .open(path)
        .expect("open append trace file");
    for result in results {
        for checkpoint in &result.records {
            let line = serde_json::to_string(checkpoint).expect("serialize checkpoint");
            writeln!(file, "{line}").expect("write checkpoint");
        }
    }
}

fn write_traces_to(out: &str, results: &[ScenarioResult]) -> Option<PathBuf> {
    let out = out.trim();
    if out.is_empty() {
        return None;
    }
    let path = PathBuf::from(out);
    if path.extension().is_some_and(|ext| ext == "jsonl") {
        append_jsonl_trace(&path, results);
        return Some(path);
    }
    std::fs::create_dir_all(&path).expect("create trace directory");
    for result in results {
        let file_path = path.join(format!("{}.jsonl", result.name));
        let mut file = std::fs::File::create(&file_path).expect("create scenario trace file");
        for checkpoint in &result.records {
            let line = serde_json::to_string(checkpoint).expect("serialize checkpoint");
            writeln!(file, "{line}").expect("write checkpoint");
        }
    }
    Some(path)
}

fn write_traces(results: &[ScenarioResult]) -> Option<PathBuf> {
    let out = std::env::var(TRACE_ENV).unwrap_or_default();
    write_traces_to(&out, results)
}

fn non_empty_line_count(path: &Path) -> Option<usize> {
    match std::fs::read_to_string(path) {
        Ok(records) => Some(records.lines().filter(|line| !line.is_empty()).count()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => None,
        Err(error) => panic!("read trace file {}: {error}", path.display()),
    }
}

struct TempTraceFile(PathBuf);

impl Drop for TempTraceFile {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self.0);
    }
}

/// Bounded exhaustive property: an empty-stream hello behaves identically to an absent-stream hello
/// in every cursor state, never resumes and always asks the host to refetch on a first frame.
#[test]
fn empty_stream_hello_matches_absent_stream_property() {
    #[derive(Clone, Copy)]
    enum Setup {
        Fresh,
        ReconnectWithCursor,
        ConnectedWithCursor,
    }

    let setups = [Setup::Fresh, Setup::ReconnectWithCursor, Setup::ConnectedWithCursor];
    let mut cases = 0;
    let mut fresh_first_frames = 0;
    let mut established_first_frames = 0;
    let mut established_connected = 0;
    for setup in setups {
        for seq in [None, Some(0), Some(1)] {
            for resumed in [false, true] {
                let run = |stream: Option<&str>| {
                    let mut driver = SyncDriver::new("trace_refinement".to_owned());
                    driver.step(0, SyncInput::Connect { config: config(1) });
                    match setup {
                        Setup::Fresh => {}
                        Setup::ReconnectWithCursor => {
                            driver.step(1, frame(1, FrameKind::Hello, Some("a"), Some(0), false));
                            driver.step(2, SyncInput::Connect { config: config(1) });
                        }
                        Setup::ConnectedWithCursor => {
                            driver.step(1, frame(1, FrameKind::Hello, Some("a"), Some(0), false));
                        }
                    }
                    let before = driver.state().clone();
                    let effects = driver.step(3, frame(before.generation, FrameKind::Hello, stream, seq, resumed));
                    (driver, effects, before)
                };
                let (empty_driver, empty_effects, before) = run(Some(""));
                let (absent_driver, absent_effects, _) = run(None);
                assert_eq!(
                    empty_driver.state(),
                    absent_driver.state(),
                    "empty stream state diverged from absent stream"
                );
                assert_eq!(
                    empty_effects, absent_effects,
                    "empty stream effects diverged from absent stream"
                );
                let after = empty_driver.state();
                assert!(after.cursor.is_none(), "empty stream hello must clear the cursor");
                assert!(!after.resumed, "empty stream hello must never resume");
                assert!(
                    !after.resumed || after.cursor.is_some() || after.suspended,
                    "I8 violated: resumed without a cursor outside suspension"
                );
                assert_real_invariants(after, before.generation);
                if before.socket == Socket::Connecting {
                    assert_single_did_connect_refetch(&empty_effects, "property first frame");
                    if before.cursor.is_none() {
                        fresh_first_frames += 1;
                    } else {
                        established_first_frames += 1;
                    }
                } else {
                    assert_eq!(before.socket, Socket::Connected);
                    assert!(before.cursor.is_some(), "closed-socket cursor setup must hold a cursor");
                    assert!(
                        !empty_effects
                            .iter()
                            .any(|effect| matches!(effect, SyncEffect::DidConnect { .. })),
                        "an already connected socket must not emit DidConnect"
                    );
                    established_connected += 1;
                }
                cases += 1;
            }
        }
    }
    assert_eq!(cases, 18, "bounded matrix must cover every setup, seq and resumed flag");
    assert_eq!(fresh_first_frames, 6, "fresh cursor hits");
    assert_eq!(established_first_frames, 6, "reconnecting cursor hits");
    assert_eq!(established_connected, 6, "connected cursor hits");
}

#[test]
fn sync_driver_trace_scenarios_self_check_and_cover_actions() {
    let first = all_scenarios();
    let second = all_scenarios();
    assert_eq!(first.len(), second.len(), "scenario count must be stable");
    let mut coverage: BTreeMap<String, usize> = BTreeMap::new();
    for (left, right) in first.iter().zip(&second) {
        assert_eq!(left.name, right.name, "scenario names must be deterministic");
        assert_eq!(
            left.records, right.records,
            "{}: identical inputs must yield identical trace checkpoints",
            left.name
        );
        assert!(!left.records.is_empty(), "{}: empty trace", left.name);
        for checkpoint in &left.records {
            assert_eq!(checkpoint.scenario, left.name);
        }
        for (action, count) in &left.coverage {
            *coverage.entry(action.clone()).or_default() += count;
        }
    }
    let missing: BTreeSet<&str> = ACTIONS
        .iter()
        .copied()
        .filter(|action| !coverage.contains_key(*action))
        .collect();
    assert!(
        missing.is_empty(),
        "scenario corpus did not exercise every modeled action: {missing:?}; coverage={coverage:?}"
    );
    let total_checkpoints: usize = first.iter().map(|result| result.records.len()).sum();
    assert!(
        total_checkpoints >= 400,
        "scenario corpus unexpectedly short: {total_checkpoints} checkpoints"
    );
}

#[test]
fn sync_driver_trace_export_is_opt_in() {
    let results = all_scenarios();
    let expected: usize = results.iter().map(|result| result.records.len()).sum();
    let out = std::env::var(TRACE_ENV).unwrap_or_default();
    let trimmed = out.trim();
    let append_mode = trimmed.ends_with(".jsonl");
    let before_lines = if append_mode {
        non_empty_line_count(Path::new(trimmed)).unwrap_or(0)
    } else {
        0
    };
    if let Some(path) = write_traces(&results) {
        if append_mode {
            let after_lines = non_empty_line_count(&path).expect("read append trace");
            assert_eq!(
                after_lines - before_lines,
                expected,
                "append trace must grow by every checkpoint"
            );
        } else {
            for result in &results {
                let file = path.join(format!("{}.jsonl", result.name));
                let records = std::fs::read_to_string(&file).expect("read scenario trace");
                let lines = records.lines().filter(|line| !line.is_empty()).count();
                assert_eq!(lines, result.records.len(), "{}: checkpoint count", result.name);
            }
        }
    }
}

#[test]
fn jsonl_append_trace_grows_by_exact_checkpoint_count_per_call() {
    let results = all_scenarios();
    let expected: usize = results.iter().map(|result| result.records.len()).sum();
    let unique = format!(
        "persona-sync-trace-append-{}-{}.jsonl",
        std::process::id(),
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .expect("system clock after epoch")
            .as_nanos()
    );
    let path = std::env::temp_dir().join(unique);
    let _ = std::fs::remove_file(&path);
    let _guard = TempTraceFile(path.clone());
    let target = path.to_str().expect("temp path is valid UTF-8");

    let first = write_traces_to(target, &results).expect(".jsonl path returns the append target");
    assert_eq!(first, path);
    assert_eq!(
        non_empty_line_count(&path),
        Some(expected),
        "first append must write every checkpoint"
    );

    let second = write_traces_to(target, &results).expect(".jsonl path returns the append target");
    assert_eq!(second, path);
    assert_eq!(
        non_empty_line_count(&path),
        Some(expected * 2),
        "second append must grow by the same checkpoint count"
    );
}
