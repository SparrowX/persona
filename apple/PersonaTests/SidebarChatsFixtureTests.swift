import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The sidebar's order and groups of Persona chats, from the cases the web replays too
/// (`spec/fixtures/sidebar-chats/README.md`, `web/src/views/sidebar-chats.fixture.test.ts`).
struct SidebarChatsFixtureTests {
    private struct Root: Decodable {
        var schema_version: Int
        var cases: [Case]
    }
    private struct Case: Decodable {
        struct Input: Decodable {
            var assistant: APIClient.AssistantState
            var conversations: [Session]
            var running: [String]?
            var needs_you: [String]?
            var filed: [String: [String]]?
            var recent_limit: Int?
        }
        struct Expected: Decodable, Equatable {
            struct Group: Decodable, Equatable { var tag: String, color: String, chats: [String] }
            var directions: [String], pinned: [String], groups: [Group], waiting: [String], recent: [String]
        }
        var name: String
        var input: Input
        var expected: Expected
    }

    private static func cases() throws -> [Case] {
        let repo = URL(filePath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let root = try JSON.decoder.decode(Root.self, from: Data(contentsOf: repo.appending(path: "spec/fixtures/sidebar-chats/cases.json")))
        #expect(root.schema_version == 1)
        return root.cases
    }

    /// The sidebar's own `arrange`, with the facts `chats(_:model:)` takes from the app read from the case.
    private func drawn(_ input: Case.Input) -> Case.Expected {
        let a = input.assistant
        var facts = AssistantSidebarGroups.Facts(
            main: a.mainKey(), background: a.backgroundSupervisor, leaders: a.leaders ?? [],
            pinnedIDs: a.pinnedConversations.map(\.conversationId), orthogonal: a.conversationPinsOrthogonal,
            withTasks: a.recentTaskChats == true, order: a.conversationOrder ?? [], groups: a.sidebarGroups,
            recentLimit: AssistantSidebarGroups.recentLimit(placement: input.recent_limit), running: Set(input.running ?? []),
            filedChats: (input.filed ?? [:]).mapValues { Set($0.map { FiledChat(machineID: a.machineID, sessionID: $0) }) },
            assistantMachine: a.machineID)
        if a.conversationPinsOrthogonal { facts.needsYou = Set(input.needs_you ?? []) }
        let chats = AssistantSidebarGroups.arrange(AssistantLists(input.conversations, group: "").open, facts)
        return Case.Expected(
            directions: chats.directions.map(\.id), pinned: chats.pinned.map(\.sessionID),
            groups: chats.groups.map { .init(tag: $0.group.tag, color: $0.group.color, chats: $0.sessions.map(\.sessionID)) },
            waiting: chats.sections.waiting.map(\.sessionID), recent: chats.sections.recent.map(\.sessionID))
    }

    @Test func everyCaseIsDrawnAsOnTheWeb() throws {
        let cases = try Self.cases()
        #expect(cases.count >= 35)
        for c in cases { #expect(drawn(c.input) == c.expected, "\(c.name)") }
    }

    // MARK: Reading

    private func state(_ fields: String) throws -> APIClient.AssistantState {
        try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(#"""
        {"machine_id":"hub","launcher":"claude","cwd":"/p","conversations":[]\#(fields)}
        """#.utf8))
    }

    /// A saved empty list is a choice; no list, a null one and a hub from before groups are not.
    @Test func aSavedListIsToldFromNone() throws {
        #expect(try state(#","conversation_groups":[],"conversation_tag_filters":["a"]"#).sidebarGroups.isEmpty)
        #expect(try state(#","conversation_groups":null,"conversation_tag_filters":["a"]"#).sidebarGroups.map(\.tag) == ["a"])
        let old = try state("")
        #expect(old.conversationGroups == nil && !old.conversationGroupsConditional && old.sidebarGroups.isEmpty)
    }

    /// Editing is offered only by a hub that is there now: a snapshot from the last run draws the groups and says no.
    @Test func aSnapshotKeepsTheGroupsAndNotTheirEditing() throws {
        let live = try state(#","conversation_groups":[{"tag":"a","color":"teal"}],"conversation_groups_conditional":true"#)
        #expect(live.conversationGroupsConditional)
        let kept = try JSON.decoder.decode(APIClient.AssistantState.self, from: JSON.encoder.encode(live.strippingLiveFields()))
        #expect(kept.sidebarGroups == [ConversationGroup(tag: "a", color: "teal")] && !kept.conversationGroupsConditional)
    }

    /// A color this app does not know is kept as the hub said it: an edit is checked against the exact list. One odd entry,
    /// or a field that is no list at all, never drops the rest of the settings.
    @Test func anOddListKeepsTheSettings() throws {
        #expect(try state(#","conversation_groups":[{"tag":"a","color":"mauve"}]"#).sidebarGroups.first?.color == "mauve")
        let odd = try state(#","leaders":["d"],"conversation_groups":[{"tag":"a"},{"tag":"b","color":null}],"conversation_tag_filters":"x""#)
        #expect(odd.leaders == ["d"] && odd.sidebarGroups.map(\.tag) == ["a", "b"] && odd.conversationTagFilters == nil)
        #expect(try state(#","leaders":["d"],"conversation_groups":{}"#).leaders == ["d"])
    }

    /// Two tags the hub keeps apart stay two groups here, with two identities for the list.
    @Test func namesAreComparedAsTheHubDoes() {
        let one = ConversationGroup(tag: "Caf\u{e9}", color: "blue"), two = ConversationGroup(tag: "Cafe\u{301}", color: "blue")
        #expect(one.tag == two.tag && one != two)
        #expect(Set(ConversationGroups.split([], into: [one, two]).sections.map(\.id)).count == 2)
    }

    /// The groups are in Persona's chats as Forward To lists them too: a grouped chat is in no list below the groups.
    @Test func aGroupedChatIsListedOnce() throws {
        let c = try #require(try Self.cases().first { $0.name == "groups_split" })
        let chats = AssistantSidebarGroups.arrange(c.input.conversations, .init(groups: c.input.assistant.sidebarGroups))
        let ids = chats.groups.flatMap(\.sessions).map(\.sessionID) + (chats.sections.waiting + chats.sections.recent + chats.rest).map(\.sessionID)
        #expect(ids.sorted() == c.input.conversations.map(\.sessionID).sorted())
    }

    @Test func newColorsGoRoundAndGrayComesLast() {
        var groups: [ConversationGroup] = []
        for i in 0..<9 { groups.append(ConversationGroup(tag: "\(i)", color: ConversationGroups.nextColor(groups))) }
        #expect(groups.map(\.color) == ["blue", "green", "amber", "orange", "pink", "purple", "teal", "gray", "blue"])
    }

    /// Tags ride the session rows the hub pushes; none is no field, and an odd one never drops the chat.
    @Test func aRowCarriesItsTags() throws {
        func tags(_ field: String) throws -> [String]? {
            try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"m","session_id":"s"\#(field)}"#.utf8)).tags
        }
        #expect(try tags(#","tags":["旅行","家庭"]"#) == ["旅行", "家庭"])
        #expect(try tags("") == nil && tags(#","tags":"x""#) == nil)
    }

    /// A summary that does not name the tags leaves the chat in its group; `[]` takes the last one off, and a complete
    /// row is the whole truth (#38511; Android's `SummaryRowsTest`).
    @Test func aSummaryRowKeepsTagsItDoesNotName() throws {
        func row(_ fields: String) throws -> Session {
            try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"m","session_id":"s"\#(fields)}"#.utf8))
        }
        let old = try row(#","tags":["a","b"]"#)
        #expect(try row(#","waiting":false"#).preservingDetails(from: old).tags == ["a", "b"])
        #expect(try row(#","waiting":false,"tags":["c"]"#).preservingDetails(from: old).tags == ["c"])
        #expect(try row(#","waiting":false,"tags":[]"#).preservingDetails(from: old).tags == [])
        #expect(try row("").preservingDetails(from: old).tags == nil)
    }
}
