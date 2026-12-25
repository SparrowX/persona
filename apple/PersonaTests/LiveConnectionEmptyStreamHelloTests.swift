import Foundation
import Testing
@testable import Persona

/// An empty `event_stream` in a hello is the same as no stream: it never resumes, clears the cursor and asks the
/// next connection for a full refresh (I8_ResumedNeedsCursor; the Rust reconnect.rs fix in #40949).
@MainActor
struct LiveConnectionEmptyStreamHelloTests {
    // MARK: EventCursor

    @Test func emptyStreamHelloNeverResumesAcrossCursorAndResumeStates() {
        let cursors = [EventCursor(), EventCursor(stream: "a", seq: 7)]
        let streams: [String?] = [nil, "", "a", "b"]
        for cursor in cursors {
            for stream in streams {
                let label = stream.map { "\"\($0)\"" } ?? "nil"
                for resumed in [false, true] {
                    let decision = cursor.resumes(stream: stream, resumed: resumed)
                    let next = cursor.afterHello(stream: stream, seq: 12, resumed: decision)
                    let context = "cursor \(cursor), stream \(label), resumed \(resumed)"
                    if stream == nil || stream == "" {
                        // An empty or absent stream behaves the same in every state: no resume, empty cursor.
                        #expect(!decision, "\(context)")
                        #expect(next == EventCursor(), "\(context)")
                    } else if stream == cursor.stream {
                        #expect(decision == resumed, "\(context)")
                        #expect(next == (resumed ? cursor : EventCursor(stream: cursor.stream, seq: 12)), "\(context)")
                    } else {
                        #expect(!decision, "\(context)")
                        #expect(next == EventCursor(stream: stream ?? "", seq: 12), "\(context)")
                    }
                    if decision {
                        // I8_ResumedNeedsCursor: resumed implies a non-empty cursor stream, and it is kept.
                        #expect(!cursor.stream.isEmpty)
                        #expect(next == cursor)
                    }
                }
            }
        }
    }

    @Test func emptyStreamClearsCursorEvenWhenAfterHelloIsToldItResumed() {
        for stream in [nil, ""] as [String?] {
            for resumed in [false, true] {
                #expect(EventCursor(stream: "a", seq: 7).afterHello(stream: stream, seq: 12, resumed: resumed) == EventCursor())
                #expect(EventCursor().afterHello(stream: stream, seq: 12, resumed: resumed) == EventCursor())
            }
        }
    }

    @Test func matchingNonEmptyStreamKeepsResumeRules() {
        let c = EventCursor(stream: "a", seq: 7)
        #expect(c.resumes(stream: "a", resumed: true))
        #expect(!c.resumes(stream: "a", resumed: false))
        // resumed: true leaves the cursor to the replay; resumed: false advances max(seq).
        #expect(c.afterHello(stream: "a", seq: 12, resumed: true) == c)
        #expect(c.afterHello(stream: "a", seq: 12, resumed: false) == EventCursor(stream: "a", seq: 12))
        #expect(c.afterHello(stream: "a", seq: 3, resumed: false) == c)
        // Another non-empty stream starts over at the hello's number.
        #expect(!c.resumes(stream: "b", resumed: true))
        #expect(c.afterHello(stream: "b", seq: 3, resumed: false) == EventCursor(stream: "b", seq: 3))
    }

    // MARK: LiveConnection

    final class Socket: LocalSocket {
        var deliver: ((Data) -> Void)?

        func open(deliver: @escaping (Data) -> Void) {
            self.deliver = deliver
        }

        func receive(_ message: [String: Any]) {}

        func close() {
            deliver = nil
        }

        func emit(_ json: String) {
            deliver?(Data(json.utf8))
        }
    }

    private func hello(_ stream: String?, seq: Int, resumed: Bool) -> String {
        let field = stream.map { "\"event_stream\":\"\($0)\"," } ?? ""
        return "{\"type\":\"hello\",\"features\":[],\(field)\"event_seq\":\(seq),\"resumed\":\(resumed)}"
    }

    @Test func emptyStreamResumedHelloOnFreshConnectionNeverResumes() {
        let socket = Socket()
        let live = LiveConnection()
        live.makeLocalForTests = { socket }
        var reported: [(resumed: Bool, plan: ReconnectPlan)] = []
        live.onConnected = { [weak live] in
            guard let live else { return }
            reported.append((live.resumed, ReconnectPlan(resumed: live.resumed)))
        }
        live.connect(.demo)
        defer { live.disconnect() }

        socket.emit(hello("", seq: 0, resumed: true))

        #expect(live.state == .connected)
        #expect(!live.resumed)
        #expect(live.cursor == EventCursor())
        #expect(reported.count == 1)
        #expect(reported.first?.resumed == false)
        #expect(reported.first?.plan == ReconnectPlan(resumed: false))
        #expect(reported.first?.plan.refetch == true)
    }

    @Test func emptyStreamResumedHelloClearsEstablishedCursorAndRefetches() {
        let socket = Socket()
        let live = LiveConnection()
        live.makeLocalForTests = { socket }
        var reported: [(resumed: Bool, plan: ReconnectPlan)] = []
        live.onConnected = { [weak live] in
            guard let live else { return }
            reported.append((live.resumed, ReconnectPlan(resumed: live.resumed)))
        }
        live.connect(.demo)
        defer { live.disconnect() }

        socket.emit(hello("a", seq: 7, resumed: false))
        #expect(live.cursor == EventCursor(stream: "a", seq: 7))
        #expect(!live.resumed)

        live.disconnect()
        live.connect(.demo) // Same hub: keeps the cursor until the next hello says otherwise.
        #expect(live.cursor == EventCursor(stream: "a", seq: 7))
        socket.emit(hello("", seq: 12, resumed: true))

        #expect(live.state == .connected)
        #expect(!live.resumed)
        #expect(live.cursor == EventCursor())
        #expect(reported.count == 2)
        #expect(reported.last?.resumed == false)
        #expect(reported.last?.plan == ReconnectPlan(resumed: false))
        #expect(reported.last?.plan.refetch == true)
    }

    @Test func emptyStreamResumedHelloOnConnectedSocketClearsCursorWithoutAnotherConnect() {
        let socket = Socket()
        let live = LiveConnection()
        live.makeLocalForTests = { socket }
        var connects = 0
        live.onConnected = { connects += 1 }
        live.connect(.demo)
        defer { live.disconnect() }

        socket.emit(hello("a", seq: 7, resumed: false))
        #expect(connects == 1)
        #expect(live.cursor == EventCursor(stream: "a", seq: 7))

        socket.emit(hello("", seq: 12, resumed: true))
        #expect(connects == 1)
        #expect(!live.resumed)
        #expect(live.cursor == EventCursor())
    }

    @Test func matchingNonEmptyStreamResumedHelloStillResumesAndKeepsCursor() {
        let socket = Socket()
        let live = LiveConnection()
        live.makeLocalForTests = { socket }
        var reported: [(resumed: Bool, plan: ReconnectPlan)] = []
        live.onConnected = { [weak live] in
            guard let live else { return }
            reported.append((live.resumed, ReconnectPlan(resumed: live.resumed)))
        }
        live.connect(.demo)
        defer { live.disconnect() }

        socket.emit(hello("a", seq: 7, resumed: false))
        #expect(live.cursor == EventCursor(stream: "a", seq: 7))

        live.disconnect()
        live.connect(.demo)
        socket.emit(hello("a", seq: 12, resumed: true))

        #expect(live.state == .connected)
        #expect(live.resumed)
        #expect(live.cursor == EventCursor(stream: "a", seq: 7))
        #expect(reported.count == 2)
        #expect(reported.last?.resumed == true)
        #expect(reported.last?.plan == ReconnectPlan(resumed: true))
        #expect(reported.last?.plan.refetch == false)
    }

    @Test func nonHelloFramesAndOtherNonEmptyStreamsKeepTheirCursorRules() {
        let socket = Socket()
        let live = LiveConnection()
        live.makeLocalForTests = { socket }
        live.connect(.demo)
        defer { live.disconnect() }

        socket.emit(hello("a", seq: 7, resumed: false))
        socket.emit(#"{"type":"todos","event_seq":9}"#)
        #expect(live.cursor == EventCursor(stream: "a", seq: 9))

        live.disconnect()
        live.connect(.demo)
        socket.emit(hello("a", seq: 12, resumed: false))
        #expect(!live.resumed)
        #expect(live.cursor == EventCursor(stream: "a", seq: 12))

        live.disconnect()
        live.connect(.demo)
        socket.emit(hello("b", seq: 3, resumed: true))
        #expect(!live.resumed)
        #expect(live.cursor == EventCursor(stream: "b", seq: 3))
    }
}
