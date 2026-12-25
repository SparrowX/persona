import Foundation
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Stopped Agent auto-resume from the chat composer (#40706, parity with Web #40815):
/// - Eligible stopped Agents (online trusted computer, non-archived, writable, `terminalResume == .available`,
///   no executable takeover control) keep the standard composer and transparently resume via `POST /api/v1/sessions`
///   before delivering the message through the normal send pipeline.
/// - Non-resumable cases (offline computer, no terminal engine, archived, read-only, Codex/Claude takeover)
///   degrade safely and never trigger background resume.
/// - Failed resumes show a clear error, preserve drafts, allow direct retry, and deduplicate concurrent calls.
@MainActor @Suite(.serialized)
struct StoppedAgentAutoResumeTests {
    private let key = SessionKey(machineID: "m", sessionID: "s1")
    private let stoppedCaps = #","capabilities":{"read":true,"terminal":true},"read_only_reason":"stopped""#
    private let liveCaps = #","capabilities":{"read":true,"send":true,"terminal":true}"#

    private func decode<T: Decodable>(_ type: T.Type, _ json: String) throws -> T {
        try JSON.decoder.decode(type, from: Data(json.utf8))
    }

    private func session(
        id: String = "s1",
        status: String = "offline",
        state: String = "offline",
        agent: String = "claude",
        surface: String = "cli",
        extra: String = ""
    ) throws -> Session {
        let json = """
        {"machine_id":"m","session_id":"\(id)","title":"Tidy the notes","cwd":"/tmp/p","launcher":"\(agent)",\
        "status":"\(status)","state":"\(state)","agent":"\(agent)","agent_surface":"\(surface)"\(extra)}
        """
        return try decode(Session.self, json)
    }

    private func machine(
        online: Bool = true,
        engineHosts: String? = #"["herdr"]"#,
        trust: String? = nil,
        manager: String? = nil
    ) throws -> Machine {
        var extra = ""
        if let engineHosts { extra += #","engine_hosts":"# + engineHosts }
        if let trust { extra += #","trust":"\#(trust)""# }
        if let manager { extra += #","manager":"\#(manager)""# }
        let json = #"{"id":"m","name":"Mac mini","kind":"ssh","online":\#(online)\#(extra)}"#
        return try decode(Machine.self, json)
    }

    private func connectedApp(
        hub: FakeHub,
        machines: [Machine],
        sessions: [Session]
    ) throws -> (AppModel, SyncSocket) {
        let transport = try #require(hub.client.transport)
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "stopped-auto-resume-" + UUID().uuidString))
        model.forgetRestoredForTests()
        let socket = SyncSocket()
        model.linkHooksForTests = (transport: transport, socket: { socket })
        model.connectOnly(.demo)
        let machinesPayload = try JSON.encoder.encode(machines)
        let machinesJSON = String(decoding: machinesPayload, as: UTF8.self)
        socket.deliver?(Data(#"{"type":"machines","machines":\#(machinesJSON)}"#.utf8))
        model.applySessions([MachineRef(group: "", id: "m"): sessions])
        return (model, socket)
    }

    private func eventually(timeout: Duration = .seconds(2), _ condition: () -> Bool) async -> Bool {
        let deadline = ContinuousClock.now + timeout
        while ContinuousClock.now < deadline {
            if condition() { return true }
            try? await Task.sleep(for: .milliseconds(10))
        }
        return condition()
    }

    // MARK: - Domain eligibility matrix

    @Test func eligibleStoppedAgentsAllowAutoResumeOnSend() throws {
        let onlineHerdr = try machine(online: true, engineHosts: #"["herdr"]"#)
        let legacyHubOnline = try machine(online: true, engineHosts: nil)

        let stoppedClaude = try session(extra: stoppedCaps)
        let interruptedClaude = try session(status: "interrupted", extra: stoppedCaps)
        let stoppedCodex = try session(agent: "codex", extra: #","source_kind":"codex_history""# + stoppedCaps)

        #expect(stoppedClaude.canAutoResumeOnSend(on: onlineHerdr))
        #expect(interruptedClaude.canAutoResumeOnSend(on: onlineHerdr))
        #expect(stoppedCodex.canAutoResumeOnSend(on: onlineHerdr))
        #expect(stoppedClaude.canAutoResumeOnSend(on: legacyHubOnline))
    }

    @Test func ineligibleAndDegradedSessionsNeverAllowAutoResumeOnSend() throws {
        let onlineHerdr = try machine(online: true, engineHosts: #"["herdr"]"#)
        let offlineHerdr = try machine(online: false, engineHosts: #"["herdr"]"#)
        let pendingTrust = try machine(online: true, engineHosts: #"["herdr"]"#, trust: "pending")
        let noEngine = try machine(online: true, engineHosts: "[]")

        let stoppedClaude = try session(extra: stoppedCaps)
        #expect(!stoppedClaude.canAutoResumeOnSend(on: offlineHerdr), "offline machine must degrade safely")
        #expect(!stoppedClaude.canAutoResumeOnSend(on: nil), "missing machine must not assume online")
        #expect(!stoppedClaude.canAutoResumeOnSend(on: pendingTrust), "untrusted machine must degrade safely")
        #expect(!stoppedClaude.canAutoResumeOnSend(on: noEngine), "no terminal engine must degrade safely")
        #expect(!stoppedClaude.canAutoResumeOnSend(on: onlineHerdr, managerOffline: true), "offline manager must degrade safely")
        #expect(!stoppedClaude.canAutoResumeOnSend(on: onlineHerdr, readOnly: true), "read-only context must degrade safely")

        let archived = try session(extra: stoppedCaps + #","archived":true"#)
        let deleted = try session(extra: stoppedCaps + #","deleted":true"#)
        let guest = try session(extra: stoppedCaps + #","guest":true"#)
        let subagent = try session(extra: stoppedCaps + #","is_subagent":true"#)
        let assistant = try session(extra: stoppedCaps + #","assistant":true"#)
        let starting = try session(extra: stoppedCaps + #","starting":true"#)
        let desktop = try session(surface: "desktop", extra: stoppedCaps)
        let live = try session(status: "idle", state: "idle", extra: liveCaps)
        let legacyUnmarked = try session(extra: "")
        let codexAppThread = try session(agent: "codex", extra: #","source_kind":"codex_history","capabilities":{"read":true}"#)
        let codexTakeover = try session(
            agent: "codex",
            extra: #","source_kind":"codex_history","capabilities":{"read":true,"terminal":true,"takeover":{"running":false,"can_resume":true}}"#
        )
        let claudeTakeover = try session(
            agent: "claude",
            extra: #","capabilities":{"read":true,"terminal":true,"claude_takeover":{"running":false,"can_resume":true}}"#
        )

        #expect(!archived.canAutoResumeOnSend(on: onlineHerdr), "archived Agent must keep archived notice")
        #expect(!deleted.canAutoResumeOnSend(on: onlineHerdr))
        #expect(!guest.canAutoResumeOnSend(on: onlineHerdr))
        #expect(!subagent.canAutoResumeOnSend(on: onlineHerdr))
        #expect(!assistant.canAutoResumeOnSend(on: onlineHerdr))
        #expect(!starting.canAutoResumeOnSend(on: onlineHerdr))
        #expect(!desktop.canAutoResumeOnSend(on: onlineHerdr))
        #expect(!live.canAutoResumeOnSend(on: onlineHerdr), "already writable sessions send directly")
        #expect(!legacyUnmarked.canAutoResumeOnSend(on: onlineHerdr))
        #expect(!codexAppThread.canAutoResumeOnSend(on: onlineHerdr))
        #expect(!codexTakeover.canAutoResumeOnSend(on: onlineHerdr), "Codex takeover keeps CodexTakeoverControl")
        #expect(!claudeTakeover.canAutoResumeOnSend(on: onlineHerdr), "Claude takeover keeps takeover control")
    }

    @Test func resumeStartRequestPreservesSessionOptions() throws {
        let stopped = try session(
            agent: "claude",
            extra: stoppedCaps + #","permission_mode":"plan","effort":"high","pending_effort":"max","pending_model":{"model":"opus"}"#
        )
        let req = AppModel.stoppedResumeStartRequest(for: stopped)
        #expect(req.machineID == "m")
        #expect(req.cwd == "/tmp/p")
        #expect(req.launcher == "claude")
        #expect(req.prompt == nil)
        #expect(req.resumeSessionID == "s1")
        #expect(req.permissionMode == "plan")
        #expect(req.effort == "max")
        #expect(req.model == "opus")

        let bypass = try session(extra: stoppedCaps + #","bypass_pending":true"#)
        #expect(AppModel.stoppedResumeStartRequest(for: bypass).permissionMode == "bypassPermissions")
    }

    @Test func pendingPermissionModeDecodesEncodesAndMergesSafely() throws {
        let downgraded = try session(
            extra: stoppedCaps + #","permission_mode":"bypassPermissions","pending_permission_mode":"default""#
        )
        #expect(downgraded.permissionMode == "bypassPermissions")
        #expect(downgraded.pendingPermissionMode == "default")

        let trimmed = try session(extra: stoppedCaps + #","pending_permission_mode":"  plan  ""#)
        #expect(trimmed.pendingPermissionMode == "plan")

        let empty = try session(extra: stoppedCaps + #","pending_permission_mode":"""#)
        let blank = try session(extra: stoppedCaps + #","pending_permission_mode":"   \n\t ""#)
        let malformed = try session(extra: stoppedCaps + #","pending_permission_mode":123"#)
        #expect(empty.pendingPermissionMode == nil)
        #expect(blank.pendingPermissionMode == nil)
        #expect(malformed.pendingPermissionMode == nil)

        // Round-trip encoding preserves `pending_permission_mode` when set and omits it when nil.
        let encodedDowngraded = try JSON.encoder.encode(downgraded)
        let downgradedObject = try #require(try JSONSerialization.jsonObject(with: encodedDowngraded) as? [String: Any])
        #expect(downgradedObject["pending_permission_mode"] as? String == "default")
        let decodedBack = try JSON.decoder.decode(Session.self, from: encodedDowngraded)
        #expect(decodedBack.pendingPermissionMode == "default")

        let encodedEmpty = try JSON.encoder.encode(empty)
        let emptyObject = try #require(try JSONSerialization.jsonObject(with: encodedEmpty) as? [String: Any])
        #expect(emptyObject["pending_permission_mode"] == nil)

        // Summary merges keep fresh pending_permission_mode, clear it when omitted, and let fresh permission_mode win.
        let summaryKeepingPending = try session(
            extra: #","waiting":true,"permission_mode":"bypassPermissions","pending_permission_mode":"default""#
        ).preservingDetails(from: downgraded)
        #expect(summaryKeepingPending.permissionMode == "bypassPermissions")
        #expect(summaryKeepingPending.pendingPermissionMode == "default")

        let summaryClearedPending = try session(
            extra: #","waiting":true,"permission_mode":"default""#
        ).preservingDetails(from: downgraded)
        #expect(summaryClearedPending.permissionMode == "default")
        #expect(summaryClearedPending.pendingPermissionMode == nil)

        let legacySummaryOmittingPermission = try session(
            extra: #","waiting":true"#
        ).preservingDetails(from: downgraded)
        #expect(legacySummaryOmittingPermission.permissionMode == "bypassPermissions")
        #expect(legacySummaryOmittingPermission.pendingPermissionMode == nil)
    }

    @Test func resumeStartRequestPrefersQueuedPermissionDowngradeAndQueuedEffort() throws {
        // Queued downgrade from bypassPermissions -> default must win over the previous bypass mode.
        let downgraded = try session(
            agent: "claude",
            extra: stoppedCaps + #","permission_mode":"bypassPermissions","pending_permission_mode":"default""#
        )
        let downgradedReq = AppModel.stoppedResumeStartRequest(for: downgraded)
        #expect(downgradedReq.permissionMode == "default")

        // Blank pending_permission_mode falls back to session.permission_mode; blank permission_mode omits the field.
        let blankPendingMode = try session(
            agent: "claude",
            extra: stoppedCaps + #","permission_mode":"plan","pending_permission_mode":"   ""#
        )
        #expect(AppModel.stoppedResumeStartRequest(for: blankPendingMode).permissionMode == "plan")
        let blankBothModes = try session(
            agent: "claude",
            extra: stoppedCaps + #","permission_mode":"   ","pending_permission_mode":"""#
        )
        #expect(AppModel.stoppedResumeStartRequest(for: blankBothModes).permissionMode == nil)

        // Effort precedence: pending_effort > pending_model.effort > pending_switch.effort > effort.
        let allPendingEfforts = try session(
            agent: "claude",
            extra: stoppedCaps + #","effort":"high","pending_effort":"max","pending_model":{"model":"opus","effort":"low"},"pending_switch":{"launcher":"work","model":"sonnet","effort":"medium","at":"2026-11-12T10:00:00Z"}"#
        )
        let allReq = AppModel.stoppedResumeStartRequest(for: allPendingEfforts)
        #expect(allReq.effort == "max")
        #expect(allReq.model == "opus")
        #expect(allReq.launcher == "claude")

        // Blank pending_effort falls through to pending_model.effort before session.effort.
        let modelEffort = try session(
            agent: "claude",
            extra: stoppedCaps + #","effort":"high","pending_effort":"  ","pending_model":{"model":"opus","effort":"low"},"pending_switch":{"launcher":"work","model":"sonnet","effort":"medium","at":"2026-11-12T10:00:00Z"}"#
        )
        let modelReq = AppModel.stoppedResumeStartRequest(for: modelEffort)
        #expect(modelReq.model == "opus")
        #expect(modelReq.effort == "low")

        // Blank pending_model.effort falls through to pending_switch.effort before session.effort.
        let switchEffort = try session(
            agent: "claude",
            extra: stoppedCaps + #","effort":"high","pending_model":{"model":"opus","effort":"   "},"pending_switch":{"launcher":"work","model":"sonnet","effort":"medium","at":"2026-11-12T10:00:00Z"}"#
        )
        let switchReq = AppModel.stoppedResumeStartRequest(for: switchEffort)
        #expect(switchReq.model == "opus")
        #expect(switchReq.effort == "medium")
        #expect(switchReq.launcher == "claude")

        // Blank pending_switch.effort and blank model fall back to session.effort and nil model.
        let fallbackEffort = try session(
            agent: "claude",
            extra: stoppedCaps + #","effort":"high","pending_switch":{"launcher":"work","model":"  ","effort":"  ","at":"2026-11-12T10:00:00Z"}"#
        )
        let fallbackReq = AppModel.stoppedResumeStartRequest(for: fallbackEffort)
        #expect(fallbackReq.model == nil)
        #expect(fallbackReq.effort == "high")
    }

    @Test func sendOnStoppedAgentSendsQueuedPermissionDowngradeAndEffortOnWire() async throws {
        let hub = FakeHub()
        let liveJSON = #"{"session":{"machine_id":"m","session_id":"s1","title":"Tidy the notes","cwd":"/tmp/p","launcher":"claude","status":"idle","state":"idle","agent":"claude","permission_mode":"default","effort":"low","capabilities":{"read":true,"send":true,"terminal":true}}}"#
        hub.on("POST", "/api/v1/sessions", json: liveJSON)
        hub.on("POST", "/api/v1/sessions/m/s1/messages", json: "{}")

        let downgraded = try session(
            agent: "claude",
            extra: stoppedCaps + #","permission_mode":"bypassPermissions","pending_permission_mode":"default","effort":"high","pending_model":{"model":"opus","effort":"low"}"#
        )
        let (model, _) = try connectedApp(hub: hub, machines: [try machine()], sessions: [downgraded])

        let result = await model.sendWithAutoResumeIfNeeded(key, text: "Apply queued downgrade", isOwnerComposer: true)
        #expect(result == .sent(key))

        let startBody = try #require(hub.sent("POST", "/api/v1/sessions").first?.body)
        let startFields = try #require(try JSONSerialization.jsonObject(with: startBody) as? [String: Any])
        #expect(startFields["permission_mode"] as? String == "default")
        #expect(startFields["effort"] as? String == "low")
        #expect(startFields["model"] as? String == "opus")
        #expect(startFields["model_aliases"] == nil)
    }

    // MARK: - Auto-resume + send delivery pipeline

    @Test func sendOnStoppedAgentResumesRefreshesSessionAndDeliversMessage() async throws {
        let hub = FakeHub()
        let liveJSON = #"{"session":{"machine_id":"m","session_id":"s1","title":"Tidy the notes","cwd":"/tmp/p","launcher":"claude","status":"idle","state":"idle","agent":"claude","capabilities":{"read":true,"send":true,"terminal":true}}}"#
        hub.on("POST", "/api/v1/sessions", json: liveJSON)
        hub.on("POST", "/api/v1/sessions/m/s1/messages", json: "{}")

        let stopped = try session(extra: stoppedCaps)
        let (model, _) = try connectedApp(hub: hub, machines: [try machine()], sessions: [stopped])
        model.setDraft("Continue with the release notes", for: key)

        #expect(model.canAutoResumeStoppedAgent(key))
        let result = await model.sendWithAutoResumeIfNeeded(key, text: "Continue with the release notes", isOwnerComposer: true)
        #expect(result == .sent(key))

        // Session state was refreshed in place so it is now writable and no longer stopped.
        let updated = try #require(model.latest(key))
        #expect(updated.canSend && !updated.isStopped)
        #expect(!model.isResumingStoppedAgent(key))
        #expect(model.stoppedAgentResumeError(key) == nil)

        // Exactly one resume call happened first with resume_session_id and no prompt.
        let starts = hub.sent("POST", "/api/v1/sessions")
        try #require(starts.count == 1)
        let startBody = try #require(starts[0].body)
        let startFields = try #require(try JSONSerialization.jsonObject(with: startBody) as? [String: Any])
        #expect(startFields["machine_id"] as? String == "m")
        #expect(startFields["resume_session_id"] as? String == "s1")
        #expect(startFields["prompt"] == nil)

        // The message was then delivered automatically via /messages with a valid client_msg_id.
        let delivered = await eventually { hub.sent("POST", "/api/v1/sessions/m/s1/messages").count == 1 }
        #expect(delivered)
        let sendReq = try #require(hub.sent("POST", "/api/v1/sessions/m/s1/messages").first)
        let sendBody = try #require(sendReq.body)
        let sendFields = try #require(try JSONSerialization.jsonObject(with: sendBody) as? [String: Any])
        #expect(sendFields["text"] as? String == "Continue with the release notes")
        #expect((sendFields["client_msg_id"] as? String)?.isEmpty == false)

        // Subsequent send goes directly to /messages without calling /sessions again.
        let second = await model.sendWithAutoResumeIfNeeded(key, text: "Second message", isOwnerComposer: true)
        #expect(second == .sent(key))
        let secondDelivered = await eventually { hub.sent("POST", "/api/v1/sessions/m/s1/messages").count == 2 }
        #expect(secondDelivered)
        #expect(hub.sent("POST", "/api/v1/sessions").count == 1)
    }

    @Test func resumeReturningTransitionalRowRefreshesDetailBeforeDelivering() async throws {
        let hub = FakeHub()
        // Resume returns a transitional snapshot that has not flipped capabilities.send yet.
        let transitionalJSON = #"{"session":{"machine_id":"m","session_id":"s1","title":"Tidy the notes","cwd":"/tmp/p","launcher":"claude","status":"offline","state":"offline","agent":"claude","capabilities":{"read":true,"terminal":true}}}"#
        let detailPageJSON = #"{"sessions":[{"machine_id":"m","session_id":"s1","title":"Tidy the notes","cwd":"/tmp/p","launcher":"claude","status":"idle","state":"idle","agent":"claude","capabilities":{"read":true,"send":true,"terminal":true}}]}"#
        hub.on("POST", "/api/v1/sessions", json: transitionalJSON)
        hub.on("GET", "/api/v1/sessions", json: detailPageJSON)
        hub.on("POST", "/api/v1/sessions/m/s1/messages", json: "{}")

        let (model, _) = try connectedApp(hub: hub, machines: [try machine()], sessions: [try session(extra: stoppedCaps)])
        let result = await model.sendWithAutoResumeIfNeeded(key, text: "Ping", isOwnerComposer: true)
        #expect(result == .sent(key))
        #expect(model.latest(key)?.canSend == true)
        #expect(!hub.sent("GET", "/api/v1/sessions").isEmpty)
        let delivered = await eventually { hub.sent("POST", "/api/v1/sessions/m/s1/messages").count == 1 }
        #expect(delivered)
    }

    @Test func resumeRemainingUnwritableAfterDetailRefreshFailsAndPreservesDraft() async throws {
        let hub = FakeHub()
        let stillStoppedJSON = #"{"session":{"machine_id":"m","session_id":"s1","title":"Tidy the notes","cwd":"/tmp/p","launcher":"claude","status":"offline","state":"offline","agent":"claude","capabilities":{"read":true,"terminal":true}}}"#
        let stillStoppedPageJSON = #"{"sessions":[{"machine_id":"m","session_id":"s1","title":"Tidy the notes","cwd":"/tmp/p","launcher":"claude","status":"offline","state":"offline","agent":"claude","capabilities":{"read":true,"terminal":true}}]}"#
        hub.on("POST", "/api/v1/sessions", json: stillStoppedJSON)
        hub.on("GET", "/api/v1/sessions", json: stillStoppedPageJSON)
        hub.on("POST", "/api/v1/sessions/m/s1/messages", json: "{}")

        let (model, _) = try connectedApp(hub: hub, machines: [try machine()], sessions: [try session(extra: stoppedCaps)])
        let draft = "Still keep draft if detail refresh stays unwritable"
        model.setDraft(draft, for: key)

        let result = await model.sendWithAutoResumeIfNeeded(key, text: draft, isOwnerComposer: true)
        guard case .failed(let reason) = result else {
            Issue.record("expected .failed when resumed row stays unwritable, got \(result)")
            return
        }
        #expect(!reason.isEmpty)
        #expect(model.stoppedAgentResumeError(key) == reason)
        #expect(model.draftState(key).text == draft)
        #expect(hub.sent("POST", "/api/v1/sessions/m/s1/messages").isEmpty)
    }

    @Test func resumeReturningNewSessionIDRoutesDeliveryToTheNewSession() async throws {
        let hub = FakeHub()
        let adoptedKey = SessionKey(machineID: "m", sessionID: "s2")
        let resumedJSON = #"{"session":{"machine_id":"m","session_id":"s2","title":"Tidy the notes","cwd":"/tmp/p","launcher":"codex","status":"idle","state":"idle","agent":"codex","capabilities":{"read":true,"send":true,"terminal":true}}}"#
        hub.on("POST", "/api/v1/sessions", json: resumedJSON)
        hub.on("POST", "/api/v1/sessions/m/s2/messages", json: "{}")

        let stoppedCodex = try session(agent: "codex", extra: #","source_kind":"codex_history""# + stoppedCaps)
        let (model, _) = try connectedApp(hub: hub, machines: [try machine()], sessions: [stoppedCodex])

        let result = await model.sendWithAutoResumeIfNeeded(key, text: "Resume codex", isOwnerComposer: true)
        #expect(result == .sent(adoptedKey))
        #expect(model.latest(adoptedKey)?.canSend == true)
        let delivered = await eventually { hub.sent("POST", "/api/v1/sessions/m/s2/messages").count == 1 }
        #expect(delivered)
        #expect(hub.sent("POST", "/api/v1/sessions/m/s1/messages").isEmpty)
    }

    // MARK: - Failure handling, draft preservation, and direct retry

    @Test func failedResumeSurfacesErrorPreservesDraftAndSupportsDirectRetry() async throws {
        let hub = FakeHub()
        var attempts = 0
        hub.on("POST", "/api/v1/sessions") { _ in
            attempts += 1
            if attempts == 1 {
                throw APIError(status: 502, message: "herdr daemon did not respond")
            }
            return Data(#"{"session":{"machine_id":"m","session_id":"s1","title":"Tidy the notes","cwd":"/tmp/p","launcher":"claude","status":"idle","state":"idle","agent":"claude","capabilities":{"read":true,"send":true,"terminal":true}}}"#.utf8)
        }
        hub.on("POST", "/api/v1/sessions/m/s1/messages", json: "{}")

        let (model, _) = try connectedApp(hub: hub, machines: [try machine()], sessions: [try session(extra: stoppedCaps)])
        let draft = "Keep this draft intact if resume fails"
        model.setDraft(draft, for: key)

        // First attempt fails: clear error is shown, draft stays untouched, no /messages sent.
        let first = await model.sendWithAutoResumeIfNeeded(key, text: draft, isOwnerComposer: true)
        guard case .failed(let message) = first else {
            Issue.record("expected .failed on first attempt, got \(first)")
            return
        }
        #expect(message.contains("herdr daemon did not respond"))
        #expect(model.stoppedAgentResumeError(key) == message)
        #expect(model.toast?.style == .error)
        #expect(model.toast?.message == message)
        #expect(model.draftState(key).text == draft, "draft must stay preserved after failed resume")
        #expect(!model.isResumingStoppedAgent(key))
        #expect(hub.sent("POST", "/api/v1/sessions/m/s1/messages").isEmpty)

        // Direct retry succeeds: error clears, session updates, message delivers.
        let retry = await model.sendWithAutoResumeIfNeeded(key, text: draft, isOwnerComposer: true)
        #expect(retry == .sent(key))
        #expect(model.stoppedAgentResumeError(key) == nil)
        #expect(model.latest(key)?.canSend == true)
        let delivered = await eventually { hub.sent("POST", "/api/v1/sessions/m/s1/messages").count == 1 }
        #expect(delivered)
        #expect(hub.sent("POST", "/api/v1/sessions").count == 2)
    }

    // MARK: - Concurrency deduplication

    @Test func concurrentSendWhileResumingDoesNotTriggerDuplicateResume() async throws {
        let hub = FakeHub()
        var resumeContinuation: CheckedContinuation<Data, Error>?
        var startReached = false
        hub.onAsync("POST", "/api/v1/sessions") { _ in
            startReached = true
            return try await withCheckedThrowingContinuation { continuation in
                resumeContinuation = continuation
            }
        }
        hub.on("POST", "/api/v1/sessions/m/s1/messages", json: "{}")

        let (model, _) = try connectedApp(hub: hub, machines: [try machine()], sessions: [try session(extra: stoppedCaps)])
        model.setDraft("Single resume only", for: key)

        let firstTask = Task {
            await model.sendWithAutoResumeIfNeeded(key, text: "Single resume only", isOwnerComposer: true)
        }
        let entered = await eventually { startReached }
        #expect(entered)
        #expect(model.isResumingStoppedAgent(key))
        #expect(!model.allowSendOrAutoResume(key, forMessage: true))

        // Second concurrent call must short-circuit without hitting POST /api/v1/sessions or clobbering state.
        let second = await model.sendWithAutoResumeIfNeeded(key, text: "Single resume only", isOwnerComposer: true)
        #expect(second == .resumeInFlight)
        #expect(hub.sent("POST", "/api/v1/sessions").count == 1)
        #expect(model.toast == nil, "in-flight dedupe should not show an error toast")
        #expect(model.draftState(key).text == "Single resume only")

        // Complete the single in-flight resume and confirm exactly one message delivery follows.
        let liveJSON = #"{"session":{"machine_id":"m","session_id":"s1","title":"Tidy the notes","cwd":"/tmp/p","launcher":"claude","status":"idle","state":"idle","agent":"claude","capabilities":{"read":true,"send":true,"terminal":true}}}"#
        resumeContinuation?.resume(returning: Data(liveJSON.utf8))

        let first = await firstTask.value
        #expect(first == .sent(key))
        #expect(!model.isResumingStoppedAgent(key))
        #expect(hub.sent("POST", "/api/v1/sessions").count == 1)
        let delivered = await eventually { hub.sent("POST", "/api/v1/sessions/m/s1/messages").count == 1 }
        #expect(delivered)
    }

    // MARK: - Safe degradation boundaries

    @Test func nonResumableScenariosRefuseWithoutCallingResumeOrSend() async throws {
        let cases: [(String, Machine, Session)] = [
            ("offline computer", try machine(online: false), try session(extra: stoppedCaps)),
            ("no terminal engine", try machine(online: true, engineHosts: "[]"), try session(extra: stoppedCaps)),
            ("archived stopped agent", try machine(online: true), try session(extra: stoppedCaps + #","archived":true"#)),
            ("codex takeover required", try machine(online: true), try session(
                agent: "codex",
                extra: #","source_kind":"codex_history","capabilities":{"read":true,"terminal":true,"takeover":{"running":false,"can_resume":true}}"#
            )),
        ]
        for (label, computer, row) in cases {
            let hub = FakeHub()
            hub.on("POST", "/api/v1/sessions", json: "{}")
            hub.on("POST", "/api/v1/sessions/m/s1/messages", json: "{}")
            let (model, _) = try connectedApp(hub: hub, machines: [computer], sessions: [row])
            model.setDraft("Keep me", for: key)

            #expect(!model.canAutoResumeStoppedAgent(key), "\(label) must not allow auto-resume")
            let outcome = await model.sendWithAutoResumeIfNeeded(key, text: "Keep me", isOwnerComposer: true)
            guard case .failed(let reason) = outcome else {
                Issue.record("\(label): expected .failed, got \(outcome)")
                continue
            }
            #expect(!reason.isEmpty, "\(label) must explain why sending was refused")
            #expect(model.draftState(key).text == "Keep me", "\(label) must keep the draft")
            #expect(hub.sent("POST", "/api/v1/sessions").isEmpty, "\(label) must not call /sessions")
            #expect(hub.sent("POST", "/api/v1/sessions/m/s1/messages").isEmpty, "\(label) must not call /messages")
        }
    }

    // MARK: - Concurrent edits and recoverable drafts while resume is in flight

    @Test func draftRecoveryPreservesOriginalAndReplacementDraftsWithoutLoss() {
        #expect(StoppedAgentDraftRecovery.restoring(unsent: "Original", into: "") == "Original")
        #expect(StoppedAgentDraftRecovery.restoring(unsent: "Original", into: "   \n\t ") == "Original")
        #expect(StoppedAgentDraftRecovery.restoring(unsent: "Original", into: "Replacement") == "Original\nReplacement")
        #expect(StoppedAgentDraftRecovery.restoring(unsent: "Original", into: "Original") == "Original")
        #expect(StoppedAgentDraftRecovery.restoring(unsent: "", into: "Replacement") == "Replacement")
        #expect(StoppedAgentDraftRecovery.restoring(unsent: "   ", into: "Replacement") == "Replacement")
    }

    @Test func promptBarResumeSuccessConsumesOnlySentSnapshotAndPreservesInFlightAdditions() async throws {
        let hub = FakeHub()
        var resumeContinuation: CheckedContinuation<Data, Error>?
        var startReached = false
        hub.onAsync("POST", "/api/v1/sessions") { _ in
            startReached = true
            return try await withCheckedThrowingContinuation { continuation in
                resumeContinuation = continuation
            }
        }
        hub.on("POST", "/api/v1/sessions/m/s1/messages", json: "{}")

        let (model, _) = try connectedApp(hub: hub, machines: [try machine()], sessions: [try session(extra: stoppedCaps)])
        let held = model.composerAttachments(key)

        // Seed initial composer state before tapping Send in PromptComposer.
        let originalText = "Original message"
        let photoA = UIImage()
        let photoToEdit = UIImage()
        let samePayload = ImagePayload(mime: "image/jpeg", data: "AAAA")
        held.images = [(photoA, samePayload), (photoToEdit, ImagePayload(mime: "image/jpeg", data: "BBBB"))]
        let videoA = AttachedFile(kind: "video", path: "/tmp/a.mp4", name: "a.mp4", size: 120, duration: 3)
        let fileA = AttachedFile(kind: "file", path: "/tmp/a.txt", name: "a.txt", size: 42, duration: nil)
        held.videos.restore([videoA])
        held.files.restore([fileA])
        let quoteA = ContextRef(kind: "context", title: "Doc A", url: "https://example.com/a", text: "Excerpt A")
        let commentA = MessageComment(quoted: "line A", note: "note A")
        model.composerContexts[key] = [quoteA]
        model.composerComments[key] = [commentA]
        model.setDraft(originalText, for: key)

        // PromptBar clears the text field synchronously on Send, then sendText captures the exact snapshot before awaiting.
        model.setDraft("", for: key)
        let snapshot = model.captureComposerSendSnapshot(for: key, rawText: originalText, draftClearedBeforeSend: true)

        let sendTask = Task {
            let outcome = await model.sendWithAutoResumeIfNeeded(
                key,
                text: originalText,
                images: snapshot.imagePayloads,
                isOwnerComposer: true
            )
            guard case .sent = outcome else { return false }
            model.consumeSentComposerSnapshot(snapshot, for: key)
            return true
        }

        let entered = await eventually { startReached }
        #expect(entered)

        // While resume is in flight, the user types a new draft, edits one photo, and attaches a second photo, video,
        // ready file, quote, and comment.
        model.setDraft("Replacement draft while waiting", for: key)
        let editedPhoto = UIImage()
        held.images[1] = (editedPhoto, ImagePayload(mime: "image/jpeg", data: "BBBB-EDITED"))
        let photoB = UIImage()
        held.images.append((photoB, samePayload))
        let videoB = AttachedFile(kind: "video", path: "/tmp/b.mp4", name: "b.mp4", size: 240, duration: 5)
        let fileB = AttachedFile(kind: "file", path: "/tmp/b.txt", name: "b.txt", size: 84, duration: nil)
        held.videos.restore([videoB])
        held.files.restore([fileB])
        let quoteB = ContextRef(kind: "context", title: "Doc B", url: "https://example.com/b", text: "Excerpt B")
        let commentB = MessageComment(quoted: "line B", note: "note B")
        model.composerContexts[key, default: []].append(quoteB)
        model.composerComments[key, default: []].append(commentB)

        let liveJSON = #"{"session":{"machine_id":"m","session_id":"s1","title":"Tidy the notes","cwd":"/tmp/p","launcher":"claude","status":"idle","state":"idle","agent":"claude","capabilities":{"read":true,"send":true,"terminal":true}}}"#
        resumeContinuation?.resume(returning: Data(liveJSON.utf8))

        let accepted = await sendTask.value
        #expect(accepted)

        // Only snapshot-consumed items were removed; every concurrent edit and addition stays intact.
        #expect(model.draftState(key).text == "Replacement draft while waiting")
        #expect(held.images.count == 2)
        #expect(held.images.contains { $0.0 === editedPhoto })
        #expect(held.images.contains { $0.0 === photoB })
        #expect(!held.images.contains { $0.0 === photoA })
        #expect(held.videos.ready == [videoB])
        #expect(held.files.ready == [fileB])
        #expect(model.composerContexts[key]?.map(\.id) == [quoteB.id])
        #expect(model.composerComments[key]?.map(\.id) == [commentB.id])
    }

    @Test func promptBarResumeFailureRecoversOriginalDraftAlongsideReplacementDraftAndAttachments() async throws {
        let hub = FakeHub()
        var resumeContinuation: CheckedContinuation<Data, Error>?
        var startReached = false
        hub.onAsync("POST", "/api/v1/sessions") { _ in
            startReached = true
            return try await withCheckedThrowingContinuation { continuation in
                resumeContinuation = continuation
            }
        }
        hub.on("POST", "/api/v1/sessions/m/s1/messages", json: "{}")

        let (model, _) = try connectedApp(hub: hub, machines: [try machine()], sessions: [try session(extra: stoppedCaps)])
        let held = model.composerAttachments(key)

        let originalText = "Original unsent message"
        let photoA = UIImage()
        held.images = [(photoA, ImagePayload(mime: "image/jpeg", data: "AAAA"))]
        let videoA = AttachedFile(kind: "video", path: "/tmp/a.mp4", name: "a.mp4", size: 120, duration: 3)
        let fileA = AttachedFile(kind: "file", path: "/tmp/a.txt", name: "a.txt", size: 42, duration: nil)
        held.videos.restore([videoA])
        held.files.restore([fileA])
        let quoteA = ContextRef(kind: "context", title: "Doc A", url: "https://example.com/a", text: "Excerpt A")
        let commentA = MessageComment(quoted: "line A", note: "note A")
        model.composerContexts[key] = [quoteA]
        model.composerComments[key] = [commentA]
        model.setDraft(originalText, for: key)

        // PromptBar clears the text field before the async resume runs.
        model.setDraft("", for: key)
        let snapshot = model.captureComposerSendSnapshot(for: key, rawText: originalText, draftClearedBeforeSend: true)

        let sendTask = Task {
            let outcome = await model.sendWithAutoResumeIfNeeded(
                key,
                text: originalText,
                images: snapshot.imagePayloads,
                isOwnerComposer: true
            )
            if case .sent = outcome {
                model.consumeSentComposerSnapshot(snapshot, for: key)
                return true
            }
            model.restoreUnsentDraft(originalText, for: key)
            return false
        }

        let entered = await eventually { startReached }
        #expect(entered)

        // User starts typing a replacement draft and adds new attachments while waiting.
        model.setDraft("Replacement draft typed mid-resume", for: key)
        let photoB = UIImage()
        held.images.append((photoB, ImagePayload(mime: "image/jpeg", data: "BBBB")))
        let fileB = AttachedFile(kind: "file", path: "/tmp/b.txt", name: "b.txt", size: 84, duration: nil)
        held.files.restore([fileB])
        let quoteB = ContextRef(kind: "context", title: "Doc B", url: "https://example.com/b", text: "Excerpt B")
        let commentB = MessageComment(quoted: "line B", note: "note B")
        model.composerContexts[key, default: []].append(quoteB)
        model.composerComments[key, default: []].append(commentB)

        resumeContinuation?.resume(throwing: APIError(status: 502, message: "resume request failed"))

        let accepted = await sendTask.value
        #expect(!accepted)

        // Original unsent text is restored ahead of the replacement draft, and every attachment stays intact.
        #expect(model.draftState(key).text == "Original unsent message\nReplacement draft typed mid-resume")
        #expect(held.images.count == 2)
        #expect(held.images.contains { $0.0 === photoA })
        #expect(held.images.contains { $0.0 === photoB })
        #expect(held.videos.ready == [videoA])
        #expect(held.files.ready == [fileA, fileB])
        #expect(model.composerContexts[key]?.map(\.id) == [quoteA.id, quoteB.id])
        #expect(model.composerComments[key]?.map(\.id) == [commentA.id, commentB.id])
        #expect(hub.sent("POST", "/api/v1/sessions/m/s1/messages").isEmpty)
    }

    @Test func draftGenerationProtectsConcurrentTextEditsIncludingRetypedIdenticalText() throws {
        let hub = FakeHub()
        let (model, _) = try connectedApp(hub: hub, machines: [try machine()], sessions: [try session(extra: stoppedCaps)])

        // Shell composer (bar did not clear text): untouched draft clears on consume.
        model.setDraft("Keep or clear", for: key)
        let untouched = model.captureComposerSendSnapshot(for: key, rawText: "Keep or clear", draftClearedBeforeSend: false)
        #expect(model.consumeSentComposerSnapshot(untouched, for: key))
        #expect(model.draftState(key).text.isEmpty)

        // Shell composer: text edited to a replacement draft stays intact on consume.
        model.setDraft("First draft", for: key)
        let editedSnapshot = model.captureComposerSendSnapshot(for: key, rawText: "First draft", draftClearedBeforeSend: false)
        model.setDraft("Second draft", for: key)
        #expect(!model.consumeSentComposerSnapshot(editedSnapshot, for: key))
        #expect(model.draftState(key).text == "Second draft")

        // Shell composer: text deleted and re-typed with identical words advances editGeneration and stays intact.
        model.setDraft("Same words", for: key)
        let retypedSnapshot = model.captureComposerSendSnapshot(for: key, rawText: "Same words", draftClearedBeforeSend: false)
        model.setDraft("", for: key)
        model.setDraft("Same words", for: key)
        #expect(!model.consumeSentComposerSnapshot(retypedSnapshot, for: key))
        #expect(model.draftState(key).text == "Same words")

        // PromptComposer (bar cleared text before send): even re-typing the exact same text stays intact on consume.
        model.setDraft("", for: key)
        let clearedSnapshot = model.captureComposerSendSnapshot(for: key, rawText: "Same words", draftClearedBeforeSend: true)
        model.setDraft("Same words", for: key)
        #expect(!model.consumeSentComposerSnapshot(clearedSnapshot, for: key))
        #expect(model.draftState(key).text == "Same words")
    }
}
