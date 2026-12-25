import Foundation
import PersonaWire
import UIKit

/// Pure recoverable-draft merging helper used when an async send (such as stopped-Agent auto-resume) fails after the
/// composer bar cleared the original draft.
nonisolated enum StoppedAgentDraftRecovery {
    /// Restores `unsent` into `current` without losing edits typed while the send was in flight.
    static func restoring(unsent: String, into current: String) -> String {
        guard !unsent.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
            return current
        }
        guard !current.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
            return unsent
        }
        if current == unsent {
            return current
        }
        return "\(unsent)\n\(current)"
    }
}

/// Exact snapshot of composer inputs captured before sending, so an async send (such as stopped-Agent auto-resume)
/// consumes only what was actually dispatched and preserves concurrent edits or additions made while waiting.
@MainActor
struct ComposerSendSnapshot {
    let rawText: String
    let draftClearedBeforeSend: Bool
    let draftGeneration: UInt64
    let images: [UIImage]
    let imagePayloads: [ImagePayload]
    let videoIDs: Set<UUID>
    let fileIDs: Set<UUID>
    let attachedFiles: [AttachedFile]
    let contexts: [ContextRef]
    let contextIDs: Set<UUID>
    let comments: [MessageComment]
    let commentIDs: Set<UUID>

    var hasAttachments: Bool {
        !images.isEmpty || !attachedFiles.isEmpty || !contexts.isEmpty || !comments.isEmpty
    }
}

/// Outcome of attempting to send a message that may transparently resume a stopped Agent first (#40706).
nonisolated enum StoppedAgentSendResult: Equatable, Sendable {
    /// The message was accepted by the live send pipeline on `targetKey` (usually the same key, or a new session key
    /// if the resume returned a different session ID).
    case sent(SessionKey)
    /// A background resume for this stopped Agent is already running; callers must preserve the draft and avoid firing
    /// a duplicate resume request.
    case resumeInFlight
    /// Auto-resume or delivery failed or was refused; callers must preserve the draft so the user can retry directly.
    case failed(String)
}

extension AppModel {
    /// Whether `session` is a stopped Agent eligible for transparent auto-resume on chat send.
    /// Reads `machine(_:)` only for stopped sessions so live chats never observe machine heartbeats (P5).
    func canAutoResumeStoppedAgent(_ session: Session, readOnly: Bool = false) -> Bool {
        guard !session.canSend, session.isStopped, !readOnly else { return false }
        guard offlineManager(of: session) == nil else { return false }
        let computer = machine(session.machineRef)
        if let computer, offlineManager(of: computer, group: session.group) != nil { return false }
        return session.canAutoResumeOnSend(on: computer, managerOffline: false, readOnly: readOnly)
    }

    func canAutoResumeStoppedAgent(_ key: SessionKey, readOnly: Bool = false) -> Bool {
        guard let session = latest(key) else { return false }
        return canAutoResumeStoppedAgent(session, readOnly: readOnly)
    }

    /// Whether `session` is a stopped Claude Code terminal session eligible to persist mode, model, or effort
    /// changes for its next start (#28681). Short-circuits on live/ineligible rows so live chats never observe
    /// machine heartbeats (P5).
    func canEditStoppedClaudeModes(_ session: Session, readOnly: Bool = false) -> Bool {
        guard session.stoppedClaudeModes, !readOnly else { return false }
        guard offlineManager(of: session) == nil else { return false }
        let computer = machine(session.machineRef)
        if let computer, offlineManager(of: computer, group: session.group) != nil { return false }
        return session.canEditStoppedModes(on: computer, managerOffline: false, readOnly: readOnly)
    }

    func canEditStoppedClaudeModes(_ key: SessionKey, readOnly: Bool = false) -> Bool {
        guard let session = latest(key) else { return false }
        return canEditStoppedClaudeModes(session, readOnly: readOnly)
    }

    func canEditStoppedClaudePermissionOrEffort(_ session: Session, readOnly: Bool = false) -> Bool {
        session.canEditStoppedClaudeModes && canEditStoppedClaudeModes(session, readOnly: readOnly)
    }

    func canEditStoppedClaudeModel(_ session: Session, readOnly: Bool = false) -> Bool {
        session.canEditStoppedClaudeModel && canEditStoppedClaudeModes(session, readOnly: readOnly)
    }

    /// True while a stopped Agent is being resumed in the background before delivering a chat message.
    /// Short-circuits on live rows so ordinary chats never subscribe to `resumingStoppedAgents` (P5).
    func isResumingStoppedAgent(_ key: SessionKey) -> Bool {
        guard session(key)?.isStopped == true else { return false }
        return resumingStoppedAgents.contains(key)
    }

    /// Last auto-resume failure message for a stopped Agent, shown inline until retried or the session becomes writable.
    /// Short-circuits on live rows so ordinary chats never subscribe to `stoppedAgentResumeErrors` (P5).
    func stoppedAgentResumeError(_ key: SessionKey) -> String? {
        guard session(key)?.isStopped == true else { return nil }
        return stoppedAgentResumeErrors[key]
    }

    private nonisolated static func nonEmpty(_ value: String?) -> String? {
        guard let trimmed = value?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return trimmed
    }

    /// Builds the existing `POST /api/v1/sessions` resume request for a stopped Agent, preserving its working directory,
    /// launcher, and any pending mode, effort, or model selection.
    nonisolated static func stoppedResumeStartRequest(for session: Session) -> APIClient.StartRequest {
        let permissionMode = session.bypassPending
            ? "bypassPermissions"
            : nonEmpty(session.pendingPermissionMode) ?? nonEmpty(session.permissionMode)
        let effort = nonEmpty(session.pendingEffort)
            ?? nonEmpty(session.pendingModel?.effort)
            ?? nonEmpty(session.pendingSwitch?.effort)
            ?? nonEmpty(session.effort)
        let model = nonEmpty(session.pendingModel?.model)
            ?? nonEmpty(session.pendingSwitch?.model)
        return APIClient.StartRequest(
            machineID: session.machineID,
            cwd: session.cwd,
            launcher: nonEmpty(session.launcher) ?? "",
            prompt: nil,
            resumeSessionID: session.sessionID,
            workspaceID: nil,
            permissionMode: permissionMode,
            effort: effort,
            model: model
        )
    }

    /// Captures the exact draft generation, photos, ready uploads, quotes, and comments participating in a send.
    func captureComposerSendSnapshot(
        for key: SessionKey,
        rawText: String,
        draftClearedBeforeSend: Bool = false
    ) -> ComposerSendSnapshot {
        let draft = draftState(key)
        let held = composerAttachments(key)
        let capturedImages = held.images
        let readyVideos = held.videos.readyItems
        let readyFiles = held.files.readyItems
        let capturedContexts = composerContexts[key] ?? []
        let capturedComments = composerComments[key] ?? []
        return ComposerSendSnapshot(
            rawText: rawText,
            draftClearedBeforeSend: draftClearedBeforeSend,
            draftGeneration: draft.editGeneration,
            images: capturedImages.map(\.0),
            imagePayloads: capturedImages.map(\.1),
            videoIDs: Set(readyVideos.map(\.id)),
            fileIDs: Set(readyFiles.map(\.id)),
            attachedFiles: readyVideos.map(\.file) + readyFiles.map(\.file),
            contexts: capturedContexts,
            contextIDs: Set(capturedContexts.map(\.id)),
            comments: capturedComments,
            commentIDs: Set(capturedComments.map(\.id))
        )
    }

    /// Removes only the draft text, photos, ready uploads, quotes, and comments captured in `snapshot`.
    /// Returns `true` when the stored text draft was cleared so the caller can also clear its local selection.
    @discardableResult
    func consumeSentComposerSnapshot(_ snapshot: ComposerSendSnapshot, for key: SessionKey) -> Bool {
        var clearedDraft = false
        if !snapshot.draftClearedBeforeSend {
            let draft = draftState(key)
            if draft.editGeneration == snapshot.draftGeneration && draft.text == snapshot.rawText {
                setDraft("", for: key)
                clearedDraft = true
            }
        }
        composerAttachments(key).consumeSent(
            images: snapshot.images,
            videoIDs: snapshot.videoIDs,
            fileIDs: snapshot.fileIDs
        )
        if !snapshot.contextIDs.isEmpty, var remaining = composerContexts[key] {
            remaining.removeAll { snapshot.contextIDs.contains($0.id) }
            composerContexts[key] = remaining.isEmpty ? nil : remaining
        }
        if !snapshot.commentIDs.isEmpty, var remaining = composerComments[key] {
            remaining.removeAll { snapshot.commentIDs.contains($0.id) }
            composerComments[key] = remaining.isEmpty ? nil : remaining
        }
        return clearedDraft
    }

    /// Restores `unsent` into `key`'s composer draft without overwriting edits typed while a send or resume was in flight.
    /// Returns `true` when the stored draft changed.
    @discardableResult
    func restoreUnsentDraft(_ unsent: String, for key: SessionKey) -> Bool {
        let current = draftState(key).text
        let restored = StoppedAgentDraftRecovery.restoring(unsent: unsent, into: current)
        guard restored != current else { return false }
        setDraft(restored, for: key)
        return true
    }

    /// Upserts a refreshed or resumed session row into `sessionsByMachine`, replacing an existing stopped row in place.
    func upsertSession(_ session: Session) {
        guard keepingUndeletedConversations([session]).first != nil else { return }
        applySessions(
            [session.machineRef: Self.replacing(session, in: sessionsByMachine[session.machineRef] ?? [])],
            complete: false,
            observeAgentSwitch: false
        )
    }

    /// Checks whether the chat composer may dispatch a message either directly or by auto-resuming a stopped Agent.
    /// Returns `false` silently while a resume is already in flight to prevent duplicate triggers and duplicate toasts.
    func allowSendOrAutoResume(_ key: SessionKey, forMessage: Bool = false, readOnly: Bool = false) -> Bool {
        guard let session = latest(key) else { return false }
        if session.canSend {
            return allowSend(key, forMessage: forMessage)
        }
        if resumingStoppedAgents.contains(key) {
            return false
        }
        if canAutoResumeStoppedAgent(session, readOnly: readOnly) {
            return true
        }
        toast = Toast(stoppedAutoResumeRefusalReason(for: session), style: .error)
        return false
    }

    /// Sends a message from the chat composer, transparently resuming an eligible stopped Agent in the background
    /// before handing the message to the standard `sendNow` delivery pipeline.
    ///
    /// Guarantees:
    /// - Single-flight per session (`resumingStoppedAgents`): concurrent calls return `.resumeInFlight`.
    /// - Refreshes local session state immediately after resume so `sendNow` sees a live writable row.
    /// - Surfaces a clear error and returns `.failed` on any refusal or failure so the caller preserves the draft.
    func sendWithAutoResumeIfNeeded(
        _ key: SessionKey,
        text: String,
        images: [ImagePayload] = [],
        via: APIClient.MessageVia? = nil,
        isOwnerComposer: Bool = false,
        readOnly: Bool = false
    ) async -> StoppedAgentSendResult {
        guard let session = latest(key) else {
            let reason = String(localized: "This conversation isn't available")
            toast = Toast(reason, style: .error)
            return .failed(reason)
        }
        // Validate image limits before resuming so an oversized draft never starts a stopped Agent unnecessarily.
        let limits = imageLimits(key)
        guard images.count <= limits.perMessage else {
            let reason = String(localized: "Up to \(limits.perMessage) at a time")
            toast = Toast(reason, style: .error)
            return .failed(reason)
        }
        if session.canSend {
            if stoppedAgentResumeErrors[key] != nil { stoppedAgentResumeErrors.removeValue(forKey: key) }
            if sendNow(key, text: text, images: images, via: via, isOwnerComposer: isOwnerComposer) {
                return .sent(key)
            }
            return .failed(toast?.message ?? String(localized: "Couldn't send the message"))
        }
        guard !resumingStoppedAgents.contains(key) else {
            return .resumeInFlight
        }
        guard canAutoResumeStoppedAgent(session, readOnly: readOnly) else {
            let reason = stoppedAutoResumeRefusalReason(for: session)
            toast = Toast(reason, style: .error)
            return .failed(reason)
        }
        guard let api = api(key.group) else {
            let reason = String(localized: "Can't reach the hub")
            stoppedAgentResumeErrors[key] = reason
            toast = Toast(reason, style: .error)
            return .failed(reason)
        }

        resumingStoppedAgents.insert(key)
        stoppedAgentResumeErrors.removeValue(forKey: key)
        defer { resumingStoppedAgents.remove(key) }

        do {
            var resumed = try await api.start(Self.stoppedResumeStartRequest(for: session))
            if resumed.hubGroup == nil, !key.group.isEmpty {
                resumed.hubGroup = key.group
            }
            let targetKey = resumed.key
            upsertSession(resumed)
            if latest(targetKey)?.canSend != true {
                await refreshSessionDetail(targetKey, force: true)
            }
            guard latest(targetKey)?.canSend == true else {
                Haptics.error()
                let reason = String(localized: "The session resumed, but isn't ready to take messages yet. Try sending again.")
                stoppedAgentResumeErrors[key] = reason
                toast = Toast(reason, style: .error)
                return .failed(reason)
            }
            stoppedAgentResumeErrors.removeValue(forKey: key)
            stoppedAgentResumeErrors.removeValue(forKey: targetKey)
            guard sendNow(targetKey, text: text, images: images, via: via, isOwnerComposer: isOwnerComposer) else {
                let reason = toast?.message ?? String(localized: "Couldn't send the message")
                return .failed(reason)
            }
            return .sent(targetKey)
        } catch {
            if error.isCancellation { return .failed("") }
            Haptics.error()
            let reason = error.shown ?? String(localized: "Couldn't resume the session")
            stoppedAgentResumeErrors[key] = reason
            toast = Toast(reason, style: .error)
            return .failed(reason)
        }
    }

    func stoppedAutoResumeRefusalReason(for session: Session) -> String {
        if let manager = offlineManager(of: session) {
            return ManagerOfflineNote.text(manager)
        }
        if let computer = machine(session.machineRef) {
            if let manager = offlineManager(of: computer, group: session.group) {
                return ManagerOfflineNote.text(manager)
            }
            if !computer.online {
                return String(localized: "\(computer.name) is offline. Messages can be sent once it's back.")
            }
            if session.terminalResume(on: computer) == .noEngine {
                return String(localized: "No terminal engine on \(computer.name)",
                              comment: "Why Resume in Terminal is off: the computer enables no terminal engine")
            }
        }
        return session.sourceSubtitle ?? String(localized: "This session is view-only")
    }
}
