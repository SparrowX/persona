import SwiftUI
import PersonaWire

struct AgySchedulingSection: View {
    var machine: MachineRef
    var api: APIClient
    @State private var profiles: AgyProfilesList?
    @State private var confirmation: AgyPoolMode?
    @State private var saving = false
    @State private var failure: String?

    private var path: String { "/api/v1/machines/\(TodosLogic.pathComponent(machine.id))/agy-profiles" }
    private var mode: AgyPoolMode { profiles?.poolMode ?? .explicit }
    private var canChangeMode: Bool {
        profiles?.profiles.contains { $0.launcher?.hasPrefix("agy@") == true } == true || mode.crossAccount
    }

    var body: some View {
        Section {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text("Default · Explicit isolation (recommended)")
                    .font(Theme.Font.secondaryStrong).foregroundStyle(Theme.positive)
                Text("Each conversation stays on the selected Antigravity account. There is no automatic account rotation.")
                    .font(Theme.Font.label).foregroundStyle(.secondary)
            }
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text("Non-isolated · Cross-account scheduling risk")
                    .font(Theme.Font.secondaryStrong).foregroundStyle(Theme.caution)
                Text(Self.risk)
                    .font(Theme.Font.label).foregroundStyle(.secondary)
            }
            if canChangeMode {
                Picker("Antigravity scheduling mode", selection: Binding(get: { mode }, set: { choose($0) })) {
                    Text("Explicit isolation").tag(AgyPoolMode.explicit)
                    Text("Automatic account fallback").tag(AgyPoolMode.autoFallback)
                    Text("Account pooling").tag(AgyPoolMode.pooled)
                }
                .disabled(saving)
            }
            if let failure {
                Text(failure).font(Theme.Font.caption).foregroundStyle(Theme.danger)
                if profiles == nil {
                    Button("Retry [Components b8784c]") { Task { await load() } }.formButton().lineLimit(1)
                }
            }
        }
        .task { await load() }
        .alert("Enable cross-account scheduling?", isPresented: Binding(
            get: { confirmation != nil },
            set: { if !$0 { confirmation = nil } }
        ), presenting: confirmation) { next in
            Button("Cancel", role: .cancel) { confirmation = nil }
            Button("Enable cross-account scheduling") { Task { await save(next) } }
        } message: { _ in
            Text(Self.risk)
        }
    }

    private static var risk: String {
        String(localized: "Automatic fallback can switch accounts after a limit, and pooling can distribute concurrent starts on this computer. Use paid subscriptions or enterprise seats. Rotating free or personal accounts to bypass individual quotas may trigger upstream terms-of-service and abuse controls.")
    }

    private func choose(_ next: AgyPoolMode) {
        guard !saving, next != mode else { return }
        if next.crossAccount {
            confirmation = next
        } else {
            Task { await save(next) }
        }
    }

    private func load() async {
        do {
            profiles = try await api.get(path, as: AgyProfilesList.self)
            failure = nil
        } catch let error as APIError where error.status == 404 || error.status == 409 {
            profiles = nil
            failure = nil
        } catch {
            profiles = nil
            failure = error.shown
        }
    }

    private func save(_ next: AgyPoolMode) async {
        guard !saving else { return }
        confirmation = nil
        saving = true
        defer { saving = false }
        do {
            let body = AgyProfilesPatchBody(poolMode: next, confirmNonIsolated: next.crossAccount ? true : nil)
            let data = try await api.request("PATCH", path, body: body)
            profiles = try JSON.decoder.decode(AgyProfilesList.self, from: data)
            failure = nil
        } catch {
            failure = error.shown
        }
    }
}
