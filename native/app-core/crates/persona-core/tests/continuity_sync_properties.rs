//! Bounded property tests for the continuity reducer, the sync driver and snapshot restore.
//!
//! The fixture replays in `continuity_fixtures.rs` and `sync_driver.rs` pin exact, hand-sourced outputs. This file
//! generates seeded sequences around those examples and checks invariants that must hold for every one of them:
//!
//! - **Continuity** (`Reducer`): batch item order does not change the result for distinct keys, overlapping or
//!   repeated batches do not duplicate items or regress `covered`, duplicate ids keep the newest copy, and the
//!   committed watermark stays strictly below `covered`.
//! - **Sync driver** (`SyncDriver`): connecting backoff doubles up to its cap, rejected retries wait at least a
//!   minute, link-drop and restart retry delays stay inside their documented windows, timers are unique by kind
//!   and only fire on their exact ticket at or after the deadline, stale inputs are ignored, and a successful
//!   hello ends the drop and resets backoff.
//! - **Snapshot restore** (`Reducer::restore` / `Session::restore`): restoring the public snapshot fields preserves
//!   items byte for byte and in order, keeps `history`, `covered`, `has_more` and `loaded_once`, clamps a negative
//!   `covered`, and does not treat cached state as a received backlog or keep live synthetic transients.
//!
//! Bounded by construction: SplitMix64 over a fixed seed corpus, at most a few thousand steps per test, no external
//! crates, no IO, no clock and no network. It runs in milliseconds in debug and release.

use std::collections::{HashMap, HashSet};

use persona_core::Item;
use persona_core::continuity::{Batch, Gap, Reducer, Request, Session};
use persona_core::sync::{
    Config, FrameKind, FrameMeta, Jitter, Message, Phase, Socket, State, SyncDriver, SyncEffect, SyncInput, Timer,
    TimerKind,
};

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

    fn range(&mut self, low: i64, high_inclusive: i64) -> i64 {
        assert!(low <= high_inclusive, "empty range");
        low + self.below((high_inclusive - low + 1) as u64) as i64
    }

    fn chance(&mut self, one_in: u64) -> bool {
        self.below(one_in) == 0
    }

    fn bool(&mut self) -> bool {
        self.next_u64() & 1 == 1
    }

    fn jitter(&mut self) -> Jitter {
        let sample = match self.below(8) {
            0 => 0.0,
            1 => 0.999,
            _ => self.below(1000) as f64 / 1000.0,
        };
        Jitter::try_from(sample).expect("generated jitter is in [0, 1)")
    }
}

// ---------------------------------------------------------------------------
// Continuity reducer properties
// ---------------------------------------------------------------------------

fn item_json(id: &str, seq: i64, role: &str, kind: &str, text: &str) -> String {
    serde_json::json!({
        "id": id,
        "seq": seq,
        "role": role,
        "kind": kind,
        "text": text,
    })
    .to_string()
}

fn line_item(seq: i64, part: i64, kind: &str, text: &str) -> String {
    item_json(&format!("{seq}#{part}"), seq, "assistant", kind, text)
}

fn parse_items(raw: &[String]) -> Vec<Item> {
    let json = format!("[{}]", raw.join(","));
    Item::list_from_json(&json).expect("generated items are valid JSON")
}

fn item_ids(reducer: &Reducer) -> Vec<String> {
    reducer.items().iter().map(|item| item.id.clone()).collect()
}

fn raw_items(reducer: &Reducer) -> Vec<String> {
    reducer.items().iter().map(|item| item.json().to_owned()).collect()
}

/// A batch with a fixed history and span, and no synthetic watermark, re-read marker or extra flags.
fn plain_batch(raw: Vec<String>, to_seq: i64) -> Batch {
    Batch {
        items: parse_items(&raw),
        history: Some("h1".into()),
        from_seq: None,
        to_seq: Some(to_seq),
        committed_to_seq: None,
        ..Batch::default()
    }
}

#[test]
fn reducer_batches_are_order_independent_and_overlap_idempotent() {
    for seed in 0..24u64 {
        let mut rng = Rng::new(0x1000 + seed);
        let count = 6 + rng.below(7) as i64; // 6..=12 items, one distinct key per seq
        let kinds = ["text", "thinking", "tool_use"];
        let base: Vec<String> = (1..=count)
            .map(|seq| {
                let kind = kinds[rng.below(3) as usize];
                line_item(seq, 0, kind, &format!("seed {seed} line {seq} v{}", rng.below(1000)))
            })
            .collect();

        // Three sorted batches with adjacent ranges overlapping by at least one line. Every arrival order
        // covers the same union, so the final list, coverage and history must agree for all six permutations.
        let first_end = 2 + rng.below((count - 3) as u64) as i64;
        let second_end = (first_end + 1 + rng.below(2) as i64).min(count - 1);
        let ranges = [
            (1usize, first_end as usize),
            (first_end as usize - 1, second_end as usize),
            (second_end as usize - 1, count as usize),
        ];
        let permutations: [[usize; 3]; 6] = [[0, 1, 2], [0, 2, 1], [1, 0, 2], [1, 2, 0], [2, 0, 1], [2, 1, 0]];
        let mut expected_view = None;
        for order in permutations {
            let mut reducer = Reducer::new();
            for batch_index in order {
                let (start, end) = ranges[batch_index];
                let raw = base[start - 1..end].to_vec();
                assert_eq!(
                    reducer.apply(plain_batch(raw, end as i64)),
                    Gap::None,
                    "seed {seed}: order {order:?} batch {batch_index}"
                );
            }
            let view = (item_ids(&reducer), raw_items(&reducer), reducer.covered());
            match &expected_view {
                None => expected_view = Some(view),
                Some(expected) => assert_eq!(&view, expected, "seed {seed}: order {order:?} diverged"),
            }
            let expected_ids: Vec<String> = (1..=count).map(|seq| format!("{seq}#0")).collect();
            assert_eq!(item_ids(&reducer), expected_ids);
            assert_eq!(reducer.history(), Some("h1"));
            assert_eq!(reducer.has_more(), None);
            assert!(!reducer.loaded_once());
            assert_eq!(reducer.committed_to_seq(), None);
        }
        let mut forward = Reducer::new();
        for (start, end) in ranges {
            assert_eq!(
                forward.apply(plain_batch(base[start - 1..end].to_vec(), end as i64)),
                Gap::None
            );
        }
        assert_eq!(raw_items(&forward), base);
        assert_eq!(forward.covered(), count);

        // Re-applying the same and overlapping batches is exact: no duplicate items and covered never regresses.
        let after_all = (item_ids(&forward), raw_items(&forward), forward.covered());
        for (start, end) in ranges {
            assert_eq!(
                forward.apply(plain_batch(base[start - 1..end].to_vec(), end as i64)),
                Gap::None
            );
            assert_eq!(
                (item_ids(&forward), raw_items(&forward), forward.covered()),
                after_all,
                "seed {seed}: reapplying [{start}, {end}] must be idempotent"
            );
        }
        assert_eq!(forward.covered(), count);
        assert_eq!(forward.items().len(), base.len());
    }
}

#[test]
fn reducer_keeps_newest_copy_for_duplicate_ids_and_never_duplicates_items() {
    for seed in 0..24u64 {
        let mut rng = Rng::new(0x2000 + seed);
        let mut reducer = Reducer::new();
        let mut expected: HashMap<String, (i64, String)> = HashMap::new();
        for round in 0..7 {
            let upper = reducer.covered().saturating_add(1).max(1);
            let count = 1 + rng.below(7) as usize;
            let mut raw = Vec::new();
            let mut newest_in_batch: HashMap<String, (i64, String)> = HashMap::new();
            let mut max_seq = 0;
            for _ in 0..count {
                let seq = rng.range(1, upper);
                let part = rng.below(2) as i64;
                let id = format!("{seq}#{part}");
                let kind = ["text", "thinking", "tool_use"][rng.below(3) as usize];
                let json = item_json(
                    &id,
                    seq,
                    "assistant",
                    kind,
                    &format!("round {round} seed {seed} v{}", rng.below(50)),
                );
                raw.push(json.clone());
                newest_in_batch.insert(id.clone(), (seq, json));
                max_seq = max_seq.max(seq);
                // A duplicate within the same batch, sometimes non-adjacent, must win over its earlier copy.
                if rng.chance(3) {
                    let other_kind = ["text", "thinking", "tool_use"][rng.below(3) as usize];
                    let duplicate = item_json(
                        &id,
                        seq,
                        "assistant",
                        other_kind,
                        &format!("round {round} seed {seed} dup {}", rng.below(1000)),
                    );
                    raw.push(duplicate.clone());
                    newest_in_batch.insert(id.clone(), (seq, duplicate));
                }
            }
            let to_seq = max_seq + rng.below(3) as i64;
            let gap = reducer.apply(Batch {
                items: parse_items(&raw),
                history: Some("h1".into()),
                from_seq: None,
                to_seq: Some(to_seq),
                committed_to_seq: None,
                backlog: rng.bool(),
                has_more: if rng.chance(2) { Some(rng.bool()) } else { None },
                more_after: false,
            });
            assert_eq!(
                gap,
                Gap::None,
                "seed {seed} round {round}: a spanning batch never asks for a gap"
            );
            expected.extend(newest_in_batch);

            let ids = item_ids(&reducer);
            let unique: HashSet<&str> = ids.iter().map(String::as_str).collect();
            assert_eq!(
                unique.len(),
                ids.len(),
                "seed {seed} round {round}: duplicate ids after apply: {ids:?}"
            );
            for item in reducer.items() {
                let (seq, json) = expected
                    .get(&item.id)
                    .unwrap_or_else(|| panic!("seed {seed} round {round}: unexpected id {}", item.id));
                assert_eq!(item.seq, *seq, "seed {seed} round {round}: seq for {}", item.id);
                assert_eq!(
                    item.json(),
                    json.as_str(),
                    "seed {seed} round {round}: the newest copy must win for {}",
                    item.id
                );
            }
            assert_eq!(
                reducer.items().len(),
                expected.len(),
                "seed {seed} round {round}: every applied id stays present when batches overlap"
            );
            let keys: Vec<(i64, i64)> = reducer.items().iter().map(|item| (item.seq, item.part())).collect();
            assert!(
                keys.windows(2).all(|pair| pair[0] < pair[1]),
                "seed {seed} round {round}: items must be ordered by (seq, part): {keys:?}"
            );
            assert!(reducer.covered() >= to_seq);
        }
    }
}

#[test]
fn reducer_watermark_is_monotone_and_committed_stays_below_covered() {
    for seed in 0..32u64 {
        let mut rng = Rng::new(0x3000 + seed);
        let mut reducer = Reducer::new();
        if rng.bool() {
            let count = rng.below(5) as i64;
            let raw: Vec<String> = (1..=count)
                .map(|seq| line_item(seq, 0, "text", &format!("restored {seq}")))
                .collect();
            let covered = rng.range(0, 8);
            reducer.restore(
                parse_items(&raw),
                Some("h1".into()),
                covered,
                if rng.chance(2) { Some(rng.bool()) } else { None },
                rng.bool(),
            );
        }
        for step in 0..28 {
            let covered_before = reducer.covered();
            let to_seq = rng.range(0, 14);
            let from_seq = if rng.chance(2) {
                Some(rng.range(0, to_seq))
            } else {
                None
            };
            let low = from_seq.map_or(1, |from| from + 1);
            let item_count = if low > to_seq { 0 } else { rng.below(5) as usize };
            let mut raw = Vec::new();
            for _ in 0..item_count {
                let seq = rng.range(low, to_seq);
                let part = rng.below(2) as i64;
                let kind = ["text", "thinking", "tool_use"][rng.below(3) as usize];
                raw.push(line_item(
                    seq,
                    part,
                    kind,
                    &format!("seed {seed} step {step} v{}", rng.below(500)),
                ));
            }
            raw.sort();
            let committed_to_seq = match rng.below(4) {
                0 => None,
                1 => Some(-1),
                _ => Some(rng.range(0, to_seq + 2)),
            };
            let history = if rng.chance(2) { Some("h1".to_owned()) } else { None };
            let backlog = rng.bool();
            let has_more = if rng.chance(2) { Some(rng.bool()) } else { None };
            let more_after = rng.chance(3);
            let gap = reducer.apply(Batch {
                items: parse_items(&raw),
                history,
                from_seq,
                to_seq: Some(to_seq),
                committed_to_seq,
                backlog,
                has_more,
                more_after,
            });
            if from_seq.is_none() {
                assert_eq!(
                    gap,
                    Gap::None,
                    "seed {seed} step {step}: a spanning batch without from_seq never reports a gap"
                );
            }
            assert!(
                reducer.covered() >= covered_before,
                "seed {seed} step {step}: covered regressed from {covered_before} to {}",
                reducer.covered()
            );
            if let Some(committed) = reducer.committed_to_seq() {
                assert!(
                    committed >= 0 && committed < reducer.covered(),
                    "seed {seed} step {step}: committed {committed} must stay in [0, {})",
                    reducer.covered()
                );
            }
            assert_eq!(
                reducer.stable_covered(),
                reducer
                    .committed_to_seq()
                    .map_or(reducer.covered(), |committed| committed.min(reducer.covered())),
                "seed {seed} step {step}: stable_covered derives from committed_to_seq"
            );
            assert!(reducer.stable_covered() <= reducer.covered());
            assert!(reducer.stable_covered() >= 0);
        }
    }
}

#[test]
fn session_reconnect_and_catch_up_anchor_at_the_stable_watermark() {
    for seed in 0..16u64 {
        let mut rng = Rng::new(0x3500 + seed);
        let mut session = Session::new();
        let committed = rng.range(0, 5);
        let covered = committed + rng.range(0, 5);
        let has_synthetic = committed < covered;
        let raw: Vec<String> = (1..=covered.max(1))
            .map(|seq| line_item(seq, 0, "text", &format!("seed {seed} line {seq}")))
            .collect();
        let step = session.latest(Batch {
            items: parse_items(&raw),
            history: Some("h1".into()),
            from_seq: None,
            to_seq: Some(covered),
            committed_to_seq: has_synthetic.then_some(committed),
            backlog: true,
            has_more: Some(rng.bool()),
            more_after: false,
        });
        assert_eq!(step.gap, Some(Gap::None));
        let expected_anchor = if has_synthetic { committed } else { covered };
        assert_eq!(session.reducer().stable_covered(), expected_anchor);
        assert_eq!(
            session.reconnect().requests,
            vec![Request::Subscribe {
                since_seq: (expected_anchor > 0).then_some(expected_anchor),
                fold_work: true,
            }],
            "seed {seed}: reconnect anchors at the stable watermark"
        );
        if has_synthetic {
            assert_eq!(session.reducer().covered(), covered);
            assert_eq!(session.reducer().committed_to_seq(), Some(committed));
        } else {
            assert_eq!(session.reducer().committed_to_seq(), None);
        }
    }
}

// ---------------------------------------------------------------------------
// Sync driver properties
// ---------------------------------------------------------------------------

fn reconnect_timer(effects: &[SyncEffect]) -> Timer {
    let timers: Vec<Timer> = effects
        .iter()
        .filter_map(|effect| match effect {
            SyncEffect::Schedule { timer } if timer.kind == TimerKind::Reconnect => Some(*timer),
            _ => None,
        })
        .collect();
    assert_eq!(
        timers.len(),
        1,
        "a failure schedules exactly one reconnect timer: {effects:?}"
    );
    timers[0]
}

#[test]
fn sync_driver_connecting_backoff_doubles_to_cap_and_rejection_waits_a_minute() {
    for seed in 0..16u64 {
        let mut rng = Rng::new(0x4000 + seed);
        let config = Config { hub: 1, credential: 1 };
        let mut driver = SyncDriver::new("v1".into());
        let mut now = 0u64;
        driver.step(now, SyncInput::Connect { config });
        let mut expected_backoff = 1_000u64;
        for round in 0..10 {
            let generation = driver.state().generation;
            assert_eq!(driver.state().socket, Socket::Connecting, "seed {seed} round {round}");
            let rejected = rng.chance(3);
            now = now.saturating_add(1 + rng.below(5_000));
            let jitter = rng.jitter();
            let effects = driver.step(
                now,
                SyncInput::SocketFailed {
                    generation,
                    close_code: None,
                    http_status: rejected.then_some(401),
                    closed_quiet: false,
                    jitter,
                },
            );
            // None of these failures happens on a live socket, so there is no drop: delay is the backoff itself.
            let delay = if rejected {
                expected_backoff.max(60_000)
            } else {
                expected_backoff
            };
            let expected_timer = Timer {
                kind: TimerKind::Reconnect,
                id: generation,
                at: now + delay,
            };
            assert_eq!(reconnect_timer(&effects), expected_timer, "seed {seed} round {round}");
            let stored: Vec<Timer> = driver
                .state()
                .timers
                .iter()
                .copied()
                .filter(|timer| timer.kind == TimerKind::Reconnect)
                .collect();
            assert_eq!(stored, vec![expected_timer]);
            assert_eq!(driver.state().backoff_ms, (expected_backoff * 2).min(20_000));
            assert_eq!(driver.state().socket, Socket::Failed);
            assert_eq!(driver.state().rejected, rejected);
            assert!(driver.state().drop.is_none());

            let before = driver.state().clone();
            let early = driver.step(expected_timer.at - 1, SyncInput::Tick { timer: expected_timer });
            assert!(
                early.is_empty(),
                "seed {seed} round {round}: early tick must be ignored"
            );
            assert_eq!(
                driver.state(),
                &before,
                "seed {seed} round {round}: early tick changed state"
            );

            let reopened = driver.step(expected_timer.at, SyncInput::Tick { timer: expected_timer });
            assert!(
                reopened.iter().any(|effect| matches!(
                    effect,
                    SyncEffect::OpenSocket { generation: g, config: c, .. } if *g == generation + 1 && *c == config
                )),
                "seed {seed} round {round}: reconnect tick must open the next generation"
            );
            assert_eq!(driver.state().generation, generation + 1);
            assert_eq!(driver.state().socket, Socket::Connecting);
            assert_eq!(driver.state().backoff_ms, (expected_backoff * 2).min(20_000));
            now = expected_timer.at;
            expected_backoff = (expected_backoff * 2).min(20_000);
        }
    }
}

#[test]
fn sync_driver_drop_backoff_bounds_and_recovery() {
    for seed in 0..16u64 {
        let mut rng = Rng::new(0x5000 + seed);
        let config = Config { hub: 1, credential: 1 };
        let mut driver = SyncDriver::new("seed".into());
        let mut now = 0u64;
        driver.step(now, SyncInput::Connect { config });
        let generation = driver.state().generation;
        let connected = driver.step(
            now,
            SyncInput::Frame {
                generation,
                meta: FrameMeta {
                    kind: FrameKind::Hello,
                    stream: Some("s".into()),
                    seq: Some(1),
                    resumed: false,
                },
            },
        );
        assert!(
            connected
                .iter()
                .any(|effect| matches!(effect, SyncEffect::DidConnect { .. }))
        );
        assert_eq!(driver.state().socket, Socket::Connected);

        for attempt in 0..10 {
            if driver.state().socket == Socket::Connected && rng.chance(3) {
                let generation = driver.state().generation;
                driver.step(
                    now,
                    SyncInput::Frame {
                        generation,
                        meta: FrameMeta {
                            kind: FrameKind::Restarting,
                            stream: None,
                            seq: Some(attempt as i64),
                            resumed: false,
                        },
                    },
                );
                assert!(driver.state().restart_notice, "a restarting notice flags the next drop");
            }
            now = now.saturating_add(rng.below(4_000));
            let before = driver.state().clone();
            let generation = before.generation;
            let close_code = match rng.below(4) {
                0 => Some(1001),
                1 => Some(1006),
                _ => None,
            };
            let closed_quiet = rng.bool();
            let http_status = if rng.chance(5) { Some(401) } else { None };
            let jitter = rng.jitter();
            let down = driver.step(
                now,
                SyncInput::SocketFailed {
                    generation,
                    close_code,
                    http_status,
                    closed_quiet,
                    jitter,
                },
            );
            let after = driver.state();
            let rejected = http_status == Some(401);
            assert_eq!(after.socket, Socket::Failed, "seed {seed} attempt {attempt}");
            assert_eq!(after.rejected, rejected);
            assert_eq!(after.generation, generation);
            let timer = reconnect_timer(&down);
            assert_eq!(timer.id, generation);
            let delay = timer.at - now;
            let drop = after.drop.expect("a failure from a live socket keeps a drop");
            if rejected {
                assert!(delay >= 60_000, "seed {seed} attempt {attempt}: rejected delay {delay}");
            } else if drop.restart && now.saturating_sub(drop.since) < 30_000 {
                let (low, high) = if drop.fast_tries == 1 { (150, 400) } else { (500, 1_000) };
                assert!(
                    (low..high).contains(&delay),
                    "seed {seed} attempt {attempt}: fast retry delay {delay} outside [{low}, {high})"
                );
            } else if drop.tries == 1 {
                assert!(
                    (300..600).contains(&delay),
                    "seed {seed} attempt {attempt}: first retry delay {delay}"
                );
            } else {
                let backoff_attempt = drop.tries - 1;
                let base = (1_000u64 << (backoff_attempt - 1).min(5)).min(20_000);
                let low = (base as f64 * 0.8) as u64;
                let high = (base as f64 * 1.2).ceil() as u64;
                assert!(
                    (low..high).contains(&delay),
                    "seed {seed} attempt {attempt}: retry delay {delay} outside [{low}, {high}) for base {base}"
                );
            }
            let grace: Vec<Timer> = after
                .timers
                .iter()
                .copied()
                .filter(|timer| timer.kind == TimerKind::Grace)
                .collect();
            assert_eq!(grace.len(), 1, "seed {seed} attempt {attempt}: one grace timer");
            let expected_grace_at = drop.since + if drop.restart { 30_000 } else { 8_000 };
            assert_eq!(
                grace[0],
                Timer {
                    kind: TimerKind::Grace,
                    id: drop.origin,
                    at: expected_grace_at,
                }
            );
            let stored: Vec<Timer> = after
                .timers
                .iter()
                .copied()
                .filter(|timer| timer.kind == TimerKind::Reconnect)
                .collect();
            assert_eq!(stored, vec![timer]);

            let late = rng.chance(3);
            let tick_at = if late { timer.at + rng.below(35_000) } else { timer.at };
            now = tick_at;
            let reopened = driver.step(now, SyncInput::Tick { timer });
            assert!(
                reopened.iter().any(|effect| matches!(
                    effect,
                    SyncEffect::OpenSocket { generation: g, .. } if *g == generation + 1
                )),
                "seed {seed} attempt {attempt}: reconnect tick opens the next socket"
            );
            assert_eq!(driver.state().generation, generation + 1);
            assert_eq!(driver.state().socket, Socket::Connecting);

            if attempt == 9 || rng.chance(3) {
                let new_generation = driver.state().generation;
                now = now.saturating_add(rng.below(500));
                let resumed = rng.bool();
                let recovered = driver.step(
                    now,
                    SyncInput::Frame {
                        generation: new_generation,
                        meta: FrameMeta {
                            kind: FrameKind::Hello,
                            stream: Some("s".into()),
                            seq: Some(1),
                            resumed,
                        },
                    },
                );
                let state = driver.state();
                assert_eq!(state.socket, Socket::Connected, "seed {seed} attempt {attempt}");
                assert!(state.drop.is_none(), "a successful hello ends the drop");
                assert_eq!(state.backoff_ms, 1_000);
                assert!(!state.rejected);
                assert!(
                    !state
                        .timers
                        .iter()
                        .any(|timer| matches!(timer.kind, TimerKind::Grace | TimerKind::Reconnect)),
                    "recovery cancels grace and keeps no reconnect timer: {:?}",
                    state.timers
                );
                assert!(recovered.iter().any(|effect| matches!(
                    effect,
                    SyncEffect::DidConnect { generation: g, refetch } if *g == new_generation && *refetch == !state.resumed
                )));
                now = now.saturating_add(rng.below(500));
            } else {
                now = now.saturating_add(rng.below(4_000));
            }
        }
    }
}

#[derive(Debug, Default, PartialEq, Eq)]
struct SyncCoverage {
    rejected: usize,
    drops: usize,
    reconnects: usize,
    graces: usize,
    phases: usize,
    recoveries: usize,
    early_ticks: usize,
    stale_ticks: usize,
}

fn run_sync_script(seed: u64) -> (Vec<(u64, State, Vec<SyncEffect>)>, SyncCoverage) {
    let mut rng = Rng::new(0x7000 + seed);
    let mut driver = SyncDriver::new(format!("seed-{seed}"));
    let mut trace = Vec::new();
    let mut coverage = SyncCoverage::default();
    let mut stale_timers: Vec<Timer> = Vec::new();
    let mut now = 0u64;

    for step in 0..64 {
        let before = driver.state().clone();
        let generation = before.generation;
        let config = before.config;
        let delta = if rng.chance(6) {
            rng.below(35_000)
        } else {
            rng.below(2_000)
        };
        now = now.saturating_add(delta);

        let mut ignored = false;
        let mut accepted_frame = None;
        let mut accepted_failure = None;
        let mut accepted_health = None;
        let mut due_tick = None;

        let action = rng.below(14);
        let input = match action {
            0 => SyncInput::Connect {
                config: Config {
                    hub: 1 + rng.below(2),
                    credential: 1 + rng.below(3),
                },
            },
            1 => {
                let old = match config {
                    Some(active) if rng.bool() => active.credential,
                    _ => rng.below(4),
                };
                let new = rng.below(4);
                if config.is_none_or(|active| active.credential != old) || old == new {
                    ignored = true;
                }
                SyncInput::RenewCredential { old, new }
            }
            2 => SyncInput::Foreground,
            3 => SyncInput::Background,
            4 => {
                if config.is_none() {
                    ignored = true;
                }
                SyncInput::WakePush
            }
            5 => SyncInput::EnsureConnected,
            6 => SyncInput::ReconnectNow,
            7 => SyncInput::NetworkPath { up: rng.bool() },
            8 => {
                let candidate = if rng.chance(4) {
                    if generation == 0 { 1 } else { generation - 1 }
                } else {
                    generation
                };
                let kind = match rng.below(4) {
                    0 => FrameKind::Hello,
                    1 => FrameKind::Broadcast,
                    2 => FrameKind::Restarting,
                    _ => FrameKind::PrivateExtension,
                };
                let stream = if rng.bool() { Some("stream-a".to_owned()) } else { None };
                let seq = if rng.bool() { Some(rng.range(0, 50)) } else { None };
                let meta = FrameMeta {
                    kind,
                    stream,
                    seq,
                    resumed: rng.bool(),
                };
                if candidate == generation && matches!(before.socket, Socket::Connecting | Socket::Connected) {
                    accepted_frame = Some(candidate);
                } else {
                    ignored = true;
                }
                SyncInput::Frame {
                    generation: candidate,
                    meta,
                }
            }
            9 => {
                let candidate = if rng.chance(4) { generation + 1 } else { generation };
                let stalled = rng.bool();
                if candidate == generation && before.socket == Socket::Connected {
                    accepted_health = Some(stalled);
                } else {
                    ignored = true;
                }
                SyncInput::SocketHealth {
                    generation: candidate,
                    stalled,
                }
            }
            10 => {
                let candidate = if rng.chance(4) { generation + 1 } else { generation };
                let close_code = match rng.below(4) {
                    0 => Some(1001),
                    1 => Some(1006),
                    _ => None,
                };
                let http_status = if rng.chance(4) { Some(401) } else { None };
                let closed_quiet = rng.bool();
                let jitter = rng.jitter();
                if candidate == generation && matches!(before.socket, Socket::Connecting | Socket::Connected) {
                    accepted_failure = Some((candidate, http_status, closed_quiet));
                } else {
                    ignored = true;
                }
                SyncInput::SocketFailed {
                    generation: candidate,
                    close_code,
                    http_status,
                    closed_quiet,
                    jitter,
                }
            }
            _ => {
                if before.timers.is_empty() || rng.chance(4) {
                    let stale = stale_timers
                        .iter()
                        .copied()
                        .rev()
                        .find(|timer| !before.timers.contains(timer))
                        .unwrap_or(Timer {
                            kind: TimerKind::Suspend,
                            id: u64::MAX,
                            at: 0,
                        });
                    now = now.max(stale.at);
                    ignored = true;
                    coverage.stale_ticks += 1;
                    SyncInput::Tick { timer: stale }
                } else {
                    let pick = before.timers[rng.below(before.timers.len() as u64) as usize];
                    if pick.at > now && rng.bool() {
                        now = pick.at - 1;
                        ignored = true;
                        coverage.early_ticks += 1;
                    } else {
                        now = now.max(pick.at).saturating_add(rng.below(5));
                        due_tick = Some(pick);
                    }
                    SyncInput::Tick { timer: pick }
                }
            }
        };

        let effects = driver.step(now, input);
        let after = driver.state();

        for timer in &before.timers {
            if !after.timers.contains(timer) {
                stale_timers.push(*timer);
            }
        }
        if stale_timers.len() > 32 {
            stale_timers.remove(0);
        }

        if ignored {
            assert!(
                effects.is_empty(),
                "seed {seed} step {step}: an ignored input emitted effects: {effects:?}"
            );
            assert_eq!(
                after, &before,
                "seed {seed} step {step}: an ignored input changed state"
            );
        }

        assert!(
            (1_000..=20_000).contains(&after.backoff_ms),
            "seed {seed} step {step}: backoff {} out of range",
            after.backoff_ms
        );
        assert!(
            after.generation == before.generation || after.generation == before.generation + 1,
            "seed {seed} step {step}: generation jumped from {} to {}",
            before.generation,
            after.generation
        );
        for kind in [TimerKind::Reconnect, TimerKind::Grace, TimerKind::Phase] {
            assert!(
                after.timers.iter().filter(|timer| timer.kind == kind).count() <= 1,
                "seed {seed} step {step}: more than one {kind:?} timer: {:?}",
                after.timers
            );
        }
        let reconnects: Vec<Timer> = after
            .timers
            .iter()
            .copied()
            .filter(|timer| timer.kind == TimerKind::Reconnect)
            .collect();
        assert_eq!(
            after.socket == Socket::Failed,
            reconnects.len() == 1,
            "seed {seed} step {step}: a failed socket owns exactly one reconnect timer: {:?}",
            after.timers
        );
        if let Some(timer) = reconnects.first() {
            assert_eq!(
                timer.id, after.generation,
                "seed {seed} step {step}: a reconnect ticket names the current generation"
            );
        }
        let graces: Vec<Timer> = after
            .timers
            .iter()
            .copied()
            .filter(|timer| timer.kind == TimerKind::Grace)
            .collect();
        assert_eq!(
            graces.len() == 1,
            after.drop.is_some_and(|drop| !drop.grace_over),
            "seed {seed} step {step}: grace timer presence follows the drop"
        );
        if let (Some(timer), Some(drop)) = (graces.first(), after.drop) {
            assert_eq!(timer.id, drop.origin);
            assert_eq!(
                timer.at,
                drop.since.saturating_add(if drop.restart { 30_000 } else { 8_000 })
            );
        }

        for effect in &effects {
            match effect {
                SyncEffect::Schedule { timer } => assert!(
                    after.timers.contains(timer),
                    "seed {seed} step {step}: scheduled timer {timer:?} is missing from state"
                ),
                SyncEffect::CancelTimer { timer } => assert!(
                    !after.timers.contains(timer),
                    "seed {seed} step {step}: canceled timer {timer:?} is still in state"
                ),
                SyncEffect::OpenSocket { generation, .. } => {
                    assert_eq!(*generation, after.generation);
                    assert_eq!(after.socket, Socket::Connecting);
                }
                SyncEffect::CloseSocket { generation, .. } => {
                    assert_eq!(*generation + 1, after.generation);
                }
                SyncEffect::SendWs { generation, message } => {
                    assert_eq!(*generation, after.generation);
                    assert_eq!(*message, Message::ClientHello);
                    assert_eq!(after.socket, Socket::Connected);
                }
                SyncEffect::DidConnect { generation, refetch } => {
                    assert_eq!(*generation, after.generation);
                    assert_eq!(after.socket, Socket::Connected);
                    assert_eq!(*refetch, !after.resumed);
                }
                SyncEffect::Ping { generation } => {
                    assert_eq!(*generation, after.generation);
                    assert_eq!(after.socket, Socket::Connected);
                }
                SyncEffect::ShowPhase { phase } => assert_eq!(*phase, after.shown),
            }
        }

        if let Some(frame_generation) = accepted_frame {
            assert_eq!(frame_generation, after.generation);
            assert_eq!(after.socket, Socket::Connected, "seed {seed} step {step}");
            assert_eq!(after.backoff_ms, 1_000);
            assert!(!after.rejected);
            assert!(after.drop.is_none());
            assert!(
                !after
                    .timers
                    .iter()
                    .any(|timer| matches!(timer.kind, TimerKind::Grace | TimerKind::Reconnect)),
                "seed {seed} step {step}: a live hello leaves no grace or reconnect timer"
            );
            if before.socket == Socket::Connecting {
                coverage.recoveries += 1;
                assert!(effects.iter().any(|effect| matches!(effect, SyncEffect::SendWs { .. })));
                assert!(effects.iter().any(
                    |effect| matches!(effect, SyncEffect::DidConnect { generation: g, .. } if *g == frame_generation)
                ));
            }
        }
        if let Some((failure_generation, http_status, _closed_quiet)) = accepted_failure {
            assert_eq!(failure_generation, before.generation);
            assert_eq!(after.generation, failure_generation);
            assert_eq!(after.socket, Socket::Failed);
            assert_eq!(after.rejected, http_status == Some(401));
            if before.socket == Socket::Connected {
                assert!(after.drop.is_some(), "a failure from Connected starts a drop");
                coverage.drops += 1;
            } else if before.drop.is_some() {
                assert!(after.drop.is_some(), "a failure during a drop keeps it");
            } else {
                assert!(
                    after.drop.is_none(),
                    "a failure while Connecting without a drop never creates one"
                );
            }
            if http_status == Some(401) {
                coverage.rejected += 1;
            }
        }
        if let Some(stalled) = accepted_health {
            assert_eq!(after.stalled, stalled);
        }
        if let Some(timer) = due_tick {
            assert!(
                !after.timers.contains(&timer),
                "seed {seed} step {step}: a due ticket is consumed: {timer:?}"
            );
            match timer.kind {
                TimerKind::Reconnect => {
                    assert_eq!(timer.id, before.generation);
                    assert_eq!(after.generation, before.generation + 1);
                    assert_eq!(after.socket, Socket::Connecting);
                    assert!(effects.iter().any(|effect| matches!(
                        effect,
                        SyncEffect::OpenSocket { generation, .. } if *generation == after.generation
                    )));
                    coverage.reconnects += 1;
                }
                TimerKind::Grace => {
                    assert!(after.drop.is_some_and(|drop| drop.grace_over));
                    coverage.graces += 1;
                }
                TimerKind::Phase => {
                    coverage.phases += 1;
                }
                TimerKind::Suspend => {
                    if before.background {
                        assert_eq!(after.socket, Socket::Idle);
                        assert!(after.suspended);
                    }
                }
            }
        }

        trace.push((now, after.clone(), effects));
    }
    (trace, coverage)
}

#[test]
fn sync_driver_random_scripts_keep_invariants_and_are_deterministic() {
    let mut total = SyncCoverage::default();
    for seed in 0..16u64 {
        let (first, coverage) = run_sync_script(seed);
        let (second, _) = run_sync_script(seed);
        assert_eq!(
            first, second,
            "seed {seed}: identical inputs must yield identical states and effects"
        );
        total.rejected += coverage.rejected;
        total.drops += coverage.drops;
        total.reconnects += coverage.reconnects;
        total.graces += coverage.graces;
        total.phases += coverage.phases;
        total.recoveries += coverage.recoveries;
        total.early_ticks += coverage.early_ticks;
        total.stale_ticks += coverage.stale_ticks;
    }
    // The generator is not vacuous: every branch it claims to cover must have happened at least once.
    assert!(total.rejected > 0, "no rejected retry was exercised: {total:?}");
    assert!(total.drops > 0, "no link drop was exercised: {total:?}");
    assert!(total.reconnects > 0, "no reconnect timer fired: {total:?}");
    assert!(total.graces > 0, "no grace timer fired: {total:?}");
    assert!(total.phases > 0, "no phase timer fired: {total:?}");
    assert!(total.recoveries > 0, "no recovery hello was exercised: {total:?}");
    assert!(total.early_ticks > 0, "no early tick was exercised: {total:?}");
    assert!(total.stale_ticks > 0, "no stale tick was exercised: {total:?}");
}

#[test]
fn sync_driver_phase_timer_waits_for_its_deadline_and_tickets_are_exact() {
    let config = Config { hub: 1, credential: 1 };
    let mut driver = SyncDriver::new("v1".into());
    assert_eq!(driver.state().socket, Socket::Idle);
    assert_eq!(driver.state().generation, 0);
    assert_eq!(driver.state().backoff_ms, 1_000);
    assert!(driver.state().timers.is_empty());

    let effects = driver.step(0, SyncInput::Connect { config });
    assert!(
        effects
            .iter()
            .any(|effect| matches!(effect, SyncEffect::OpenSocket { generation: 1, .. }))
    );
    let phase_timer = driver
        .state()
        .timers
        .iter()
        .find(|timer| timer.kind == TimerKind::Phase)
        .copied()
        .expect("a non-online phase schedules a delayed show");
    assert_eq!(
        phase_timer,
        Timer {
            kind: TimerKind::Phase,
            id: 1,
            at: 1_500,
        }
    );
    assert_eq!(driver.state().shown, Phase::Online);

    let before = driver.state().clone();
    assert!(driver.step(1_499, SyncInput::Tick { timer: phase_timer }).is_empty());
    assert_eq!(driver.state(), &before, "a tick before the deadline must not fire");
    let fired = driver.step(1_500, SyncInput::Tick { timer: phase_timer });
    assert!(fired.contains(&SyncEffect::ShowPhase {
        phase: Phase::Connecting
    }));
    assert_eq!(driver.state().shown, Phase::Connecting);
    assert!(!driver.state().timers.contains(&phase_timer));
    let before = driver.state().clone();
    assert!(driver.step(1_600, SyncInput::Tick { timer: phase_timer }).is_empty());
    assert_eq!(driver.state(), &before, "a repeated ticket must not fire twice");

    let generation = driver.state().generation;
    driver.step(
        2_000,
        SyncInput::Frame {
            generation,
            meta: FrameMeta {
                kind: FrameKind::Hello,
                stream: Some("s".into()),
                seq: Some(1),
                resumed: false,
            },
        },
    );
    let wake = driver.step(3_000, SyncInput::WakePush);
    let suspend_timer = wake
        .iter()
        .find_map(|effect| match effect {
            SyncEffect::Schedule { timer } if timer.kind == TimerKind::Suspend => Some(*timer),
            _ => None,
        })
        .expect("a wake push schedules a suspend callback");
    assert_eq!(suspend_timer.at, 28_000);
    driver.step(4_000, SyncInput::Background);
    assert!(driver.state().background);
    assert_eq!(driver.state().socket, Socket::Idle);
    let before = driver.state().clone();
    assert!(
        driver
            .step(suspend_timer.at - 1, SyncInput::Tick { timer: suspend_timer })
            .is_empty()
    );
    assert_eq!(driver.state(), &before);
    let generation = driver.state().generation;
    let fired = driver.step(suspend_timer.at, SyncInput::Tick { timer: suspend_timer });
    assert!(fired.is_empty(), "suspending again while already idle has no effects");
    assert!(!driver.state().timers.contains(&suspend_timer));
    assert!(driver.state().suspended);
    assert_eq!(driver.state().generation, generation + 1);
}

// ---------------------------------------------------------------------------
// Snapshot restore round trip
// ---------------------------------------------------------------------------

/// The public snapshot fields a client persists for a chat (`wire::ChatSnapshot` in persona-core-runtime).
#[derive(Debug, Clone, PartialEq, Eq)]
struct SnapshotFields {
    items_json: Vec<String>,
    history: Option<String>,
    covered: i64,
    has_more: Option<bool>,
    loaded_once: bool,
}

impl SnapshotFields {
    fn of(reducer: &Reducer) -> Self {
        Self {
            items_json: raw_items(reducer),
            history: reducer.history().map(str::to_owned),
            covered: reducer.covered(),
            has_more: reducer.has_more(),
            loaded_once: reducer.loaded_once(),
        }
    }

    fn restore_reducer(&self, reducer: &mut Reducer) {
        let items = if self.items_json.is_empty() {
            Vec::new()
        } else {
            let json = format!("[{}]", self.items_json.join(","));
            Item::list_from_json(&json).expect("snapshot items parse")
        };
        reducer.restore(
            items,
            self.history.clone(),
            self.covered,
            self.has_more,
            self.loaded_once,
        );
    }

    fn restore_session(&self, session: &mut Session) {
        let items = if self.items_json.is_empty() {
            Vec::new()
        } else {
            let json = format!("[{}]", self.items_json.join(","));
            Item::list_from_json(&json).expect("snapshot items parse")
        };
        session.restore(
            items,
            self.history.clone(),
            self.covered,
            self.has_more,
            self.loaded_once,
        );
    }
}

#[test]
fn snapshot_restore_round_trip_preserves_items_bytes_and_flags() {
    let texts = [
        "plain line",
        "quote \" backslash \\ tab \t",
        "multi\nline\r\nvalue",
        "unicode 😀 漢字 \u{2028}",
        "{\"looks\":\"like json\"}",
    ];
    for seed in 0..24u64 {
        let mut rng = Rng::new(0x6000 + seed);
        let count = rng.below(9) as usize;
        let mut raw: Vec<String> = Vec::new();
        for index in 0..count {
            let seq = rng.range(1, 40);
            let part = rng.below(3) as i64;
            let id = if rng.chance(5) && !raw.is_empty() {
                // An older duplicate id in the cached list: restore must preserve order and raw bytes as given.
                let value: serde_json::Value =
                    serde_json::from_str(&raw[rng.below(raw.len() as u64) as usize]).unwrap();
                value["id"].as_str().expect("id").to_owned()
            } else {
                format!("{seq}#{part}")
            };
            let role = if rng.bool() { "assistant" } else { "user" };
            let kind = ["text", "thinking", "tool_use", "note"][rng.below(4) as usize];
            let text = texts[rng.below(texts.len() as u64) as usize];
            raw.push(item_json(&id, seq, role, kind, &format!("{text} #{index} s{seed}")));
        }
        let fields = SnapshotFields {
            items_json: raw,
            history: if rng.bool() {
                Some(format!("history-{seed}"))
            } else {
                None
            },
            covered: match rng.below(4) {
                0 => 0,
                _ => rng.range(0, 100),
            },
            has_more: match rng.below(3) {
                0 => None,
                1 => Some(true),
                _ => Some(false),
            },
            loaded_once: rng.bool(),
        };

        let mut reducer = Reducer::new();
        fields.restore_reducer(&mut reducer);
        assert_eq!(
            SnapshotFields::of(&reducer),
            fields,
            "seed {seed}: direct reducer restore"
        );
        assert_eq!(reducer.committed_to_seq(), None);
        assert_eq!(reducer.stable_covered(), fields.covered);
        assert!(!reducer.is_reloading_history());

        // Restoring over a reducer with different live state replaces every field.
        let mut dirty = Reducer::new();
        dirty.restore(
            parse_items(&[line_item(7, 0, "text", "stale")]),
            Some("stale-history".into()),
            42,
            Some(true),
            true,
        );
        fields.restore_reducer(&mut dirty);
        assert_eq!(
            SnapshotFields::of(&dirty),
            fields,
            "seed {seed}: restore replaces prior state"
        );

        let mut session = Session::new();
        fields.restore_session(&mut session);
        assert_eq!(
            SnapshotFields::of(session.reducer()),
            fields,
            "seed {seed}: session restore"
        );
        assert!(!session.verified(), "a restored cache is not a received backlog");
        assert!(!session.behind());
        assert_eq!(session.reducer().committed_to_seq(), None);
        assert_eq!(session.reducer().stable_covered(), fields.covered);
        assert_eq!(
            session.reconnect().requests,
            vec![Request::Subscribe {
                since_seq: (fields.covered > 0).then_some(fields.covered),
                fold_work: true,
            }],
            "seed {seed}: reconnect anchors at the restored covered watermark"
        );

        let again = SnapshotFields::of(session.reducer());
        let mut round = Session::new();
        again.restore_session(&mut round);
        assert_eq!(
            SnapshotFields::of(round.reducer()),
            fields,
            "seed {seed}: snapshot -> restore -> snapshot"
        );
    }

    // Negative cached coverage is clamped to the reducer's non-negative watermark.
    let mut session = Session::new();
    session.restore(Vec::new(), None, -5, None, false);
    assert_eq!(session.reducer().covered(), 0);
    assert_eq!(session.reducer().stable_covered(), 0);
    assert_eq!(session.reducer().committed_to_seq(), None);
}

#[test]
fn snapshot_taken_from_a_synthetic_watermark_session_restores_committed_state() {
    for seed in 0..16u64 {
        let mut rng = Rng::new(0x6800 + seed);
        let mut session = Session::new();
        let committed = rng.range(1, 5);
        let covered = committed + rng.range(1, 5);
        let raw: Vec<String> = (1..=covered)
            .map(|seq| {
                let kind = ["text", "thinking", "tool_use"][rng.below(3) as usize];
                line_item(seq, 0, kind, &format!("seed {seed} line {seq}"))
            })
            .collect();
        let step = session.latest(Batch {
            items: parse_items(&raw),
            history: Some("h-synth".into()),
            from_seq: None,
            to_seq: Some(covered),
            committed_to_seq: Some(committed),
            backlog: true,
            has_more: Some(rng.bool()),
            more_after: false,
        });
        assert_eq!(step.gap, Some(Gap::None));
        assert!(session.verified());
        assert_eq!(session.reducer().covered(), covered);
        assert_eq!(session.reducer().committed_to_seq(), Some(committed));
        assert_eq!(session.reducer().stable_covered(), committed);

        let snapshot = SnapshotFields::of(session.reducer());
        let mut restored = Session::new();
        snapshot.restore_session(&mut restored);
        assert_eq!(SnapshotFields::of(restored.reducer()), snapshot, "seed {seed}");
        // A cached snapshot has no live synthetic projection: the transient watermark is gone, covered is kept.
        assert_eq!(restored.reducer().committed_to_seq(), None);
        assert_eq!(restored.reducer().stable_covered(), covered);
        assert!(!restored.verified());
        assert!(!restored.behind());
        assert_eq!(
            restored.reconnect().requests,
            vec![Request::Subscribe {
                since_seq: Some(covered),
                fold_work: true,
            }]
        );
        assert_eq!(
            session.reconnect().requests,
            vec![Request::Subscribe {
                since_seq: Some(committed),
                fold_work: true,
            }],
            "seed {seed}: the live session still anchors at its synthetic watermark"
        );
        let again = SnapshotFields::of(restored.reducer());
        let mut second = Session::new();
        again.restore_session(&mut second);
        assert_eq!(
            SnapshotFields::of(second.reducer()),
            snapshot,
            "seed {seed}: idempotent restore"
        );
        assert_eq!(second.reducer().committed_to_seq(), None);
        assert_eq!(second.reducer().stable_covered(), covered);
    }
}
