import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Stopped Claude Code terminal session permission mode, model, and effort editing (#28681).
@MainActor @Suite(.serialized)
struct StoppedClaudeModesTests {
    private let key = SessionKey(machineID: "m", sessionID: "s1")
    private let stoppedCaps = #","capabilities":{"read":true,"terminal":true},"read_only_reason":"stopped""#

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
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "stopped-claude-modes-" + UUID().uuidString))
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

    private func modeChange(
        to: String = "bypassPermissions",
        from: String? = "default",
        applied: String? = "resume",
        who: String? = "Phone"
    ) -> APIClient.ModeChange {
        APIClient.ModeChange(
            kind: "set",
            from: from,
            to: to,
            applied: applied,
            actorKind: who == nil ? "hub" : "device",
            deviceName: who,
            reason: nil,
            at: Date(timeIntervalSince1970: 1_800_000_000)
        )
    }

    @Test func apiClientSetModesDecodesAppliedAlongsidePendingEffort() async throws {
        let hub = FakeHub()
        let path = "/api/v1/sessions/m/s1/modes"
        hub.on("POST", path, json: #"{"ok":true,"applied":"resume","changed":true}"#)
        let resumed = try await hub.client.setModes(key, permissionMode: "bypassPermissions", effort: "high", model: "claude-opus-4-6")
        #expect(resumed == APIClient.ModesAnswer(pendingEffort: nil, applied: "resume"))

        hub.on("POST", path, json: #"{"ok":true,"applied":"restart","pending_effort":"max"}"#)
        let both = try await hub.client.setModes(key, permissionMode: "bypassPermissions", effort: "max", queueEffort: true)
        #expect(both == APIClient.ModesAnswer(pendingEffort: "max", applied: "restart"))

        // Backward compatibility with older hubs omitting `applied`, blank strings, empty bodies, or odd types.
        for raw in ["{}", #"{"ok":true}"#, #"{"ok":true,"applied":""}"#, #"{"ok":true,"applied":"   "}"#, ""] {
            #expect(APIClient.modesAnswer(Data(raw.utf8)) == APIClient.ModesAnswer(pendingEffort: nil, applied: nil), "\(raw)")
        }
        #expect(APIClient.modesAnswer(Data(#"{"pending_effort":"high","applied":123}"#.utf8))
                == APIClient.ModesAnswer(pendingEffort: "high", applied: nil))
        #expect(APIClient.modesAnswer(Data(#"{"pending_effort":true,"applied":"resume"}"#.utf8))
                == APIClient.ModesAnswer(pendingEffort: nil, applied: "resume"))
    }

    @Test func stoppedClaudeSessionSupportsModeModelAndNextStartCopyWithoutRestartWarnings() throws {
        let stopped = try session(extra: stoppedCaps + #","permission_mode":"default""#)
        let interrupted = try session(status: "interrupted", extra: stoppedCaps + #","permission_mode":"plan""#)

        for row in [stopped, interrupted] {
            #expect(row.stoppedClaudeModes)
            #expect(row.canEditStoppedClaudeModes)
            #expect(row.canEditStoppedClaudeModel)
            #expect(row.sendsModelViaModes)
            #expect(row.canChangeModes)
            #expect(row.switchesModel)
            #expect(!row.takesModelCommand)
            #expect(SessionModes.switchesModel(row))
            #expect(SessionModes.offersModels(row, list: nil))
            #expect(SessionModes.modelBusy(row) == nil)
            #expect(SessionModes.showsInHeader(row))
            #expect(SessionModes.switchable(row))
            #expect(SessionModes.offersPermissionsCommand(row))
            #expect(!SessionModes.bypassRestarts(row))
            #expect(SessionModes.bypassUnavailable(row) == nil)
            #expect(SessionModes.pending(row) == nil)

            let note = try #require(SessionModes.bypassNote(row))
            #expect(note == "下次启动时生效")
            let modes = SessionModes.switchableModes(row)
            #expect(Set(modes.map(\.id)) == ["default", "acceptEdits", "plan", "auto", "bypassPermissions"])
            #expect(modes.allSatisfy { $0.detail == note })
            let commandRows = SessionModes.commandRows(row)
            #expect(commandRows.count == 5)
            #expect(commandRows.allSatisfy { $0.enabled })
            #expect(SessionModes.confirmation(row, to: "bypassPermissions") == .allowEverything)
        }

        // Leaving Full access on a stopped Claude session omits the running-only leave warning.
        let stoppedBypass = try session(extra: stoppedCaps + #","permission_mode":"bypassPermissions""#)
        #expect(SessionModes.confirmation(stoppedBypass, to: "default") == nil)
        #expect(SessionModes.confirmation(stoppedBypass, to: "plan") == nil)
        #expect(SessionModes.confirmation(stoppedBypass, to: "bypassPermissions") == nil)

        // Stale bypassPending on a stopped session does not resurrect running-only restart wording.
        let stalePending = try session(extra: stoppedCaps + #","permission_mode":"default","bypass_pending":true"#)
        #expect(SessionModes.bypassNote(stalePending) == "下次启动时生效")
        #expect(SessionModes.pending(stalePending) == nil)
    }

    @Test func stoppedNonClaudeReadOnlyAndRefusedSessionsKeepProtections() throws {
        let blocked: [(String, Session)] = [
            ("codex_history", try session(agent: "codex", extra: #","source_kind":"codex_history""# + stoppedCaps)),
            ("codex_plain", try session(agent: "codex", extra: stoppedCaps)),
            ("traex", try session(agent: "traex", extra: stoppedCaps)),
            ("agy", try session(agent: "agy", extra: stoppedCaps)),
            ("desktop", try session(surface: "desktop", extra: stoppedCaps)),
            ("runtime", try session(extra: #","source_kind":"runtime""# + stoppedCaps)),
            ("archived", try session(extra: stoppedCaps + #","archived":true"#)),
            ("deleted", try session(extra: stoppedCaps + #","deleted":true"#)),
            ("guest", try session(extra: stoppedCaps + #","guest":true"#)),
            ("subagent", try session(extra: stoppedCaps + #","is_subagent":true"#)),
            ("starting", try session(extra: stoppedCaps + #","starting":true"#)),
            ("unlisted_no_terminal", try session(extra: #","capabilities":{"read":true}"#)),
            ("claude_takeover", try session(extra: #","capabilities":{"read":true,"terminal":true,"claude_takeover":{"running":false,"can_resume":true}}"#)),
            ("modes_and_model_refused", try session(extra: #","capabilities":{"read":true,"terminal":true,"modes":false,"model":false}"#)),
        ]
        for (label, row) in blocked {
            #expect(!row.canChangeModes, "\(label) must not allow mode changes")
            #expect(!row.switchesModel, "\(label) must not allow model changes")
        }

        // Partial capability refusals are honored independently.
        let noModel = try session(extra: #","capabilities":{"read":true,"terminal":true,"model":false}"#)
        #expect(noModel.stoppedClaudeModes)
        #expect(noModel.canEditStoppedClaudeModes)
        #expect(!noModel.canEditStoppedClaudeModel)
        #expect(noModel.canChangeModes)
        #expect(!noModel.switchesModel)

        let noModes = try session(extra: #","capabilities":{"read":true,"terminal":true,"modes":false}"#)
        #expect(noModes.stoppedClaudeModes)
        #expect(!noModes.canEditStoppedClaudeModes)
        #expect(noModes.canEditStoppedClaudeModel)
        #expect(!noModes.canChangeModes)
        #expect(noModes.switchesModel)
        #expect(noModes.sendsModelViaModes)

        // Machine/manager/read-only eligibility matrix.
        let stoppedClaude = try session(extra: stoppedCaps)
        let onlineHerdr = try machine(online: true, engineHosts: #"["herdr"]"#)
        let legacyHubOnline = try machine(online: true, engineHosts: nil)
        let offlineHerdr = try machine(online: false, engineHosts: #"["herdr"]"#)
        let pendingTrust = try machine(online: true, engineHosts: #"["herdr"]"#, trust: "pending")
        let noEngine = try machine(online: true, engineHosts: "[]")
        #expect(stoppedClaude.canEditStoppedModes(on: onlineHerdr))
        #expect(stoppedClaude.canEditStoppedModes(on: legacyHubOnline))
        #expect(!stoppedClaude.canEditStoppedModes(on: offlineHerdr))
        #expect(!stoppedClaude.canEditStoppedModes(on: nil))
        #expect(!stoppedClaude.canEditStoppedModes(on: pendingTrust))
        #expect(!stoppedClaude.canEditStoppedModes(on: noEngine))
        #expect(!stoppedClaude.canEditStoppedModes(on: onlineHerdr, managerOffline: true))
        #expect(!stoppedClaude.canEditStoppedModes(on: onlineHerdr, readOnly: true))
    }

    @Test func reconcileResumeUpdatesSavedFieldsAndClearsStalePendingState() throws {
        var row = try session(
            extra: stoppedCaps + #","permission_mode":"bypassPermissions","pending_permission_mode":"plan","bypass_pending":true,"model":"claude-opus-4-6","requested_model":"claude-opus-4-6","effort":"high","pending_effort":"max","effort_change_failed":true,"pending_model":{"model":"sonnet","at":"2026-12-25T00:00:00Z"}"#
        )
        SessionModes.reconcileResume(&row, permissionMode: "default")
        #expect(row.permissionMode == "default")
        #expect(row.pendingPermissionMode == nil)
        #expect(!row.bypassPending)
        #expect(row.model == "claude-opus-4-6")
        #expect(row.effort == "high")

        SessionModes.reconcileResume(&row, effort: "low", model: "default")
        #expect(row.model == "")
        #expect(row.requestedModel == "")
        #expect(row.pendingModel == nil)
        #expect(row.effort == "low")
        #expect(row.pendingEffort == nil)
        #expect(row.effortChangeFailed == nil)
    }

    @Test func appModelSetModesReconcilesStoppedClaudeAppliedResumeAndBlocksIneligible() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/sessions/m/s1/modes", json: #"{"ok":true,"applied":"resume","changed":true}"#)
        let stopped = try session(
            extra: stoppedCaps + #","permission_mode":"default","pending_permission_mode":"plan","bypass_pending":true,"model":"claude-sonnet-4-5","requested_model":"claude-sonnet-4-5","effort":"low","pending_effort":"max","effort_change_failed":true,"pending_model":{"model":"haiku","at":"2026-12-25T00:00:00Z"}"#
        )
        let (model, _) = try connectedApp(hub: hub, machines: [try machine(online: true)], sessions: [stopped])

        let saved = await model.setModes(key, permissionMode: "bypassPermissions", effort: "high", model: "claude-opus-4-6")
        #expect(saved)
        let requests = hub.sent("POST", "/api/v1/sessions/m/s1/modes")
        #expect(requests.count == 1)
        let body = try #require(requests.first?.body)
        let json = try #require(try JSONSerialization.jsonObject(with: body) as? [String: Any])
        #expect(json["permission_mode"] as? String == "bypassPermissions")
        #expect(json["effort"] as? String == "high")
        #expect(json["model"] as? String == "claude-opus-4-6")
        #expect(json["queue_effort"] == nil)

        let updated = try #require(model.latest(key))
        #expect(updated.permissionMode == "bypassPermissions")
        #expect(updated.pendingPermissionMode == nil)
        #expect(!updated.bypassPending)
        #expect(updated.model == "claude-opus-4-6")
        #expect(updated.requestedModel == "claude-opus-4-6")
        #expect(updated.pendingModel == nil)
        #expect(updated.effort == "high")
        #expect(updated.pendingEffort == nil)
        #expect(updated.effortChangeFailed == nil)
        #expect(model.toast?.style == .info)
        #expect(model.toast?.message == "已保存，下次启动时生效")

        // Resume start request picks up the reconciled permission mode and effort without stale pending overrides.
        let resumeRequest = AppModel.stoppedResumeStartRequest(for: updated)
        #expect(resumeRequest.permissionMode == "bypassPermissions")
        #expect(resumeRequest.effort == "high")
        #expect(resumeRequest.model == nil)

        // Picking "default" clears model and requestedModel so the menu ticks Default.
        let clearedModel = await model.setModes(key, model: "default")
        #expect(clearedModel)
        let afterDefault = try #require(model.latest(key))
        #expect(afterDefault.model == "")
        #expect(afterDefault.requestedModel == "")
        #expect(afterDefault.shownModel == nil)
        #expect(PromptItems.runningModelID(afterDefault.shownModel) == "default")
    }

    @Test func appModelSetModesRefusesOfflineNoEngineArchivedAndNonClaudeStoppedSessions() async throws {
        let cases: [(String, Machine?, Session)] = [
            ("offline_machine", try machine(online: false), try session(extra: stoppedCaps)),
            ("missing_machine", nil, try session(extra: stoppedCaps)),
            ("untrusted_machine", try machine(online: true, trust: "pending"), try session(extra: stoppedCaps)),
            ("no_engine", try machine(online: true, engineHosts: "[]"), try session(extra: stoppedCaps)),
            ("archived_claude", try machine(online: true), try session(extra: stoppedCaps + #","archived":true"#)),
            ("codex_stopped", try machine(online: true), try session(agent: "codex", extra: #","source_kind":"codex_history""# + stoppedCaps)),
            ("read_only_unlisted", try machine(online: true), try session(extra: #","capabilities":{"read":true}"#)),
        ]
        for (label, computer, row) in cases {
            let hub = FakeHub()
            hub.on("POST", "/api/v1/sessions/m/s1/modes", json: #"{"ok":true,"applied":"resume"}"#)
            let (model, _) = try connectedApp(hub: hub, machines: computer.map { [$0] } ?? [], sessions: [row])
            let ok = await model.setModes(key, permissionMode: "plan")
            #expect(!ok, "\(label) must refuse stopped mode edit")
            #expect(hub.sent("POST", "/api/v1/sessions/m/s1/modes").isEmpty, "\(label) must not issue network request")
            #expect(model.toast?.style == .error, "\(label) must surface an error toast")
        }
        // Partial capability refusals are enforced per field in AppModel.setModes.
        let noModesHub = FakeHub()
        noModesHub.on("POST", "/api/v1/sessions/m/s1/modes", json: #"{"ok":true,"applied":"resume"}"#)
        let noModesRow = try session(extra: #","capabilities":{"read":true,"terminal":true,"modes":false}"#)
        let (noModesModel, _) = try connectedApp(hub: noModesHub, machines: [try machine(online: true)], sessions: [noModesRow])
        #expect(await !noModesModel.setModes(key, permissionMode: "plan"))
        #expect(await !noModesModel.setModes(key, effort: "high"))
        #expect(noModesHub.sent("POST", "/api/v1/sessions/m/s1/modes").isEmpty)
        #expect(await noModesModel.setModes(key, model: "sonnet"))
        #expect(noModesHub.sent("POST", "/api/v1/sessions/m/s1/modes").count == 1)

        let noModelHub = FakeHub()
        noModelHub.on("POST", "/api/v1/sessions/m/s1/modes", json: #"{"ok":true,"applied":"resume"}"#)
        let noModelRow = try session(extra: #","capabilities":{"read":true,"terminal":true,"model":false}"#)
        let (noModelModel, _) = try connectedApp(hub: noModelHub, machines: [try machine(online: true)], sessions: [noModelRow])
        #expect(await !noModelModel.setModes(key, model: "opus"))
        #expect(noModelHub.sent("POST", "/api/v1/sessions/m/s1/modes").isEmpty)
        #expect(await noModelModel.setModes(key, permissionMode: "acceptEdits"))
        #expect(noModelHub.sent("POST", "/api/v1/sessions/m/s1/modes").count == 1)
    }

    @Test func modeChangeWordsRendersAppliedResumeInChinese() {
        let all = SessionModes.modeLabel("bypassPermissions") ?? ""
        #expect(ModeChangeWords.label(modeChange(to: "bypassPermissions", applied: "resume", who: "Phone"), session: nil)
                == "Phone 已将权限模式保存为「\(all)」，下次启动时生效")
        #expect(ModeChangeWords.label(modeChange(to: "bypassPermissions", applied: "resume", who: nil), session: nil)
                == "Persona 服务器已将权限模式保存为「\(all)」，下次启动时生效")
        #expect(ModeChangeWords.label(modeChange(to: "bypassPermissions", applied: "resume", who: ""), session: nil)
                == "某台设备已将权限模式保存为「\(all)」，下次启动时生效")
    }
}
