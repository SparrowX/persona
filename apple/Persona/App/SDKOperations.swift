import Foundation

/// What the person was doing when the main thread was late, and what the hub's data cost when it landed (#40918,
/// docs/apple/ios.md "Sentry SDK"): the SDK's own gesture transactions are off (one per first gesture, open for about
/// 26 s, everything after counted under it), so the app records its operations itself, named and shaped as the web
/// app's (`web/src/lib/rum/rum.ts`), and the hub data landing on the main thread.
///
/// - `chat.switch`: a conversation opened, to its first screen of lines drawn; `chat.scroll`: a drag of the transcript,
///   to its deceleration ending; `composer.input`: a stretch of keys, until a second after the last. Each is a
///   transaction of op `ui.action` with the SDK's frame counts.
/// - `app.data`: a transaction (at most one a minute) holding a `push.land` child span for each hub message that took
///   at least `landFloor` on the main thread, its own work and the frame after it; at most `landCap` of them, the rest
///   counted.
///
/// Types, counts, durations and buckets only: a name-like value is one of a closed set (`Value`) and becomes `other`
/// otherwise, every key is one an operation lists (`allowed`), and anything else is dropped where it is recorded
/// (`sanitized`), never a title, a text, a path, a conversation's or a machine's id, or a URL.
nonisolated enum SDKOperations {
    // MARK: Closed sets

    /// Each name-like field's values; anything else is `other`.
    static let values: [String: Set<String>] = [
        "page": ["assistant", "agents", "inbox", "settings", "messages", "other"],
        "input": ["tap", "link", "restore", "other"],
        "kind": ["assistant", "agent", "other"],
        "menu": ["none", "slash", "mention", "other"],
        "status": ["ok", "cancelled"],
        "source": ["ws", "read", "other"],
        // the hub's message types as they land (`AppModel.landKind`), and the reads (`todos`, `sessions`, `inbox`)
        "land": ["sessions", "todos", "inbox", "assistant_feed", "task_plan", "interaction", "hello", "counts", "items", "live",
                 "machines", "other"],
        "conv_bucket": buckets(conversationEdges), "lines_bucket": buckets(lineEdges), "rows_bucket": buckets(rowEdges),
        "len_bucket": buckets(lengthEdges),
    ]

    /// The keys each operation may carry; numbers and flags take any finite value, the others one of `values`.
    static let allowed: [String: Set<String>] = [
        "chat.switch": Set(["page", "input", "kind", "cached", "conv_bucket", "lines_bucket", "streaming", "requests", "t.data",
                            "t.paint", "status", "skipped"]).union(frameKeys),
        "chat.scroll": Set(["page", "lines_bucket", "streaming", "older", "status", "skipped"]).union(frameKeys),
        "composer.input": Set(["page", "keys", "key_p50", "key_max", "len_bucket", "menu", "streaming", "status", "skipped"])
            .union(frameKeys),
        "app.data": Set(["landings", "recorded", "over_cap", "main_ms_sum", "longest_ms"]).union(landKinds.map { "by_kind." + $0 }),
        "push.land": Set(["source", "land", "kinds", "rows_bucket", "main_ms", "render_ms", "page", "bar", "in_op"]).union(storeFlags),
        "metrickit.daily": ["scroll_hitch_ms_per_s", "hangs", "hang_ms", "hangs_over_1s", "launch_ms_p50", "launch_ms_max",
                            "resume_ms_p50", "days"],
    ]

    static let frameKeys: Set<String> = ["frames", "frame_p50", "frame_p95", "frame_max", "dropped"]
    /// The operations the person does (live transactions, with the SDK's own frame data).
    static let userOperations: Set<String> = ["chat.switch", "chat.scroll", "composer.input"]
    static let storeFlags: Set<String> = ["changed.sessions", "changed.todos", "changed.views", "changed.feed",
                                          "changed.interactions", "changed.inbox", "changed.counts"]
    static var landKinds: [String] { values["land"].map { Array($0).sorted() } ?? [] }

    /// `value` as one of `key`'s set: itself when listed, else `other` (or nil for a key without `other`).
    static func closed(_ key: String, _ value: String) -> String? {
        guard let set = values[key] else { return nil }
        return set.contains(value) ? value : (set.contains("other") ? "other" : nil)
    }

    /// `data` as `operation` may carry it: listed keys only; a string only as one of its key's set; a number only when
    /// finite; a flag as is. Nothing else leaves.
    static func sanitized(_ operation: String, _ data: [String: Any]) -> [String: Any] {
        guard let keys = allowed[operation] else { return [:] }
        var out: [String: Any] = [:]
        for (key, value) in data where keys.contains(key) {
            if let s = value as? String {
                if let v = closed(key, s) { out[key] = v }
            } else if let n = value as? NSNumber {
                // A number decoded from an envelope is an NSNumber whatever it was; only a real boolean stays one (an
                // NSNumber 0 or 1 also casts to Bool).
                if CFGetTypeID(n) == CFBooleanGetTypeID() {
                    out[key] = n.boolValue
                } else if CFNumberIsFloatType(n) {
                    let d = n.doubleValue
                    if d.isFinite { out[key] = (d * 10).rounded() / 10 }
                } else {
                    out[key] = n.intValue
                }
            }
        }
        return out
    }

    // MARK: Buckets

    static let conversationEdges = [1, 5, 20, 100]
    static let lineEdges = [50, 200, 1000, 5000]
    static let rowEdges = [1, 10, 100, 1000]
    static let lengthEdges = [20, 100, 500, 2000]

    /// `n` as a bucket of `edges` (each edge the top of a bucket): `0`, `1-5`, …, `>100`.
    static func bucket(_ n: Int, _ edges: [Int]) -> String {
        if n <= 0 { return "0" }
        var low = 1
        for top in edges {
            if n <= top { return low == top ? "\(top)" : "\(low)-\(top)" }
            low = top + 1
        }
        return ">\(edges.last ?? 0)"
    }

    static func buckets(_ edges: [Int]) -> Set<String> {
        var out: Set<String> = ["0", ">\(edges.last ?? 0)"]
        var low = 1
        for top in edges { out.insert(low == top ? "\(top)" : "\(low)-\(top)"); low = top + 1 }
        return out
    }

    // MARK: Frames

    /// The intervals between frames while an operation ran, as the web's `frameStats`: how many, the median, the 95th
    /// percentile, the longest, and how many took more than twice the median (dropped). Empty under two.
    static func frameStats(_ intervals: [Double]) -> [String: Any] {
        guard intervals.count >= 2 else { return [:] }
        let sorted = intervals.sorted()
        func at(_ q: Double) -> Double { sorted[min(sorted.count - 1, Int(q * Double(sorted.count)))] }
        let p50 = at(0.5)
        return ["frames": intervals.count, "frame_p50": p50.rounded(), "frame_p95": at(0.95).rounded(),
                "frame_max": (sorted.last ?? 0).rounded(), "dropped": intervals.count { $0 > 2 * p50 }]
    }

    /// Key latencies (a key to the next frame drawn), as the web's `keyStats`.
    static func keyStats(_ latencies: [Double]) -> [String: Any] {
        guard !latencies.isEmpty else { return ["keys": 0] }
        let sorted = latencies.sorted()
        return ["keys": sorted.count, "key_p50": sorted[min(sorted.count - 1, sorted.count / 2)].rounded(),
                "key_max": (sorted.last ?? 0).rounded()]
    }

    // MARK: Data landing

    /// A landing below this (its own work and the frame after it) is counted, not recorded.
    static let landFloor: Double = 8
    /// The most `push.land` spans one `app.data` holds; the rest are counted (`over_cap`).
    static let landCap = 200
    /// How long one `app.data` collects.
    static let collectFor: TimeInterval = 60

    /// One hub message landing on the main thread.
    struct Landing: Sendable, Equatable {
        var source: String
        var land: String
        /// The stores it changed (`changed.*` without the prefix).
        var changed: Set<String> = []
        var rows = 0
        var start: Date
        /// Its own synchronous work on the main thread, in milliseconds.
        var mainMS: Double
        /// From its end to the main thread's next wait, in milliseconds, for the last landing of a pass only (0 for the
        /// others). While the main thread stays busy, several landings fall in one pass: this then covers the SwiftUI
        /// update and the commit for all of them, and whatever else ran before the wait. It is the pass's, not the cost
        /// of this one landing.
        var renderMS: Double
        var page = "other"
        var bar = false
        var inOperation = false

        var data: [String: Any] {
            var d: [String: Any] = ["source": source, "land": land, "kinds": changed.count,
                                    "rows_bucket": SDKOperations.bucket(rows, SDKOperations.rowEdges),
                                    "main_ms": mainMS, "render_ms": renderMS, "page": page, "bar": bar, "in_op": inOperation]
            for flag in SDKOperations.storeFlags { d[flag] = changed.contains(String(flag.dropFirst("changed.".count))) }
            return SDKOperations.sanitized("push.land", d)
        }
    }

    /// What one `app.data` collected, ready to send: its span and its children.
    struct Collected: Sendable {
        var start: Date
        var end: Date
        /// The window's counts (`app.data`'s keys), numbers only.
        var counts: [String: Double]
        var children: [Landing]
        var data: [String: Any] { SDKOperations.sanitized("app.data", counts.mapValues { $0 as Any }) }
    }

    /// Collects landings into `app.data` windows. Not thread-safe: used on the main actor.
    struct Collector {
        private(set) var start: Date?
        private(set) var lastEnd: Date?
        private(set) var children: [Landing] = []
        private var landings = 0, overCap = 0, mainSum = 0.0, longest = 0.0
        private var byKind: [String: Int] = [:]

        /// Takes `l`; returns the window it closed when `l` came after the window's end.
        mutating func take(_ l: Landing) -> Collected? {
            var ended: Collected?
            if let s = start, l.start.timeIntervalSince(s) >= SDKOperations.collectFor { ended = close(at: l.start) }
            if start == nil { start = l.start }
            let end = l.start.addingTimeInterval((l.mainMS + l.renderMS) / 1000)
            lastEnd = max(lastEnd ?? end, end)
            landings += 1
            byKind[SDKOperations.closed("land", l.land) ?? "other", default: 0] += 1
            mainSum += l.mainMS
            let total = l.mainMS + l.renderMS
            longest = max(longest, total)
            if total >= SDKOperations.landFloor {
                if children.count < SDKOperations.landCap { children.append(l) } else { overCap += 1 }
            }
            return ended
        }

        /// The window so far, ended at its last landing's end (never later than `end`), and a fresh one; nil when nothing
        /// landed.
        mutating func close(at end: Date) -> Collected? {
            guard let s = start, landings > 0 else { self = Collector(); return nil }
            let last = min(lastEnd ?? s, max(end, s))
            var counts: [String: Double] = ["landings": Double(landings), "recorded": Double(children.count),
                                            "over_cap": Double(overCap), "main_ms_sum": mainSum, "longest_ms": longest]
            for (k, n) in byKind { counts["by_kind." + k] = Double(n) }
            let out = Collected(start: s, end: max(last, s), counts: counts, children: children)
            self = Collector()
            return out
        }

    }
}
