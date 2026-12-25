import CoreGraphics
import Foundation
import PersonaKit
import PersonaWire
import Testing
@testable import Persona

/// Wave 1 B3: Apple local verification alignment with `docs/review/ux-invariants.md` (U1-U6, R4) and
/// `docs/apple/performance.md`. Every assertion is in memory: no simulator screenshots, recordings or committed
/// image baselines. Existing suites keep their narrower unit coverage; these tests assert the cross-client
/// invariant clauses that the Apple presentation path composes.
@MainActor
@Suite(.serialized)
struct UXInvariantsTests {
    private let tempRoot = FileManager.default.temporaryDirectory

    private func item(_ seq: Int, role: String = "assistant", kind: ItemKind = .text, text: String? = nil) -> Item {
        Item(id: "synthetic-\(seq)#0", seq: seq, ts: nil, role: role, kind: kind, text: text,
             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    private func temporaryModel(_ name: String) -> (AppModel, URL) {
        let folder = tempRoot.appending(path: "ux-invariants-\(name)-\(UUID().uuidString)")
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        return (model, folder)
    }

    private func decode<T: Decodable>(_ type: T.Type, _ json: String) throws -> T {
        try JSON.decoder.decode(type, from: Data(json.utf8))
    }

    private func delete(_ folder: URL) {
        try? FileManager.default.removeItem(at: folder)
    }

    // MARK: - U1: What you see is what you approve

    @Test func permissionPreviewPresentationTracksOnlyTheDisplayedRevision() {
        let row = TaskPermissionPreview(
            requested: "bypassPermissions", source: "launcher", reason: "unverified", ownerConfirmable: true,
            revision: "rev-1", machine: "m1", workspace: "/work", launcher: "cc-wrapper", agent: "claude"
        )
        let review = PlanPermissionReview(permissions: [row], readyCount: 0, blockedCount: 1)
        let choices = PlanChoices()
        choices.previewKey = "plan-1"
        choices.preview = review
        choices.ownerConfirmed[0] = "rev-1"

        #expect(choices.confirmedRows(review) == [0])
        #expect(choices.activePreview(for: "plan-1") == review)
        #expect(choices.activePreview(for: "plan-2") == nil, "a preview for another key is never presented")

        choices.ownerConfirmed[0] = "rev-0"
        #expect(choices.confirmedRows(review).isEmpty, "a stale revision never counts as confirmed")

        choices.ownerConfirmed[0] = "rev-1"
        choices.remember = true
        choices.scheduleGrant = true
        choices.previewFailedChanged()
        #expect(choices.permissionChanged)
        #expect(!choices.remember && !choices.scheduleGrant, "changed permissions clear every standing grant choice")
        #expect(choices.previewAttempt == 1, "the view asks for a fresh preview")
        #expect(choices.activePreview(for: "plan-1") == review)
        #expect(choices.activePreview(for: "plan-1|1") == nil, "the retry key does not show the previous review")
    }

    @Test func permissionPreviewWithMissingRevisionFailsClosed() throws {
        let row = TaskPermissionPreview(
            requested: "bypassPermissions", source: "launcher", reason: "unverified", ownerConfirmable: true,
            revision: "", machine: "m1", workspace: "/work", launcher: "cc-wrapper", agent: "claude"
        )
        let review = PlanPermissionReview(permissions: [row], readyCount: 0, blockedCount: 1)
        let choices = PlanChoices()
        choices.ownerConfirmed[0] = row.revision
        #expect(row.confirmableRevision == nil)
        #expect(choices.confirmedRows(review).isEmpty,
                "a missing revision is never counted as confirmed")

        let blank = TaskPermissionPreview(
            requested: "bypassPermissions", source: "launcher", reason: "unverified", ownerConfirmable: true,
            revision: " \t\n ", machine: "m1", workspace: "/work", launcher: "cc-wrapper", agent: "claude"
        )
        let blankReview = PlanPermissionReview(permissions: [blank], readyCount: 0, blockedCount: 1)
        let blankChoices = PlanChoices()
        blankChoices.ownerConfirmed[0] = blank.revision
        #expect(blank.confirmableRevision == nil)
        #expect(blankChoices.confirmedRows(blankReview).isEmpty,
                "a whitespace-only revision is never counted as confirmed")

        let decoded = try decode(PlanPermissionReview.self, """
        {"permissions":[{"requested":"auto","source":"agent","reason":"unverified","owner_confirmable":true}],
         "ready_count":0,"blocked_count":1}
        """)
        #expect(decoded.permissions.count == 1 && decoded.permissions[0].revision.isEmpty)
        #expect(decoded.permissions[0].confirmableRevision == nil)
        let decodedChoices = PlanChoices()
        decodedChoices.ownerConfirmed[0] = ""
        #expect(decodedChoices.confirmedRows(decoded).isEmpty,
                "a row whose revision is omitted on the wire is never counted as confirmed")
    }

    // MARK: - U2: Native approval cards and terminal screen cards are mutually exclusive

    @Test func settledScreenCardNeverResurrectsBesideTheNativeApprovalCard() throws {
        let (model, folder) = temporaryModel("u2")
        defer { delete(folder) }

        let screen = try decode(Interaction.self, """
        {"id":"scr_mac_s_1","machine_id":"mac","session_id":"s","kind":"screen",
         "created_at":"2026-12-01T08:00:00.123456789Z","screen":"Allow this command?"}
        """)
        let native = try decode(Interaction.self, """
        {"id":"perm-1","machine_id":"mac","session_id":"s","kind":"permission",
         "created_at":"2026-12-01T08:00:01.123456789Z","tool_name":"Bash"}
        """)

        model.handle(.interaction(screen), group: "")
        model.handle(.interaction(native), group: "")
        #expect(model.pendingInteractions.map(\.id) == [screen.id, native.id])
        #expect(native.kind == .permission && screen.kind == .screen)

        // The hub settles the terminal screen card as the native approval card takes the same request.
        model.handle(.interactionResolvedOccurrence(screen.id, assistant: nil, createdAt: try #require(screen.createdAtWire)),
                     group: "")
        #expect(model.pendingInteractions.map(\.id) == [native.id], "the request is shown on one surface only")

        // A reconnect snapshot and a delayed live frame still carry the settled screen card.
        model.replaceInteractions("", [screen, native])
        model.handle(.interaction(screen), group: "")
        #expect(model.pendingInteractions.map(\.id) == [native.id], "a settled screen card never resurrects")

        // Settling the native card and reconnecting with both cards resurrects neither.
        model.handle(.interactionResolvedOccurrence(native.id, assistant: nil, createdAt: try #require(native.createdAtWire)),
                     group: "")
        model.replaceInteractions("", [screen, native])
        model.handle(.interaction(native), group: "")
        #expect(model.pendingInteractions.isEmpty)
    }

    // MARK: - U3: Owner-visible text, refusals and supervision markers

    @Test func ownerReplyStaysVisibleAndPolicyRefusalNeverBecomesAnOwnerBubble() throws {
        var owner = item(1, role: "user", text: "Owner reply words")
        owner.supervisionUser = true
        var finishUse = item(2, kind: .toolUse, text: nil)
        finishUse.toolUseID = "call-finish"
        finishUse.toolName = "mcp__persona__supervision_finish"
        finishUse.toolInput = .object(["visibility": .string("silent")])
        var receipt = item(3, role: "user", kind: .toolResult, text: #"{"visibility":"silent"}"#)
        receipt.toolUseID = finishUse.toolUseID
        let results = ["call-finish": receipt]
        #expect(Supervision.visible([owner, finishUse], results: results, live: false),
                "the owner's reply round stays visible even beside a silent finish")

        let key = SessionKey(machineID: "mac", sessionID: "s")
        let store = ChatStore(key: key)
        let prompt = item(1, role: "user", text: "Please handle the request")
        let refusal = try decode(Item.self, """
        {"id":"refusal#0","seq":2,"role":"system","kind":"notice",
         "text":"{\\"type\\":\\"system\\",\\"secret\\":\\"raw-record\\"}",
         "model_refusal":{"subtype":"model_refusal","category":"safety","text":"The provider declined this request."}}
        """)
        store.merge([prompt, refusal])
        let refusalText = try #require(store.items.last?.text)
        #expect(refusalText == "The provider declined this request.")
        #expect(refusalText.range(of: "raw-record") == nil)
        #expect(refusalText.range(of: "secret") == nil)
        let rows = ChatStore.buildRows(store.items)
        #expect(!rows.contains { row in
            if case .user(let it) = row {
                let text = it.text ?? ""
                return text.contains("declined") || text.contains("raw-record")
            }
            return false
        }, "a policy refusal is never rendered as an owner bubble")
        #expect(rows.contains { row in
            if case .notice(let it) = row { return it.text == "The provider declined this request." }
            return false
        })

        #expect(SupervisionActivity.words("Owner words\n<persona-supervision level=\"info\" />") ==
                .init(title: nil, text: "Owner words", stored: false),
                "internal supervision markers never leak into owner-visible text")
    }

    @Test func crossLocaleInterruptedNoticesMapToStopped() {
        // The hub's transcript notice in server/internal/i18n/locales/*/hub-transcript_text.json: en, zh-Hans, ja.
        // The CJK forms are written as Unicode scalars so this source stays ASCII-only.
        let zhHans = "\u{5DF2}\u{4E2D}\u{65AD}"
        let ja = "\u{4E2D}\u{65AD}\u{3057}\u{307E}\u{3057}\u{305F}"

        func foldedStatus(notice: String) -> SupervisionActivity.Status? {
            var trigger = item(1, role: "user", text: "Synthetic supervision input")
            trigger.injected = Injected(kind: "system", state: "supervise", line: "Synthetic supervision", level: "triage")
            var finish = item(3, kind: .toolUse, text: nil)
            finish.toolUseID = "call-finish"
            finish.toolName = "mcp__persona__supervision_finish"
            finish.toolInput = .object(["visibility": .string("silent")])
            var finishReceipt = item(4, role: "user", kind: .toolResult, text: #"{"visibility":"silent"}"#)
            finishReceipt.toolUseID = finish.toolUseID
            let noticeItem = item(5, role: "system", kind: .notice, text: notice)
            let items = [trigger, item(2, text: "Partial reply before the interruption"), finish, finishReceipt, noticeItem]
            let blocks = ChatStore.rebuild(items, settled: nil).blocks
            let lines = ChatLines(openWork: [], collaborationRoles: true, foldSupervision: true)
                .build(blocks, live: nil, streaming: false)
            return lines.first { line in
                if case .supervision = line.content { return true }
                return false
            }?.supervisionActivity?.status
        }

        #expect(foldedStatus(notice: zhHans) == .stopped)
        #expect(foldedStatus(notice: ja) == .stopped)
        #expect(foldedStatus(notice: "Interrupted") == .stopped,
                "the English Interrupted notice is reported as Stopped, never Handled")
    }

    // MARK: - U4: History scroll, send and undo

    @Test func historyScrollingAndComposerAnchorNeverStealControl() {
        var follow = ChatFollow()
        follow.touched()
        follow.scrolled(gap: 640)
        follow.released()
        #expect(follow.mode == .reading && follow.holdsBack && !follow.follows)

        follow.scrolled(gap: 0) // app content grew without the reader moving
        #expect(follow.mode == .reading, "geometry alone never steals the reader's scroll control")
        #expect(follow.toggledRow(atNewest: true) == .moment)
        #expect(follow.mode == .reading)

        #expect(TextViewScroll.settled(offset: 120, content: 400, height: 200, insetTop: 0, insetBottom: 0) == 120,
                "a manual draft scroll inside the content is preserved")
        #expect(TextViewScroll.settled(offset: 320, content: 240, height: 200, insetTop: 0, insetBottom: 0) == 40,
                "only an offset past the end is settled back")
    }

    @Test func optimisticSendReconcilesOneToOneWithItsEchoWithoutAFlicker() {
        let store = ChatStore(key: SessionKey(machineID: "box", sessionID: "send"))
        let first = PendingMessage(text: "Continue", images: [])
        let second = PendingMessage(text: "Continue", images: [])
        store.pending = [first, second]

        var echo = item(1, role: "user", text: "Continue")
        echo.clientMsgID = second.id.uuidString.lowercased()
        store.merge([echo])
        #expect(store.pending.map(\.id) == [first.id], "the echo settles exactly one bubble")
        #expect(store.arriving.map(\.id) == [second.id],
                "the settled bubble stays drawn until its transcript row is built")

        var nextEcho = item(2, role: "user", text: "Continue")
        nextEcho.clientMsgID = first.id.uuidString
        store.merge([nextEcho])
        #expect(store.pending.isEmpty)
        #expect(store.arriving.map(\.id) == [second.id, first.id], "a second echo settles the remaining bubble once")
    }

    @Test func reversibleArchiveOffersUndoThatUnarchives() async throws {
        let (model, folder) = temporaryModel("u4-archive")
        defer { delete(folder) }
        let hub = FakeHub()
        model.apiForTests = hub.client
        let session = try decode(Session.self, """
        {"machine_id":"hub","session_id":"c1","title":"Weekly notes","cwd":"/work","assistant":true,
         "status":"idle","state":"idle","updated_at":"2026-12-01T08:00:00Z"}
        """)
        model.applySessions([MachineRef(group: "", id: "hub"): [session]])
        let archivePath = "/api/v1/assistant/conversations/c1/archive"
        let unarchivePath = "/api/v1/assistant/conversations/c1/unarchive"
        hub.on("POST", archivePath, json: #"{"ok":true,"archived":true}"#)
        hub.on("POST", unarchivePath, json: #"{"ok":true,"archived":false}"#)

        await model.archiveConversation(session.key, true)
        #expect(hub.sent("POST", archivePath).count == 1)
        #expect(model.session(session.key)?.archived == true)
        let toast = try #require(model.toast)
        #expect(toast.action?.title == String(localized: "Undo"), "archiving a conversation offers Undo")
        try #require(toast.action).run()

        var waited = 0
        while hub.sent("POST", unarchivePath).isEmpty && waited < 300 {
            try await Task.sleep(for: .milliseconds(10))
            waited += 1
        }
        #expect(model.session(session.key)?.archived == false, "Undo restores the conversation")
        #expect(hub.sent("POST", unarchivePath).count == 1, "Undo asks the hub to unarchive the conversation")

        var settled = 0
        while model.toast?.message != String(localized: "Unarchived") && settled < 100 {
            try await Task.sleep(for: .milliseconds(10))
            settled += 1
        }
        #expect(model.toast?.message == String(localized: "Unarchived"))
        #expect(model.toast?.action == nil, "unarchiving is not itself reversible")
    }

    // MARK: - U5: Streaming Markdown and cards

    @Test func streamingMarkdownKeepsTildeRangesLiteralAndClosesUnclosedFencesSafely() {
        let full = "Latency moved from ~14~16 ms.\n\n```swift\nlet pair = ~1~2\n"
        var lastDone: [String] = []
        for length in stride(from: 1, through: full.count, by: 2) {
            let prefix = String(full.prefix(length))
            let parts = StreamChunks.split(prefix)
            #expect(Array(parts.done.prefix(lastDone.count)) == lastDone,
                    "finished chunks never change as the reply streams in")
            lastDone = parts.done
        }

        let parts = StreamChunks.split(full)
        #expect(parts.done == ["Latency moved from ~14~16 ms."])
        #expect(parts.tail.hasPrefix("```swift"))
        #expect(SingleTildeEscape.apply(parts.done[0]) == "Latency moved from \\~14\\~16 ms.",
                "numeric tilde ranges stay literal Markdown instead of becoming strikethrough")
        #expect(SingleTildeEscape.apply(parts.tail) == parts.tail,
                "inside an unclosed fence tildes stay code verbatim")
        #expect(StreamRepair.repair(parts.tail) == parts.tail + "```",
                "an unclosed fence is closed for display without swallowing the reply")
        #expect(StreamRepair.repair(parts.done.joined(separator: "\n\n")) == parts.done.joined(separator: "\n\n"))
    }

    @Test func cardEvaluationIsBoundedAndFallsBackWhenUndefined() throws {
        let base = try decode(Interaction.self, """
        {"id":"ix-card","machine_id":"m","session_id":"s","kind":"question","can_cancel":true}
        """)
        let own = CardActions.agentCard(base, localOnly: false)
        #expect(own.skip != nil && own.handBack != nil && own.writeOther != nil)

        let malformed = try decode(Interaction.self, """
        {"id":"ix-card-malformed","machine_id":"m","session_id":"s","kind":"question","can_cancel":true,"card":"not-an-object"}
        """)
        #expect(malformed.card == nil)
        #expect(CardActions.agentCard(malformed, localOnly: false) == own,
                "a malformed card declaration falls back to the app's own actions")

        var unknown = base
        unknown.card = PendingCard(cardClass: .unknown("future_class"), actions: [.init(key: .skip)])
        #expect(CardActions.declared(unknown.card) == nil)
        #expect(CardActions.agentCard(unknown, localOnly: false) == own,
                "an unknown card class or action falls back instead of dropping controls")

        let budget = HTMLExecutionBudget()
        let first = UUID(), second = UUID(), third = UUID()
        #expect(budget.acquire(first) && budget.acquire(first))
        #expect(budget.acquire(second))
        #expect(!budget.acquire(third), "at most two HTML card pages evaluate at once")
        budget.release(first)
        #expect(budget.acquire(third))
    }

    // MARK: - U6: Core UI governance

    @Test func optionalPlacementsStayHiddenUntilAcceptedAndProtectionIsNotWeakened() {
        let regionID = UIPlacementRegionID("core/conversation.header")
        let tasks = UIPlacementID("core/conversation.tasks")
        let future = UIPlacementID("core/conversation.future")
        let foreign = UIPlacementID("core/conversation.unregistered")
        let region = UIPlacementRegion(id: regionID, defaultOrder: [tasks, future], protectedEntries: [tasks])
        let binding = UIPlacementBinding(group: "chat", hosts: ["ios"])
        let scope = UIPlacementScope(AppleUIPlacementScope.iPhone.rawValue)

        let accepted = UIPlacementBucket(
            scope: scope, regionId: regionID,
            entries: [UIPlacementEntry(id: tasks, binding: binding, visibility: .hidden)]
        )
        let recommendation = UIPlacementRecommendation(digest: "rec-1", baseline: [
            UIPlacementBucket(
                scope: scope, regionId: regionID,
                entries: [
                    UIPlacementEntry(id: tasks, binding: binding, visibility: .more),
                    UIPlacementEntry(id: future, binding: binding, visibility: .more),
                    UIPlacementEntry(id: foreign, binding: binding, visibility: .pinned),
                ]
            )
        ])
        let projection = UIPlacementProjection(
            layout: UIPlacementLayout(baseline: [accepted], overrides: []),
            recommendation: recommendation, scope: .iPhone, region: region
        )
        #expect(projection.visibility(of: tasks) == .pinned,
                "a protected entry cannot be hidden by an accepted or recommended visibility")
        #expect(projection.visibility(of: future) == nil,
                "a newly recommended optional entry stays hidden until the accepted layout adopts it")
        #expect(projection.visibility(of: foreign) == nil,
                "an unregistered wire ID cannot create a native control")
        #expect(projection.entries.map(\.id) == [tasks])

        let unknownVisibility = UIPlacementBucket(
            scope: scope, regionId: regionID,
            entries: [UIPlacementEntry(id: future, binding: binding, visibility: .unknown("future_visibility"))]
        )
        let dropped = UIPlacementProjection(
            layout: UIPlacementLayout(baseline: [unknownVisibility], overrides: []),
            recommendation: recommendation, scope: .iPhone, region: region
        )
        #expect(dropped.entries.isEmpty, "an unknown visibility never becomes a rendered entry")

        let omittedVisibility = UIPlacementBucket(
            scope: scope, regionId: regionID,
            entries: [UIPlacementEntry(id: future, binding: binding)]
        )
        let omitted = UIPlacementProjection(
            layout: UIPlacementLayout(baseline: [omittedVisibility], overrides: []),
            recommendation: recommendation, scope: .iPhone, region: region
        )
        #expect(omitted.entries.isEmpty, "an optional entry with no accepted visibility is default-hidden")
    }

    // MARK: - R4: Main-thread work is bounded

    @Test func memoizedDerivedTextWorkIsBounded() {
        let memo = TextMemo<Int>(limit: 2)
        var computations = 0
        func value(_ text: String) -> Int {
            memo(text) { input in
                computations += 1
                return input.count
            }
        }
        #expect(value("alpha") == 5 && value("alpha") == 5)
        #expect(computations == 1, "unchanged message text is never parsed again on redraw")
        #expect(value("beta") == 4 && value("gamma") == 5)
        #expect(computations == 3)
        #expect(value("beta") == 4, "the cache resets at its bound instead of growing with chat history")
        #expect(computations == 4)
    }

    @Test func streamingMarkdownPassFitsMainThreadFrameBudget() {
        // docs/apple/performance.md "Budgets": one main-thread work item during scrolling or typing is at most 16 ms
        // (one frame at 60 Hz), and any single main-thread block stays under 100 ms. PerfTestCase enforces the
        // frame probe's zero main_thread_blocks budget in the UI lane; this unit check holds the same thresholds for
        // the pure streaming chunk and tilde pass that a row redraws on the main actor.
        let paragraph = "The change touched ~14~16 ms latency and 3~5 files.\n\n| key | value |\n| --- | --- |\n| a | 1 |\n"
        let paragraphs = 120
        let reply = String(repeating: paragraph + "\n", count: paragraphs)
        let tokens = reply.filter { !$0.isWhitespace }
        var first: (done: [String], tail: String)?
        var samples: [Duration] = []
        for _ in 0..<9 {
            let started = ContinuousClock.now
            let (done, tail) = StreamChunks.split(reply)
            let escaped = done.map(SingleTildeEscape.apply) + [SingleTildeEscape.apply(tail)]
            samples.append(ContinuousClock.now - started)

            #expect(done.count > 0, "the reply splits into finished chunks")
            #expect(done.count <= paragraphs * 2 + 1, "the chunk count stays linear in the number of paragraphs")
            #expect(escaped.count == done.count + 1)
            #expect(done.reduce(0) { $0 + $1.count } + tail.count <= reply.count,
                    "one pass emits at most the input size")
            #expect((done + [tail]).joined().filter { !$0.isWhitespace } == tokens,
                    "every non-whitespace character of the reply survives the split")
            #expect(escaped.contains { $0.contains("\\~14\\~16") },
                    "numeric tilde ranges are escaped in every pass")
            if let first {
                #expect(done == first.done && tail == first.tail, "the pass is deterministic")
            } else {
                first = (done, tail)
            }
        }
        let sorted = samples.sorted()
        let median = sorted[sorted.count / 2]
        let worst = sorted[sorted.count - 1]
        #expect(median < .milliseconds(16),
                "one main-thread streaming pass fits a 60 Hz frame (median \(median))")
        #expect(worst < .milliseconds(100),
                "no single main-thread work block reaches the 100 ms hang threshold (max \(worst))")
    }
}
