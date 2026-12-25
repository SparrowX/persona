import Foundation
import Testing
@testable import Persona

/// `SDKOperations` (#40918): what an operation and a data landing may carry, and how landings are collected.
struct SDKOperationsTests {
    private let t0 = Date(timeIntervalSince1970: 1_798_000_000)

    /// Only an operation's own keys leave; a name-like value only as one of its closed set (else `other`, or nothing for a
    /// key without `other`); numbers only when finite; nothing nested. A title, a path, an id or a URL put anywhere is gone.
    @Test func onlyListedKeysAndClosedValuesLeave() {
        let leaks = ["Plan the trip to Kyoto", "/Users/someone/project", "b2e4d6f8-0000-4000-8000-000000000001",
                     "https://hub.example.com/api/v1/sessions", "mac-studio"]
        for operation in SDKOperations.allowed.keys {
            var data: [String: Any] = [:]
            for key in SDKOperations.allowed[operation] ?? [] { data[key] = leaks[0] }
            for (i, leak) in leaks.enumerated() { data["title\(i)"] = leak; data["session_id"] = leak }
            data["nested"] = ["page": "assistant"]
            data["list"] = ["assistant"]
            let out = SDKOperations.sanitized(operation, data)
            #expect(Set(out.keys).isSubset(of: SDKOperations.allowed[operation] ?? []), "\(operation)")
            let text = out.values.compactMap { $0 as? String }
            #expect(text.allSatisfy { $0 == "other" }, "\(operation): \(text)")
            #expect(!leaks.contains { leak in text.contains(leak) })
        }
        let s = SDKOperations.sanitized("chat.switch", ["page": "agents", "input": "swipe", "status": "maybe", "requests": 3,
                                                        "t.paint": 41.26, "t.data": Double.nan, "cached": true])
        #expect(s["page"] as? String == "agents" && s["input"] as? String == "other")
        #expect(s["status"] == nil, "a key without `other` drops an unknown value")
        #expect(s["requests"] as? Int == 3 && s["t.paint"] as? Double == 41.3 && s["t.data"] == nil && s["cached"] as? Bool == true)
        #expect(SDKOperations.sanitized("not.an.operation", ["page": "assistant"]).isEmpty)
    }

    /// Numbers as they come back out of an envelope (NSNumber): 0 and 1 stay numbers, only a real boolean is a flag.
    @Test func zeroAndOneStayNumbersAndOnlyBooleansAreFlags() {
        let decoded = try? JSONSerialization.jsonObject(with: Data(#"{"over_cap": 0, "landings": 1, "main_ms_sum": 1.0, "longest_ms": 0.25}"#.utf8))
        let out = SDKOperations.sanitized("app.data", decoded as? [String: Any] ?? [:])
        #expect(out["over_cap"] as? Int == 0 && !(out["over_cap"] is Bool))
        #expect(out["landings"] as? Int == 1 && !(out["landings"] is Bool))
        #expect(out["main_ms_sum"] as? Double == 1.0 && out["longest_ms"] as? Double == 0.3)
        let flags = SDKOperations.sanitized("push.land", ["bar": true, "in_op": NSNumber(value: false), "kinds": NSNumber(value: 1)])
        #expect(flags["bar"] as? Bool == true && flags["in_op"] as? Bool == false)
        #expect(flags["kinds"] as? Int == 1 && !(flags["kinds"] is Bool))
    }

    @Test func countsGoInBuckets() {
        let e = SDKOperations.conversationEdges
        #expect([0, 1, 2, 5, 6, 20, 21, 100, 101, 5000].map { SDKOperations.bucket($0, e) }
                == ["0", "1", "2-5", "2-5", "6-20", "6-20", "21-100", "21-100", ">100", ">100"])
        for edges in [SDKOperations.conversationEdges, SDKOperations.lineEdges, SDKOperations.rowEdges, SDKOperations.lengthEdges] {
            let set = SDKOperations.buckets(edges)
            for n in [0, 1, 2, 7, 49, 50, 51, 999, 1001, 10_000] { #expect(set.contains(SDKOperations.bucket(n, edges)), "\(n) \(edges)") }
        }
    }

    /// As the web's `frameStats` and `keyStats`.
    @Test func frameAndKeyStatsAreTheWebs() {
        #expect(SDKOperations.frameStats([16.7]).isEmpty)
        let f = SDKOperations.frameStats([16, 17, 16, 50, 17, 16, 120, 17, 16, 16])
        #expect(f["frames"] as? Int == 10 && f["frame_p50"] as? Double == 17 && f["frame_max"] as? Double == 120)
        #expect(f["dropped"] as? Int == 2 && f["frame_p95"] as? Double == 120)
        #expect(SDKOperations.keyStats([])["keys"] as? Int == 0)
        let k = SDKOperations.keyStats([30, 12, 18])
        #expect(k["keys"] as? Int == 3 && k["key_p50"] as? Double == 18 && k["key_max"] as? Double == 30)
    }

    private func landing(_ at: TimeInterval, main: Double, render: Double = 0, land: String = "sessions") -> SDKOperations.Landing {
        SDKOperations.Landing(source: "ws", land: land, changed: ["sessions"], rows: 3, start: t0.addingTimeInterval(at),
                              mainMS: main, renderMS: render, page: "assistant", bar: true)
    }

    /// Under the floor a landing is counted, not recorded; past the cap it is counted as over it; a window holds a minute.
    @Test func landingsAreCollectedAMinuteAtATimeWithAFloorAndACap() throws {
        var c = SDKOperations.Collector()
        let first = c.take(landing(0, main: 2, render: 3))
        #expect(first == nil, "5 ms: counted only")
        let second = c.take(landing(1, main: 6, render: 2, land: "Ann's secret kind"))
        #expect(second == nil, "8 ms: recorded")
        for i in 0..<250 { _ = c.take(landing(2 + Double(i) / 10, main: 20)) }
        #expect(c.children.count == SDKOperations.landCap)
        let closed = c.take(landing(61, main: 1))
        let window = try #require(closed)
        let d = window.data
        #expect(d["landings"] as? Double == 252 && d["recorded"] as? Double == 200 && d["over_cap"] as? Double == 51)
        #expect(d["by_kind.other"] as? Double == 1 && d["by_kind.sessions"] as? Double == 251)
        #expect(d["longest_ms"] as? Double == 20)
        #expect(abs(window.end.timeIntervalSince(t0) - (2 + 249.0 / 10 + 0.02)) < 0.001, "a window ends at its last landing's end")
        #expect(window.children.first?.land == "Ann's secret kind")
        #expect(window.children.first?.data["land"] as? String == "other", "the span's own data is closed too")
        #expect(c.start == t0.addingTimeInterval(61) && c.children.isEmpty, "the landing that closed it opens the next")
        var empty = SDKOperations.Collector()
        let none = empty.close(at: t0)
        #expect(none == nil)
    }

    @Test func aLandingCarriesItsStoresAsFlags() {
        var l = landing(0, main: 9, render: 4)
        l.changed = ["todos", "views", "a store nobody listed"]
        let d = l.data
        #expect(Set(d.keys).isSubset(of: SDKOperations.allowed["push.land"] ?? []))
        #expect(d["changed.todos"] as? Bool == true && d["changed.views"] as? Bool == true && d["changed.sessions"] as? Bool == false)
        #expect(d["kinds"] as? Int == 3 && d["rows_bucket"] as? String == "2-10" && d["main_ms"] as? Double == 9)
    }
}
