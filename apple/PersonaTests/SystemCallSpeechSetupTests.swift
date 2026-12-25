import Foundation
import Testing
@testable import Persona

/// A call to Persona placed as a system call (Siri, Recents) on a hub without a usable voice extension (#41174): Core
/// no longer hardcodes a vendor speech setup offer, so the refusal stays the ordinary note and the call window shows
/// its alert. The app never reads the old `/api/v1/extensions/-/speech-setup` offer route.
@MainActor struct SystemCallSpeechSetupTests {
    private static let main = #"{"machine_id":"m1","launcher":"claude","cwd":"/tmp","conversations":[],"main":"main-1"}"#
    nonisolated private static let noVoice = #"{"extensions":[]}"#
    nonisolated private static let voiceWaiting = #"{"extensions":[{"id":"voice","name":"Voice","kind":"voice","status":"needs_setup","needs_setup":["The realtime service's address and key"]}]}"#

    /// The hub's answers: its main conversation and its extensions. The speech-setup route is deliberately absent:
    /// a client must not ask for it any more, and an unexpected request is recorded for the assertions below.
    private func hub(extensions: String) -> FakeHub {
        let fake = FakeHub()
        fake.on("GET", "/api/v1/assistant", json: Self.main)
        fake.on("GET", "/api/v1/extensions", json: extensions)
        return fake
    }

    private func client(_ fake: FakeHub, group: String) -> APIClient {
        var api = fake.client
        api.extensionsAPI = true
        api.group = group
        return api
    }

    /// Places a call to Persona from `origin` on `fake`, the microphone allowed. The group is named: with none, the call
    /// takes the selected hub's (`model.hub`), which in the test host is whatever the simulator was last paired with.
    private func place(_ fake: FakeHub, origin: CallOrigin) async -> (rig: CallRig, group: String) {
        let group = "g-system-setup-" + UUID().uuidString
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "system-setup-" + UUID().uuidString))
        model.forgetRestoredForTests()
        model.apiForTests = client(fake, group: group)
        let rig = CallRig()
        await rig.calls.call(nil, group: group, origin: origin, model: model, routeTimeout: .seconds(5), micPermission: { true })
        return (rig, group)
    }

    /// No voice extension, or one not set up: the ordinary refusal note and alert, the call ends before the system was
    /// asked to start it, and no Core speech-setup route is read.
    @Test(arguments: [CallOrigin.recents, .siri], [SystemCallSpeechSetupTests.noVoice, SystemCallSpeechSetupTests.voiceWaiting])
    func aRefusedSystemCallShowsTheAlertAndNeverReadsASetupOffer(origin: CallOrigin, extensions: String) async throws {
        let fake = hub(extensions: extensions)
        let (rig, group) = await place(fake, origin: origin)
        defer { VoiceSupport.shared.forget(group: group) }

        let note = try #require(rig.calls.refusal)
        #expect(note == VoiceSupport.shared.unavailableNote(VoiceSupport.shared.extensionAvailability(group: group), group: group))
        #expect(rig.calls.ownerCall?.phase == .ended(.failed))
        #expect(!rig.calls.presented && rig.system.starts.isEmpty)
        #expect(CallWindowMode.make(presented: rig.calls.presented, owner: rig.calls.ownerCall,
                                    refusal: rig.calls.refusal != nil, urgentUp: false) == .refusal)
        #expect(fake.sent("GET", "/api/v1/extensions/-/speech-setup").isEmpty,
                "Core no longer sends a vendor speech setup offer (#41174)")
    }

    /// The voice probe lists the extensions and asks `/info` only: it no longer queries the speech-setup route.
    @Test func voiceProbeNeverRequestsSpeechSetup() async {
        let group = "g-no-setup-" + UUID().uuidString
        let fake = hub(extensions: Self.noVoice)
        let support = VoiceSupport()
        await support.refresh(group: group, api: client(fake, group: group), platform: .phone)
        #expect(support.extensionAvailability(group: group) == .noExtension)
        #expect(fake.sent("GET", "/api/v1/extensions/-/speech-setup").isEmpty)
    }
}
