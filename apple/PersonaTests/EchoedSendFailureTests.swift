import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Send is tapped before the app has caught up with the chat: the same words from a little earlier, which carry no
/// `client_msg_id`, come in while the request is out and take its bubble. Whatever the send then turns out to be must still
/// be said: a refusal with its Retry, an unknown outcome checked with the hub before anything goes again.
@MainActor
@Suite(.serialized, .timeLimit(.minutes(1)))
struct EchoedSendFailureTests {
    private let key = SessionKey(machineID: "m", sessionID: "echoed")
    private let messages = "/api/v1/sessions/m/echoed/messages"

    /// The request is out until the test lets it end.
    private final class Gate {
        var error: Error?
        var open = false
        /// Off: the test answers the sends itself.
        var answers = true
        /// The chat's lines so far, as the hub serves them.
        var lines: [JSONValue] = []
    }

    private static let unknown = APIError(status: 502, message: "The connection broke while typing", fields: ["code": "rpc_error", "delivered": "unknown"])

    private func op(_ id: UUID) -> String { "/api/v1/ops/\(id.uuidString.lowercased())" }

    /// The app connected to `hub`, with the chat in its list; a send waits for `gate`. `folder`: another run's disk.
    /// `row`: more fields of the chat's row.
    private func connected(_ hub: FakeHub, _ gate: Gate, features: [String] = SyncHub.features, row more: [String: JSONValue] = [:],
                           folder: URL? = nil) async throws -> (AppModel, SyncSocket) {
        hub.on("GET", "/api/v1/sessions/m/echoed/items") { request in
            let after = request.query["after_seq"].flatMap(Int.init)
            var page: [String: JSONValue] = ["items": .array(gate.lines.filter { ($0["seq"]?.int ?? 0) > after ?? 0 }), "history": .string("h1"),
                                             "to_seq": .number(Double(gate.lines.count)), "has_more": .bool(false), "more_after": .bool(false)]
            if let after { page["from_seq"] = .number(Double(after)) }
            return SyncHub.json(page)
        }
        if gate.answers {
            hub.onAsync("POST", messages) { _ in
                while !gate.open { try await Task.sleep(for: .milliseconds(5)) }
                if let error = gate.error { throw error }
                return Data(#"{"ok":true}"#.utf8)
            }
        }
        let model = AppModel(stateFolder: folder ?? FileManager.default.temporaryDirectory.appending(path: "echoed-\(UUID().uuidString)"))
        if folder != nil { model.restoreOutbox() }
        let socket = SyncSocket()
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { socket })
        LiveConnection.makeLocal = nil
        model.connectOnly(.demo)
        try await until { socket.deliver != nil }
        let plain: [String: JSONValue] = ["machine_id": .string(key.machineID), "session_id": .string(key.sessionID), "title": .string("Chat"),
                                          "cwd": .string("/tmp/p"), "status": .string("idle"), "state": .string("idle"), "rev": .number(1)]
        let row = JSONValue.object(plain.merging(more) { _, new in new })
        socket.send(.object(["type": .string("hello"), "server_version": .string("test"), "resumed": .bool(false),
                             "features": .array(features.map { .string($0) })]))
        socket.send(.object(["type": .string("sessions"), "machine_id": .string(key.machineID), "sessions": .array([row])]))
        try await until { model.session(key) != nil && model.socket(key.group)?.takesWrites == true }
        try #require(model.socket(key.group)?.takesWrites == true)
        return (model, socket)
    }

    private func until(_ done: () -> Bool) async throws {
        for _ in 0..<400 where !done() { try await Task.sleep(for: .milliseconds(10)) }
    }

    /// A line 「继续」 of the chat, written a minute ago, comes in; tied to a message only when `id` is given.
    private func line(_ seq: Int, _ model: AppModel, _ socket: SyncSocket, _ gate: Gate, id: UUID? = nil) async throws {
        var item: [String: JSONValue] = ["id": .string("l\(seq)#0"), "seq": .number(Double(seq)), "role": .string("user"), "kind": .string("text"),
                                         "text": .string("继续"), "ts": .string(ISO8601DateFormatter().string(from: Date.now.addingTimeInterval(-60)))]
        if let id { item["client_msg_id"] = .string(id.uuidString) }
        gate.lines.append(.object(item))
        socket.send(.object(["type": .string("items"), "machine_id": .string(key.machineID), "session_id": .string(key.sessionID),
                             "history": .string("h1"), "from_seq": .number(Double(seq - 1)), "to_seq": .number(Double(seq)), "items": .array([.object(item)])]))
        try await until { model.chat(key).items.count == seq }
        try #require(model.chat(key).items.count == seq)
    }

    /// Taps Send, then lets the chat's older 「继续」 come in while the request is out.
    private func sendBehind(_ model: AppModel, _ socket: SyncSocket, _ hub: FakeHub, _ gate: Gate) async throws -> PendingMessage {
        #expect(model.sendNow(key, text: "继续"))
        let sent = try #require(model.chat(key).pending.first)
        try await until { !hub.sent("POST", messages).isEmpty }
        try #require(hub.sent("POST", messages).count == 1)
        try await line(1, model, socket, gate)
        return sent
    }

    private func finish(_ model: AppModel) {
        model.outboxRetry.values.forEach { $0.cancel() }
        for link in model.links { link.live.disconnect() }
    }

    @Test func aRefusalIsShownWithRetryThoughTheBubbleWent() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        let sent = try await sendBehind(model, socket, hub, gate)

        gate.error = APIError(status: 409, message: "Finish the draft on the computer first", fields: ["code": "input_draft", "delivered": "none"])
        gate.open = true
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first, "the send failed and the chat says nothing of it")
        #expect(failed.state == .failed && failed.text == "继续" && failed.failure?.isEmpty == false)

        // Retry sends it, once, as a new message: the hub answers the refused id with that refusal.
        gate.error = nil
        model.retry(key, failed)
        try await until { model.chat(key).pending.first?.state == .sent }
        let posts = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(posts.count == 2 && posts.first == sent.id.uuidString.lowercased() && Set(posts).count == 2)
    }

    /// No answer: the words that came in may have been this message's own. The hub's receipt says; nothing is sent again.
    @Test(arguments: ["done", "failed", nil] as [String?]) func anUnknownOutcomeIsCheckedAndNotSentAgain(receipt: String?) async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        let sent = try await sendBehind(model, socket, hub, gate)
        if let receipt { hub.on("GET", op(sent.id), json: #"{"state":"\#(receipt)"}"#) }
        gate.error = Self.unknown
        gate.open = true
        try await until { !hub.sent("GET", op(sent.id)).isEmpty && model.chat(key).pending.allSatisfy { $0.state == .failed } }
        #expect(hub.sent("GET", op(sent.id)).count == 1, "nobody asked the hub what became of it")
        #expect(model.echoed.isEmpty)
        #expect(model.chat(key).pending.map(\.state) == (receipt == "done" ? [] : [.failed]))
        #expect(hub.sent("POST", messages).count == 1, "typed a second time")
    }

    /// A hub that keeps no receipts cannot say: the words settle it, as they always did there.
    @Test func withoutReceiptsTheWordsSettleIt() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate, features: SyncHub.features.filter { $0 != "client_ops" })
        defer { finish(model) }
        let sent = try await sendBehind(model, socket, hub, gate)
        gate.error = Self.unknown
        gate.open = true
        try await until { model.echoed.isEmpty }
        #expect(model.echoed.isEmpty && model.chat(key).pending.isEmpty)
        #expect(hub.sent("GET", op(sent.id)).isEmpty && hub.sent("POST", messages).count == 1)
    }

    /// The hub cannot be asked, whether the words came in while the request was out or later while the message waited: the
    /// bubble stays, waiting, and nothing is shown as being worked on. The app is killed and started again: the bubble is
    /// there, and the hub is asked once it can be.
    @Test(arguments: [true, false]) func outOfReachTheBubbleStaysAndIsAskedAboutAfterARelaunch(whileOut: Bool) async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        var sent = PendingMessage(text: "继续", images: [])
        hub.on("GET", op(sent.id)) { _ in throw URLError(.notConnectedToInternet) }
        if whileOut {
            sent = try await sendBehind(model, socket, hub, gate)
            hub.on("GET", op(sent.id)) { _ in throw URLError(.notConnectedToInternet) }
            gate.error = Self.unknown
            gate.open = true
        } else {
            sent.dispatched = true
            sent.state = .waiting
            model.chat(key).pending = [sent]
            try await line(1, model, socket, gate)
            model.flushOutbox()
        }
        let posts = hub.sent("POST", messages).count
        try await until { !hub.sent("GET", op(sent.id)).isEmpty }
        #expect(!hub.sent("GET", op(sent.id)).isEmpty, "nobody asked the hub")
        #expect(model.chat(key).pending.map(\.id) == [sent.id] && model.chat(key).pending.first?.state == .waiting)
        #expect(model.chat(key).sendFeedback.map { $0.phase == .finished } ?? true, "still shown as being worked on")
        model.writeOutbox()
        await CacheWrites.drain()
        finish(model)

        gate.error = nil
        gate.open = true
        hub.on("GET", op(sent.id), json: #"{"state":"unknown"}"#)
        let before = hub.sent("GET", op(sent.id)).count
        let (next, _) = try await connected(hub, gate, folder: model.stateFolder)
        defer { finish(next) }
        next.flushOutbox()
        try await until { next.chat(key).pending.first?.state == .failed }
        #expect(hub.sent("GET", op(sent.id)).count > before, "the next launch did not ask")
        #expect(next.chat(key).pending.map(\.id) == [sent.id] && next.chat(key).pending.first?.mayHaveArrived == true)
        #expect(next.toast?.message == AppModel.mayHaveArrived, "the bubble only has a mark: nothing says to look before sending again")
        #expect(hub.sent("POST", messages).count == posts, "typed a second time")
    }

    /// The link is up and the hub does not say, for a minute: the bubble says that it may have gone, and never that it did not.
    @Test func aMinuteWithoutAnAnswerSaysItMayHaveGone() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        var waiting = PendingMessage(text: "继续", images: [])
        waiting.dispatched = true
        waiting.state = .waiting
        waiting.stalledSince = Date.now.addingTimeInterval(-OutboxWait.connectedLimit)
        model.chat(key).pending = [waiting]
        hub.on("GET", op(waiting.id), json: #"{"state":"pending"}"#)
        try await line(1, model, socket, gate)
        model.flushOutbox()
        try await until { model.chat(key).pending.first?.state == .failed }
        #expect(model.chat(key).pending.first?.state == .failed && model.chat(key).pending.first?.mayHaveArrived == true)
        #expect(model.toast?.message == AppModel.mayHaveArrived, "nothing says to look before sending again")
        #expect(hub.sent("POST", messages).isEmpty)
    }

    /// Items can be read before the hub's first hello of a run, when nobody knows yet whether it keeps receipts: asked later.
    @Test func beforeTheFirstHelloTheWordsDoNotTakeIt() throws {
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "echoed-\(UUID().uuidString)"))
        var waiting = PendingMessage(text: "继续", images: [])
        waiting.dispatched = true
        waiting.state = .waiting
        model.chat(key).pending = [waiting]
        model.chat(key).merge([Item(id: "l1#0", seq: 1, ts: .now, role: "user", kind: .text, text: "继续", toolUseID: nil, toolName: nil,
                                    toolInput: nil, isError: nil, image: nil)])
        #expect(model.chat(key).pending.map(\.wordsSeen) == [true])
    }

    /// Killed while the request was out and its words had come in: the bubble is back, and the hub is asked first.
    @Test func aRequestOutWhenTheAppWasKilledIsAskedAbout() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        let sent = try await sendBehind(model, socket, hub, gate)
        #expect(model.chat(key).pending.isEmpty)
        var later = PendingMessage(text: "And then the tests", images: [])
        later.state = .waiting
        model.chat(key).pending = [later]
        model.writeOutbox()
        await CacheWrites.drain()
        let restored = AppModel(stateFolder: model.stateFolder)
        restored.restoreOutbox()
        #expect(restored.chat(key).pending.map(\.id) == [sent.id, later.id], "in the order they were written")
        #expect(restored.chat(key).pending.first?.state == .waiting && restored.chat(key).pending.map(\.wordsSeen) == [true, nil])
        finish(model)

        // The hub has the first: it is not sent again, and the one after it goes.
        gate.open = true
        let posts = hub.sent("POST", messages).count
        hub.on("GET", op(sent.id), json: #"{"state":"done"}"#)
        let (next, _) = try await connected(hub, gate, folder: model.stateFolder)
        defer { finish(next) }
        next.flushOutbox()
        try await until { next.chat(key).pending.map(\.state) == [.sent] }
        #expect(!hub.sent("GET", op(sent.id)).isEmpty, "nobody asked the hub")
        #expect(next.chat(key).pending.map(\.id) == [later.id])
        let after = hub.sent("POST", messages).dropFirst(posts).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(after == [later.id.uuidString.lowercased()])
    }

    /// The failure came first and the older words after it: they do not take the failed bubble, unless the hub has the message.
    /// Retry then asks once more, and sends it as a new message only because the person says so.
    @Test(arguments: ["done", "unknown", "out of reach"]) func wordsThatComeAfterTheFailureDoNotTakeItsBubble(hubSays: String) async throws {
        let hub = FakeHub(), gate = Gate()
        gate.error = Self.unknown
        gate.open = true
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        #expect(model.sendNow(key, text: "继续"))
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first)
        try #require(failed.state == .failed && failed.mayHaveArrived == true)
        if hubSays == "out of reach" {
            hub.on("GET", op(failed.id)) { _ in throw URLError(.notConnectedToInternet) }
        } else {
            hub.on("GET", op(failed.id), json: #"{"state":"\#(hubSays)"}"#)
        }

        try await line(1, model, socket, gate)
        try await until { !hub.sent("GET", op(failed.id)).isEmpty }
        #expect(hub.sent("GET", op(failed.id)).count == 1, "nobody asked the hub")
        if hubSays == "done" {
            try await until { model.chat(key).pending.isEmpty }
            #expect(model.chat(key).pending.isEmpty && hub.sent("POST", messages).count == 1)
            return
        }
        try await Task.sleep(for: .milliseconds(100))
        #expect(model.chat(key).pending.map(\.id) == [failed.id] && model.chat(key).pending.first?.state == .failed)
        #expect(hub.sent("POST", messages).count == 1, "sent without the person")
        guard hubSays == "unknown" else { return }
        gate.error = nil
        model.retry(key, try #require(model.chat(key).pending.first))
        try await until { model.chat(key).pending.first?.state == .sent }
        let posts = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(posts.count == 2 && posts.first == failed.id.uuidString.lowercased() && Set(posts).count == 2)
    }

    /// Retry on a message that may have gone, and the hub cannot be asked: it stays failed under its id. It went as a new
    /// message, and the first one had arrived.
    @Test func aRetryTheHubDoesNotAnswerSendsNothing() async throws {
        let hub = FakeHub(), gate = Gate()
        gate.error = Self.unknown
        gate.open = true
        let (model, _) = try await connected(hub, gate)
        defer { finish(model) }
        #expect(model.sendNow(key, text: "继续"))
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first)
        gate.error = nil
        hub.on("GET", op(failed.id)) { _ in throw URLError(.notConnectedToInternet) }
        model.retry(key, failed)
        try await until { !hub.sent("GET", op(failed.id)).isEmpty && model.chat(key).pending.first?.state == .failed }
        #expect(!hub.sent("GET", op(failed.id)).isEmpty, "nobody asked the hub")
        #expect(model.chat(key).pending.map(\.id) == [failed.id] && model.chat(key).pending.first?.state == .failed)
        #expect(model.chat(key).pending.first?.mayHaveArrived == true && model.chat(key).pending.first?.failure?.isEmpty == false)
        #expect(hub.sent("POST", messages).count == 1, "typed a second time")

        hub.on("GET", op(failed.id), json: #"{"state":"done"}"#) // it had gone
        model.retry(key, try #require(model.chat(key).pending.first))
        try await until { model.chat(key).pending.first?.state == .sent }
        #expect(model.chat(key).pending.map(\.id) == [failed.id] && hub.sent("POST", messages).count == 1)
    }

    /// Retry asks the hub about the first try, and the same words come in meanwhile: checked, not forgotten.
    @Test func aRetryWhoseBubbleGoesMeanwhileIsSaidToo() async throws {
        let hub = FakeHub(), gate = Gate()
        gate.error = Self.unknown
        gate.open = true
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        #expect(model.sendNow(key, text: "继续"))
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first)

        let sent = failed, asked = Gate(), before = hub.sent("GET", op(failed.id)).count
        hub.onAsync("GET", op(sent.id)) { _ in
            while !asked.open { try await Task.sleep(for: .milliseconds(5)) }
            return Data(#"{"state":"unknown"}"#.utf8)
        }
        model.retry(key, failed)
        try await until { hub.sent("GET", op(sent.id)).count > before }
        try await line(1, model, socket, gate)
        #expect(model.chat(key).pending.isEmpty)
        asked.open = true
        try await until { model.chat(key).pending.first?.state == .failed }
        #expect(model.chat(key).pending.map(\.id) == [sent.id])
        #expect(hub.sent("POST", messages).count == 1, "typed a second time")
    }

    /// The network was gone and the socket had not noticed: the request left, no answer came, and the message waits. The same
    /// words then come into the chat. The hub is asked first: it never saw the message, which goes as any other; it has it,
    /// and that line was the copy; it cannot be asked, and the message stays, unsent, until it can.
    @Test(arguments: ["none", "done", "out of reach"]) func aMessageThatMayHaveGoneIsAskedAboutBeforeItsWordsTakeIt(hubSays: String) async throws {
        let hub = FakeHub(), gate = Gate()
        gate.open = true
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        var waiting = PendingMessage(text: "继续", images: [])
        waiting.dispatched = true
        waiting.state = .waiting
        model.chat(key).pending = [waiting]
        if hubSays == "done" { hub.on("GET", op(waiting.id), json: #"{"state":"done"}"#) }
        if hubSays == "out of reach" { hub.on("GET", op(waiting.id)) { _ in throw URLError(.notConnectedToInternet) } }

        try await line(1, model, socket, gate)
        #expect(model.chat(key).pending.map(\.id) == [waiting.id], "gone before anybody was asked")
        model.flushOutbox()
        try await until { !hub.sent("GET", op(waiting.id)).isEmpty }
        #expect(!hub.sent("GET", op(waiting.id)).isEmpty, "nobody asked the hub")
        if hubSays == "out of reach" {
            try await Task.sleep(for: .milliseconds(200))
            #expect(model.chat(key).pending.map(\.state) == [.waiting] && hub.sent("POST", messages).isEmpty)
            hub.on("GET", op(waiting.id), json: #"{"state":"done"}"#) // it can be asked again: it had gone
            model.flushOutbox()
        }
        try await until { hubSays == "none" ? model.chat(key).pending.first?.state == .sent : model.chat(key).pending.isEmpty }
        let posts = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(posts == (hubSays == "none" ? [waiting.id.uuidString.lowercased()] : []))
        #expect(model.chat(key).pending.map(\.state) == (hubSays == "none" ? [.sent] : []))
    }

    /// The hand-off sheet: the message's own copy came while the hub still said "unknown". Reported as failed, the person
    /// sent it again.
    @Test func aHandOffWhoseCopyIsInTheChatWasSent() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        var result: InboxHandOffModel.AgentSendResult?
        let sending = Task { @MainActor in result = await model.sendForHandOff(key, text: "继续") }
        defer { sending.cancel() }
        try await until { !hub.sent("POST", messages).isEmpty }
        let sent = try #require(model.chat(key).pending.first)
        try await line(1, model, socket, gate, id: sent.id)
        gate.error = Self.unknown
        gate.open = true
        try await until { result != nil }
        #expect(try #require(result).delivered)
        #expect(hub.sent("POST", messages).count == 1)
    }
}

// MARK: - Every end of a send, in every situation

/// What became of the request, by where its message was then or what the person did next. One
/// hub answers as docs/protocol/protocol.md says ("Operation receipts"): an id is typed once, and a repeat gets the first
/// answer. The rules it holds: never typed twice unless the person sent it again after reading that it may have arrived; never
/// gone without having arrived, unless the person deleted it; and nothing left behind keeps a later message from going.
extension EchoedSendFailureTests {
    nonisolated enum Fate: String, CaseIterable, Sendable {
        /// The hub refused it and typed nothing. / It got lost on its way. / It arrived, the answer got lost. / The hub cannot say.
        case refused, neverArrived, arrived, unknown
        /// It arrived and the hub is still at it. / It arrived, and the hub cannot be asked. / It arrived; an older hub with no receipts.
        case running, outOfReach, noReceipts
    }

    nonisolated enum Moment: String, CaseIterable, Sendable {
        /// The bubble is there. / The same words took it while the request was out. / The same words came afterwards.
        case there, taken, after
        /// Deleted. / Deleted, then Undo. / Retry Now while it waits. / Retry once it failed, without and with the same words in the chat.
        case deleted, undone, retriedNow, retried, retriedAfter
        /// Killed while the request was out, and started again; the same after the words had come. / Killed later, then the words.
        case reopened, reopenedTaken, reopenedAfter
    }

    /// The bubble at the end: sent, gone, waiting, failed with nothing typed, or failed and maybe typed.
    nonisolated enum End: Sendable { case sent, gone, waits, refused, unsure }

    private static let ends: [Moment: [End]] = [
        //              refused   lost   arrived  unknown  running  out of reach  no receipts
        .there:         [.refused, .sent, .sent, .unsure, .sent, .waits, .sent],
        .taken:         [.refused, .sent, .gone, .unsure, .gone, .waits, .gone],
        .after:         [.refused, .sent, .gone, .unsure, .gone, .waits, .gone],
        .deleted:       [.gone, .gone, .gone, .gone, .gone, .gone, .gone],
        .undone:        [.refused, .sent, .sent, .unsure, .sent, .waits, .sent],
        .retriedNow:    [.refused, .sent, .sent, .unsure, .sent, .waits, .sent],
        .retried:       [.sent, .sent, .sent, .sent, .sent, .waits, .sent],
        .retriedAfter:  [.sent, .sent, .gone, .sent, .gone, .unsure, .gone],
        .reopened:      [.sent, .sent, .sent, .unsure, .sent, .waits, .sent],
        .reopenedTaken: [.refused, .sent, .gone, .unsure, .gone, .waits, .gone],
        .reopenedAfter: [.refused, .sent, .gone, .unsure, .gone, .waits, .gone],
    ]

    /// The hub: what it keeps of each id, and which it typed.
    private final class Receipts {
        var kept: [String: String] = [:]
        var typed: [String] = [], posted: [String] = []
        var reachable = true
        private var askedWhileRunning = false

        /// What it says of an id; one it is still at is done by the next question.
        func state(_ id: String) throws -> String? {
            guard reachable else { throw EchoedSendFailureTests.noAnswer }
            guard kept[id] == "pending" else { return kept[id] }
            defer { askedWhileRunning = true }
            if askedWhileRunning { kept[id] = "done" }
            return kept[id]
        }
    }

    /// No answer came. It has a code, so it is not one of the gaps that a send tries again through by itself.
    nonisolated private static let noAnswer = APIError(status: 504, message: "No answer", fields: ["code": "timeout"])

    private func answer(_ hub: FakeHub, _ receipts: Receipts, _ first: Fate, _ gate: Gate) {
        gate.answers = false
        hub.onAsync("POST", messages) { request in
            let id = (request.headers[OpRetry.header] ?? "").lowercased(), isFirst = receipts.posted.isEmpty
            receipts.posted.append(id)
            hub.on("GET", "/api/v1/ops/\(id)") { _ in
                let state = try receipts.state(id)
                guard let state, first != .noReceipts else { throw APIError(status: 404, message: "no such op") }
                return Data(#"{"state":"\#(state)"}"#.utf8)
            }
            if isFirst {
                switch first {
                case .refused: receipts.kept[id] = "failed"
                case .neverArrived: break
                case .arrived, .outOfReach, .noReceipts: receipts.kept[id] = "done"
                case .unknown: receipts.kept[id] = "unknown"
                case .running: receipts.kept[id] = "pending"
                }
                if first != .refused, first != .neverArrived { receipts.typed.append(id) }
                if first == .outOfReach { receipts.reachable = false }
                while !gate.open { try await Task.sleep(for: .milliseconds(5)) }
                switch first {
                case .refused:
                    throw APIError(status: 409, message: "Finish the draft on the computer first", fields: ["code": "input_draft", "delivered": "none"])
                case .unknown: throw Self.unknown
                default: throw Self.noAnswer
                }
            }
            switch try receipts.state(id) {
            case "done"?: break
            case let state? where state != "failed": return Data(#"{"state":"\#(state)"}"#.utf8)
            default: // never seen, or refused with nothing typed: it is typed now
                receipts.typed.append(id)
                receipts.kept[id] = "done"
            }
            return Data(#"{"ok":true}"#.utf8)
        }
    }

    private func end(_ model: AppModel) -> End? {
        guard let message = model.chat(key).pending.first else { return model.echoed.isEmpty ? .gone : nil }
        switch message.state {
        case .sent: return .sent
        case .waiting: return .waits
        case .failed: return message.refused == true ? .refused : message.mayHaveArrived == true ? .unsure : nil
        case .sending: return nil
        }
    }

    @Test(arguments: Moment.allCases, Fate.allCases) func everyEndOfASend(moment: Moment, fate: Fate) async throws {
        try await play(moment, fate, withSwitch: false)
    }

    /// The same with a message that takes the chat to another Agent engine.
    @Test(arguments: Moment.allCases, Fate.allCases) func everyEndOfASendWithAnEngineSwitch(moment: Moment, fate: Fate) async throws {
        try await play(moment, fate, withSwitch: true)
    }

    private func play(_ moment: Moment, _ fate: Fate, withSwitch: Bool) async throws {
        let hub = FakeHub(), gate = Gate(), receipts = Receipts()
        defer { gate.open = true }
        answer(hub, receipts, fate, gate)
        let features = SyncHub.features.filter { fate != .noReceipts || $0 != "client_ops" } + (withSwitch ? ["engine_switch"] : [])
        let row = withSwitch ? Self.switching : [:]
        var (model, socket) = try await connected(hub, gate, features: features, row: row)
        defer { finish(model) }

        #expect(model.sendNow(key, text: "继续", isOwnerComposer: true))
        let sent = try #require(model.chat(key).pending.first), id = sent.id.uuidString.lowercased()
        try #require((sent.switchIntent != nil) == withSwitch)
        try await until { receipts.posted == [id] }
        try #require(receipts.posted == [id])
        if moment == .taken || moment == .reopenedTaken {
            try await line(1, model, socket, gate)
            try #require(model.chat(key).pending.isEmpty)
        }
        if moment != .reopened, moment != .reopenedTaken { // the send ends
            gate.open = true
            try await until { model.echoed.isEmpty && model.chat(key).pending.first?.state != .sending }
        }
        switch moment {
        case .there, .taken: break
        case .after: try await line(1, model, socket, gate)
        case .deleted, .undone:
            let shown = try #require(model.chat(key).pending.first)
            model.discard(key, shown)
            try #require(model.chat(key).pending.isEmpty)
            if moment == .undone { model.undoDiscard(key, shown, at: 0) }
        case .retriedNow:
            if let waiting = model.chat(key).pending.first(where: { $0.state == .waiting }) { model.retry(key, waiting) }
        case .retried, .retriedAfter:
            if moment == .retriedAfter { try await line(1, model, socket, gate) }
            try await giveUp(model, receipts)
            receipts.reachable = fate != .outOfReach
            if let failed = model.chat(key).pending.first { model.retry(key, failed) }
        case .reopened, .reopenedTaken, .reopenedAfter:
            model.writeOutbox()
            await CacheWrites.drain()
            finish(model)
            if moment == .reopenedAfter { // the next launch reads the words with the chat
                gate.lines.append(.object(["id": .string("l1#0"), "seq": .number(1), "role": .string("user"), "kind": .string("text"),
                                           "text": .string("继续"), "ts": .string(ISO8601DateFormatter().string(from: .now))]))
            }
            (model, socket) = try await connected(hub, gate, features: features, row: row, folder: model.stateFolder)
            if moment == .reopenedAfter, model.chat(key).items.isEmpty { await model.loadInitial(key) }
        }

        let column = try #require(Fate.allCases.firstIndex(of: fate))
        let expected = try #require(Self.ends[moment])[column]
        try await until {
            model.flushOutbox()
            return end(model) == expected
        }
        for _ in 0..<5 { // and it stays so
            model.flushOutbox()
            try await Task.sleep(for: .milliseconds(10))
        }
        try await until { model.chat(key).pending.first?.state != .sending }
        #expect(end(model) == expected, "\(model.chat(key).pending.map { "\($0.state) refused \($0.refused == true) unsure \($0.mayHaveArrived == true)" })")
        #expect(model.chat(key).pending.count <= 1)

        // Typed once, or not at all when it never arrived; twice only where the person sent it again after "It may have reached…".
        let arrivedFirst = fate != .refused && fate != .neverArrived
        let sentAgain = fate == .unknown && (moment == .retried || moment == .retriedAfter)
        #expect(receipts.typed.count == (arrivedFirst || expected == .sent ? 1 : 0) + (sentAgain ? 1 : 0), "typed \(receipts.typed)")
        // Another id only by the person's Retry on a failed one.
        let renewed = sentAgain || fate == .refused && (moment == .retried || moment == .retriedAfter) || fate == .neverArrived && moment == .retriedAfter
        #expect(Set(receipts.posted).count == (renewed ? 2 : 1), "\(receipts.posted)")
        if expected == .unsure { #expect(model.chat(key).pending.first?.failure?.isEmpty == false, "nothing says why") }

        // Whatever is left can be deleted, and then the next message goes.
        receipts.reachable = true
        if let left = model.chat(key).pending.first(where: \.onlyHere) { model.discard(key, left) }
        var later = PendingMessage(text: "And then the tests", images: [])
        later.dispatched = false
        later.state = .waiting
        model.chat(key).pending.append(later)
        try await until {
            model.flushOutbox()
            return receipts.typed.last == later.id.uuidString.lowercased()
        }
        #expect(receipts.typed.last == later.id.uuidString.lowercased(), "the next message is held up")
    }

    /// The link is up and nothing answers for a minute: the message fails. One that failed already stays as it is.
    private func giveUp(_ model: AppModel, _ receipts: Receipts) async throws {
        guard model.chat(key).pending.first?.state == .waiting else { return }
        receipts.reachable = false
        model.chat(key).pending[0].stalledSince = Date.now.addingTimeInterval(-OutboxWait.connectedLimit)
        try await until {
            model.flushOutbox()
            return model.chat(key).pending.first?.state == .failed
        }
        try #require(model.chat(key).pending.first?.state == .failed)
    }

    /// Deleted while the hub is being asked: whatever it answers, nothing goes and nothing comes back.
    @Test(arguments: ["none", "done", "unknown"]) func deletedWhileTheHubIsAsked(hubSays: String) async throws {
        let hub = FakeHub(), gate = Gate(), asked = Gate()
        gate.open = true
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        var waiting = PendingMessage(text: "继续", images: [])
        waiting.dispatched = true
        waiting.state = .waiting
        model.chat(key).pending = [waiting]
        hub.onAsync("GET", op(waiting.id)) { _ in
            while !asked.open { try await Task.sleep(for: .milliseconds(5)) }
            guard hubSays != "none" else { throw APIError(status: 404, message: "no such op") }
            return Data(#"{"state":"\#(hubSays)"}"#.utf8)
        }
        try await line(1, model, socket, gate)
        model.flushOutbox()
        try await until { !hub.sent("GET", op(waiting.id)).isEmpty }
        model.discard(key, try #require(model.chat(key).pending.first))
        asked.open = true
        try await until { model.flushingOutbox.isEmpty }
        #expect(model.chat(key).pending.isEmpty && hub.sent("POST", messages).isEmpty)
    }

    // MARK: Beside the table

    /// A chat whose row waits for a switch to another Agent engine.
    private static let switching: [String: JSONValue] = [
        "agent": .string("claude"), "launcher": .string("claude"), "pane_id": .string("herdr:1"),
        "capabilities": .object(["read": .bool(true), "send": .bool(true), "model": .bool(true)]),
        "pending_switch": .object(["launcher": .string("codex"), "agent": .string("codex"), "at": .string("2026-11-12T10:00:00Z")])]

    /// A message that left a while ago and has had no answer.
    private func unanswered(_ text: String, secondsAgo: TimeInterval = 30) -> PendingMessage {
        var message = PendingMessage(text: text, images: [])
        message.createdAt = Date.now.addingTimeInterval(-secondsAgo)
        message.dispatched = true
        message.state = .waiting
        return message
    }

    /// Three times the same words, all without an answer, and two lines with them: each bubble goes by its own receipt.
    @Test func theSameWordsThreeTimesEachGoByTheirOwnReceipt() async throws {
        let hub = FakeHub(), gate = Gate(), receipts = Receipts()
        gate.answers = false
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        let sent = [unanswered("继续", secondsAgo: 30), unanswered("继续", secondsAgo: 20), unanswered("继续", secondsAgo: 10)]
        let ids = sent.map { $0.id.uuidString.lowercased() }
        receipts.kept = [ids[0]: "done", ids[2]: "done"] // the second never arrived
        for (message, id) in zip(sent, ids) {
            hub.on("GET", op(message.id)) { _ in
                guard let state = receipts.kept[id] else { throw APIError(status: 404, message: "no such op") }
                return Data(#"{"state":"\#(state)"}"#.utf8)
            }
        }
        hub.on("POST", messages) { request in
            let id = (request.headers[OpRetry.header] ?? "").lowercased()
            receipts.posted.append(id)
            if receipts.kept[id] != "done" { receipts.typed.append(id) }
            receipts.kept[id] = "done"
            return Data(#"{"ok":true}"#.utf8)
        }
        model.chat(key).pending = sent
        try await line(1, model, socket, gate)
        try await line(2, model, socket, gate)
        try await until {
            model.flushOutbox()
            return model.chat(key).pending.map(\.state) == [.sent, .sent]
        }
        #expect(model.chat(key).pending.map(\.id) == [sent[1].id, sent[2].id])
        #expect(receipts.typed == [ids[1]], "\(receipts.typed)")
        try await line(3, model, socket, gate, id: sent[2].id)
        #expect(model.chat(key).pending.map(\.id) == [sent[1].id], "a line took another message's bubble")
    }

    /// Paired again with the same hub: it does not show the old receipt, and refuses the id. Nothing is typed, and it is said.
    @Test func afterPairingAgainNothingIsTypedTwice() async throws {
        let hub = FakeHub(), gate = Gate()
        gate.open = true
        gate.error = APIError(status: 409, message: "This id was used before", fields: ["code": "op_id_reused"])
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        let sent = unanswered("继续")
        model.chat(key).pending = [sent]
        try await line(1, model, socket, gate)
        model.flushOutbox()
        try await until { model.chat(key).pending.first?.state == .failed }
        #expect(model.chat(key).pending.map(\.id) == [sent.id] && model.chat(key).pending.first?.mayHaveArrived == true)
        #expect(model.toast?.message == AppModel.mayHaveArrived && hub.sent("POST", messages).count == 1)
    }

    /// The hub could not be asked when the words of a failed message came. It is asked again once the app has caught up.
    @Test func aFailedBubbleIsAskedAboutAgainAfterACatchUp() async throws {
        let hub = FakeHub(), gate = Gate()
        gate.error = Self.unknown
        gate.open = true
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        #expect(model.sendNow(key, text: "继续"))
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first)
        hub.on("GET", op(failed.id)) { _ in throw URLError(.notConnectedToInternet) }
        try await line(1, model, socket, gate)
        try await until { !hub.sent("GET", op(failed.id)).isEmpty }
        #expect(model.chat(key).pending.map(\.id) == [failed.id])
        hub.on("GET", op(failed.id), json: #"{"state":"done"}"#)
        model.connection.onCaughtUp?()
        try await until { model.chat(key).pending.isEmpty }
        #expect(model.chat(key).pending.isEmpty, "it stays beside its own copy")
        #expect(hub.sent("POST", messages).count == 1)
    }

    /// The words took the bubble, and the send ended with an error that says nothing of the message (a proxy's). The hub has it:
    /// the bubble does not stay. It never saw it: the bubble is there, and Retry sends it once, under its id.
    @Test(arguments: [true, false]) func anErrorThatProvesNothingIsCheckedToo(arrived: Bool) async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        let sent = try await sendBehind(model, socket, hub, gate)
        if arrived { hub.on("GET", op(sent.id), json: #"{"state":"done"}"#) }
        gate.error = APIError(status: 520, message: "Web server returned an unknown error")
        gate.open = true
        try await until { !hub.sent("GET", op(sent.id)).isEmpty && model.chat(key).pending.isEmpty == arrived }
        #expect(!hub.sent("GET", op(sent.id)).isEmpty, "nobody asked the hub")
        #expect(model.chat(key).pending.map(\.state) == (arrived ? [] : [.failed]) && model.echoed.isEmpty)
        #expect(hub.sent("POST", messages).count == 1)
        guard !arrived else { return }
        gate.error = nil
        model.retry(key, try #require(model.chat(key).pending.first))
        try await until { model.chat(key).pending.first?.state == .sent }
        let posts = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(posts == [sent.id, sent.id].map { $0.uuidString.lowercased() })
    }

    /// Two without an answer: an ordinary one, whose words then came, and after it one with an Agent switch. The switch has to end
    /// before anything else goes, so it goes first; neither holds up the other.
    @Test(arguments: [true, false]) func anOlderMessageDoesNotHoldUpASwitch(olderArrived: Bool) async throws {
        let hub = FakeHub(), gate = Gate()
        gate.open = true
        gate.error = Self.noAnswer
        let (model, socket) = try await connected(hub, gate, features: SyncHub.features + ["engine_switch"], row: Self.switching)
        defer { finish(model) }
        #expect(model.sendNow(key, text: "And then the tests", isOwnerComposer: true))
        try await until { model.chat(key).pending.first?.state == .waiting }
        let switching = try #require(model.chat(key).pending.first), older = unanswered("继续")
        try #require(switching.state == .waiting && switching.switchIntent != nil)
        model.chat(key).pending.insert(older, at: 0)
        if olderArrived { hub.on("GET", op(older.id), json: #"{"state":"done"}"#) }
        try await line(1, model, socket, gate)
        gate.error = nil
        try await until {
            model.flushOutbox()
            return model.chat(key).pending.allSatisfy { $0.state == .sent }
        }
        #expect(model.chat(key).pending.map(\.state) == (olderArrived ? [.sent] : [.sent, .sent]), "one holds up the other")
        let posts = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(posts == ([switching.id, switching.id] + (olderArrived ? [] : [older.id])).map { $0.uuidString.lowercased() }, "\(posts)")
    }

    /// Refused by the hub in an answer that says nothing of delivery (its rule: a 4xx typed nothing). The words had taken the bubble:
    /// it is back as refused, nobody is asked, and Resend sends it at once.
    @Test func aRefusalWithoutAWordOfDeliveryIsOneToo() async throws {
        let hub = FakeHub(), gate = Gate()
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        let sent = try await sendBehind(model, socket, hub, gate)
        gate.error = Self.refusal
        gate.open = true
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first)
        #expect(failed.refused == true && failed.failure?.contains("sign-in recovery is paused") == true, "\(failed.failure ?? "no reason")")
        gate.error = nil
        model.retry(key, failed)
        try await until { model.chat(key).pending.first?.state == .sent }
        let posts = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(posts.count == 2 && posts.first == sent.id.uuidString.lowercased() && Set(posts).count == 2, "\(posts)")
        #expect(hub.sent("GET", op(sent.id)).isEmpty)
    }

    /// The same answer to a message that had left before without one: the first try may have gone, so it keeps its id.
    @Test func aRefusalAfterATryWithoutAnAnswerKeepsTheID() async throws {
        let hub = FakeHub(), gate = Gate()
        gate.open = true
        gate.error = Self.refusal
        let (model, _) = try await connected(hub, gate)
        defer { finish(model) }
        let sent = unanswered("继续")
        model.chat(key).pending = [sent]
        model.flushOutbox()
        try await until { model.chat(key).pending.first?.state == .failed }
        let failed = try #require(model.chat(key).pending.first)
        #expect(failed.state == .failed && failed.refused != true)
        gate.error = nil
        model.retry(key, failed)
        try await until { model.chat(key).pending.first?.state == .sent }
        let posts = hub.sent("POST", messages).compactMap { $0.headers[OpRetry.header]?.lowercased() }
        #expect(posts == [sent.id, sent.id].map { $0.uuidString.lowercased() }, "\(posts)")
    }

    nonisolated private static let refusal = APIError(status: 409, message: "Automatic sign-in recovery is paused", fields: ["code": "runtime_error"])

    /// Send in the hand-off sheet is a new message: when nobody knows whether the first one went, the sheet says to look first.
    /// A refusal keeps its own reason.
    @Test(arguments: ["no answer", "a proxy's error", "a refusal"]) func aHandOffThatMayHaveGoneSaysSo(end: String) async throws {
        let hub = FakeHub(), gate = Gate()
        gate.open = true
        gate.error = switch end {
        case "no answer": Self.noAnswer
        case "a refusal": Self.refusal
        default: APIError(status: 520, message: "Web server returned an unknown error")
        }
        let (model, _) = try await connected(hub, gate)
        defer { finish(model) }
        var result: InboxHandOffModel.AgentSendResult?
        let sending = Task { @MainActor in result = await model.sendForHandOff(key, text: "继续") }
        defer { sending.cancel() }
        try await until { model.chat(key).pending.first?.state == (end == "no answer" ? .waiting : .failed) }
        if end == "no answer" {
            try #require(model.chat(key).pending.first?.state == .waiting)
            model.chat(key).pending[0].stalledSince = Date.now.addingTimeInterval(-OutboxWait.connectedLimit)
            model.flushOutbox()
        }
        try await until { result != nil }
        let told = try #require(result)
        #expect(!told.delivered)
        if end == "a refusal" {
            #expect(told.error?.contains("sign-in recovery is paused") == true, "\(told.error ?? "nothing")")
        } else {
            #expect(told.error == AppModel.mayHaveArrived, "\(told.error ?? "nothing")")
        }
    }

    /// The first try went without an answer, and the next one was stopped by something else: the first may still have arrived.
    @Test(arguments: ["the computer is offline", "a proxy refuses it"]) func aHandOffStoppedOnItsSecondTryMayHaveGone(stop: String) async throws {
        let hub = FakeHub(), gate = Gate()
        gate.open = true
        gate.error = Self.noAnswer
        let (model, socket) = try await connected(hub, gate)
        defer { finish(model) }
        var result: InboxHandOffModel.AgentSendResult?
        let sending = Task { @MainActor in result = await model.sendForHandOff(key, text: "继续") }
        defer { sending.cancel() }
        try await until { model.chat(key).pending.first?.state == .waiting }
        try #require(model.chat(key).pending.first?.state == .waiting && hub.sent("POST", messages).count == 1)
        if stop == "a proxy refuses it" {
            gate.error = APIError(status: 403, message: "Forbidden")
        } else {
            socket.send(.object(["type": .string("machines"), "machines": .array([.object(["id": .string(key.machineID), "name": .string("Laptop"),
                                                                                         "kind": .string("local"), "online": .bool(false)])])]))
            try await until { model.machine(key.machineRef)?.online == false }
        }
        model.flushOutbox()
        try await until { result != nil }
        let told = try #require(result)
        #expect(!told.delivered && told.error == AppModel.mayHaveArrived, "\(told.error ?? "nothing")")
        #expect(hub.sent("POST", messages).count == (stop == "a proxy refuses it" ? 2 : 1))
    }

    /// A hand-off whose first answer says nothing final, and how it ends afterwards by itself. Each time the sheet has to follow it:
    /// said to have failed, it was sent again.
    @Test(arguments: ["held for later", "sent after an effort change", "refused by a proxy after a gap", "deleted in the chat"])
    func aHandOffIsFollowedToItsEnd(end: String) async throws {
        let hub = FakeHub(), gate = Gate(), receipts = Receipts()
        gate.answers = false
        hub.on("POST", messages) { request in
            receipts.posted.append((request.headers[OpRetry.header] ?? "").lowercased())
            switch (end, receipts.posted.count) {
            case ("held for later", 2...): return Data(#"{"ok":true,"delivered":"later"}"#.utf8)
            case ("sent after an effort change", 1):
                throw APIError(status: 409, message: "Effort is changing", fields: ["code": "effort_change_pending", "delivered": "none", "effort": "high"])
            case ("sent after an effort change", _): return Data(#"{"ok":true}"#.utf8)
            case ("refused by a proxy after a gap", 1): throw URLError(.timedOut) // the send tries again by itself
            case ("refused by a proxy after a gap", _): throw APIError(status: 403, message: "Forbidden")
            default: throw Self.noAnswer
            }
        }
        let (model, _) = try await connected(hub, gate, row: ["effort": .string("high")])
        defer { finish(model) }
        var result: InboxHandOffModel.AgentSendResult?
        let sending = Task { @MainActor in result = await model.sendForHandOff(key, text: "继续") }
        defer { sending.cancel() }
        try await until { !receipts.posted.isEmpty && model.chat(key).pending.first?.state != .sending }
        if end == "deleted in the chat" { model.discard(key, try #require(model.chat(key).pending.first)) }
        try await until {
            model.flushOutbox()
            return result != nil
        }
        let told = try #require(result)
        switch end {
        case "held for later": #expect(told.delivered && told.kept && !told.filed)
        case "sent after an effort change":
            #expect(told.delivered && !told.kept, "\(told.error ?? "nothing")")
            #expect(receipts.posted.count == 2 && Set(receipts.posted).count == 2, "\(receipts.posted)")
        default: #expect(!told.delivered && told.error == AppModel.mayHaveArrived, "\(told.error ?? "nothing")")
        }
    }
}
