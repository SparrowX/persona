import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Chats the web's sidebar leaves out of Recent and the iPhone's did not (#25987's comparison of the two): a side chat,
/// which is its conversation's (`docs/protocol/protocol.md` "Assistant side chats"); a Lark chat the owner moved to
/// Agents (#37843), which stays in All Chats; and a chat a direction drawn above already lists (#38799). None of them may
/// take what waits on the owner out of sight. Made-up chats.
struct SidebarStrayChatsTests {
    private func chat(_ id: String, _ minutesAgo: Double, state: String = "idle", machine: String = "hub", assistant: Bool = true,
                      _ extra: String = "") -> Session {
        let at = ISO8601DateFormatter().string(from: Date(timeIntervalSince1970: 1_796_900_000 - minutesAgo * 60))
        let json = """
        {"machine_id":"\(machine)","session_id":"\(id)","title":"\(id)","cwd":"/p","status":"idle","state":"\(state)",
         "assistant":\(assistant),"updated_at":"\(at)"\(extra.isEmpty ? "" : "," + extra)}
        """
        do { return try JSON.decoder.decode(Session.self, from: Data(json.utf8)) } catch { fatalError("bad fixture: \(error)") }
    }

    private func recent(_ all: [Session], leaders: [String] = [], filed: Set<SessionKey> = []) -> AssistantSidebarGroups.Sections {
        AssistantSidebarGroups.sections(AssistantLists(all, group: "").open, leaders: leaders, main: nil, background: nil,
                                        filed: filed)
    }

    @Test func aSideChatIsInNoList() {
        let all = [chat("side", 1, #""origin":"aside","origin_ref":"trip""#), chat("trip", 2, #""origin":"user""#),
                   chat("old-side", 3, #""origin":"aside","archived":true"#), chat("old", 4, #""archived":true"#)]
        let lists = AssistantLists(all, group: "")
        #expect(lists.open.map(\.sessionID) == ["trip"])
        #expect(lists.archived.map(\.sessionID) == ["old"])
        // An Agent's session can carry any origin: only Persona's own side chats are meant.
        #expect(!chat("x", 1, assistant: false, #""origin":"aside""#).isAsideChat)
    }

    /// It stays in Waiting for You while it waits on the owner: the app's Agents list does not draw it.
    @Test func aChatMovedToAgentsLeavesRecentAndStaysInAllChats() {
        let all = [chat("moved", 1, #""origin":"lark_agent","listed_in_agents":true"#), chat("lark", 2, #""origin":"lark_agent""#),
                   chat("moved-working", 3, state: "working", #""listed_in_agents":true"#),
                   chat("moved-waiting", 4, state: "needs_you", #""listed_in_agents":true"#)]
        #expect(AssistantLists(all, group: "").open.map(\.sessionID) == ["moved", "lark", "moved-working", "moved-waiting"])
        let sections = recent(all)
        #expect(sections.recent.map(\.sessionID) == ["lark"])
        #expect(sections.waiting.map(\.sessionID) == ["moved-waiting"] && sections.folded.isEmpty)
        // A hub from before the move says nothing, and one that says something else never drops the chat.
        #expect(chat("a", 1).listedInAgents == nil && chat("a", 1, #""listed_in_agents":"yes""#).listedInAgents == nil)
    }

    @Test func aChatListedUnderAShownDirectionLeavesRecent() {
        let all = [chat("filed", 1, state: "working"), chat("plain", 2), chat("filed-waiting", 3, state: "needs_you")]
        let chats: [String: Set<FiledChat>] = ["dir": [FiledChat(machineID: "hub", sessionID: "filed"),
                                                       FiledChat(machineID: "hub", sessionID: "filed-waiting")]]
        let sections = recent(all, filed: AssistantSidebarGroups.filed(all, under: ["dir"], chats: chats, assistantMachine: "hub"))
        #expect(sections.recent.map(\.sessionID) == ["plain"])
        #expect(sections.waiting.map(\.sessionID) == ["filed-waiting"], "what needs you never moves out of sight")
        // Not while its direction is not drawn.
        #expect(AssistantSidebarGroups.filed(all, under: ["other"], chats: chats, assistantMachine: "hub").isEmpty)
    }

    /// The whole sidebar from an app's state, in both pin modes: which directions are drawn, and the chats that keep
    /// their row in Recent although a direction lists them.
    @MainActor @Test(arguments: [false, true]) func theSidebarLeavesOutOnlyWhatADrawnDirectionLists(orthogonal: Bool) async throws {
        let hub = FakeHub()
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "stray-chats-" + UUID().uuidString),
                             readHubRegistry: { .registry(HubRegistry()) })
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(.demo)
        model.countsHello(HubHello(), group: "")
        let all = [chat("dir", 9), chat("other-dir", 8), chat("a", 1, state: "working"), chat("b", 2, state: "working"),
                   chat("c", 3, state: "working"), chat("plain", 4)]
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(#"""
        {"machine_id":"hub","launcher":"claude","cwd":"/p","leaders":["dir","other-dir"],"conversations":[],
         "conversation_pins_supported":true,"conversation_pins_orthogonal":\#(orthogonal),
         "pinned_conversations":[{"conversation_id":"dir","machine_id":"hub"}]}
        """#.utf8)))
        hub.on("GET", "/api/v1/assistant/directions/tree", json: #"""
        {"directions":[{"id":"dir","name":"A","tasks":[]},{"id":"other-dir","name":"B","tasks":[]}],
         "conversations":[{"id":"c","name":"c","counts":{"needs_you":1},"tasks":[{"id":"t","title":"T","state":"needs_you"}]}]}
        """#)
        await model.refreshDirectionTree(followLeaders: false)
        func recent(_ filed: [String: Set<FiledChat>], keeps: Set<SessionKey> = []) -> [String] {
            AssistantSidebarGroups.chats(all, model: model, tasks: .none, open: false, filedChats: filed, keeps: keeps)
                .sections.recent.map(\.sessionID)
        }
        let rest = orthogonal ? ["other-dir"] : []
        func filed(_ ids: String...) -> Set<FiledChat> { Set(ids.map { FiledChat(machineID: "hub", sessionID: $0) }) }
        #expect(recent([:]) == ["a", "b", "c", "plain"] + rest)
        #expect(recent(["dir": filed("a", "b")]) == ["c", "plain"] + rest)
        #expect(recent(["dir": filed("a", "b")], keeps: [all[3].key]) == ["b", "c", "plain"] + rest, "the open chat keeps its row")
        #expect(recent(["dir": filed("a", "c")]) == ["b", "c", "plain"] + rest, "a to-do of its own waits on the owner")
        // Orthogonal pins draw an unpinned direction as an ordinary row, which lists nothing.
        #expect(recent(["other-dir": filed("a")]) == (orthogonal ? ["a", "b", "c", "plain", "other-dir"] : ["b", "c", "plain"]))
    }

    @Test func onlyTheSameChatIsMeant() {
        let moved = chat("a", 1, #""execution_machine_id":"laptop""#)
        #expect(FiledChat(machineID: "laptop", sessionID: "a").names(moved, assistantMachine: "hub"))
        #expect(!FiledChat(machineID: "studio", sessionID: "a").names(moved, assistantMachine: "hub"), "another computer's session")
        let elsewhere = chat("a", 1, machine: "studio")
        #expect(FiledChat(machineID: "hub", sessionID: "a").names(elsewhere, assistantMachine: "hub"), "named by the assistant's")
        #expect(!FiledChat(machineID: "hub", sessionID: "a").names(elsewhere, assistantMachine: nil))
    }

    /// The sidebar reads which chats are filed, not their states, and never an Agent's: neither a turn's step nor an
    /// Agent coming or going draws it again (P5).
    @MainActor @Test func filedChatsChangeOnlyWithTheirMembers() throws {
        func tree(_ rows: String) throws -> DirectionTree {
            try JSON.decoder.decode(DirectionTree.self, from: Data(#"{"directions":[{"id":"dir","name":"D","tasks":[],"sessions":[\#(rows)]}]}"#.utf8))
        }
        let filings = DirectionFilings(env: DirectionFilings.Env(api: { nil }, reachable: { true }, networkUp: { true },
                                                                 toast: { _ in }, rereadTree: {}))
        _ = filings.takeFiled(try tree(#"{"machine_id":"hub","session_id":"a","state":"working","assistant":true}"#))
        #expect(filings.filedChats == ["dir": [FiledChat(machineID: "hub", sessionID: "a")]])
        nonisolated(unsafe) var changed = false
        withObservationTracking { _ = filings.filedChats } onChange: { changed = true }
        _ = filings.takeFiled(try tree(#"""
        {"machine_id":"hub","session_id":"a","state":"needs_you","assistant":true},{"machine_id":"mac","session_id":"agent","state":"working"}
        """#))
        #expect(!changed && filings.filedLive("dir").count == 2, "a new state, and an Agent: no new chat")
        _ = filings.takeFiled(try tree(""))
        #expect(changed && filings.filedChats.isEmpty)
        _ = filings.takeFiled(try tree(#"{"machine_id":"hub","session_id":"a","state":"working","assistant":true}"#))
        filings.forget()
        #expect(filings.filedChats.isEmpty, "another hub or assistant starts with none")
    }
}
