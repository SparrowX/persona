import Foundation
import Testing
@testable import Persona
import PersonaWire

/// `TasksStore.taskAgents()` (#40471): the widget snapshot's `isTask` for every row from one set gathered per to-do list,
/// the same answer as `task(of:) != nil`, which scans every to-do for each key.
@MainActor
struct TaskAgentsTests {
    private let now = ISO8601DateFormatter().date(from: "2026-11-10T12:00:00Z")!

    private func agent(_ machine: String, _ session: String, released: Bool = false) -> TodoItem.Agent {
        TodoItem.Agent(machineID: machine, sessionID: session, releasedAt: released ? now : nil, linkedAt: now)
    }

    /// Open tasks, finished ones, a to-do nobody's conversation made, released agents, an agent on two tasks, and many
    /// tasks besides.
    private func rows() -> [TodoItem] {
        var out = [
            TodoItem(id: "open", title: "Open", origin: "conv", agents: [agent("m1", "a"), agent("m1", "b", released: true)]),
            TodoItem(id: "done", title: "Done", doneAt: now, origin: "conv", agents: [agent("m1", "c")]),
            TodoItem(id: "mine", title: "Mine", origin: nil, agents: [agent("m2", "d")]),
            TodoItem(id: "shared-1", title: "Shared", origin: "conv", agents: [agent("m2", "e")]),
            TodoItem(id: "shared-2", title: "Shared too", doneAt: now, origin: "conv", agents: [agent("m2", "e")]),
            TodoItem(id: "released", title: "Released", origin: "conv", agents: [agent("m3", "f", released: true)]),
            // a failure clock in `doneAt` with an earlier round surviving: not done (`effectiveDoneAt` is nil)
            TodoItem(id: "follow-up", title: "Follow-up", doneAt: now, origin: "conv", startError: "launcher_missing",
                     agents: [agent("m5", "h")]),
            // an empty origin is still a conversation's (`task(of:)` asks `origin != nil`)
            TodoItem(id: "blank-origin", title: "Blank origin", origin: "", agents: [agent("m6", "i")]),
        ]
        out += (0..<300).map { i in
            TodoItem(id: "t\(i)", title: "Task \(i)", doneAt: i.isMultiple(of: 4) ? now : nil, origin: i.isMultiple(of: 5) ? nil : "conv",
                     agents: [agent("m\(i % 7)", "s\(i)", released: i.isMultiple(of: 6))])
        }
        return out
    }

    private func keys(_ rows: [TodoItem], group: String) -> [SessionKey] {
        rows.flatMap(\.agents).map { SessionKey(group: group, machineID: $0.machineID, sessionID: $0.sessionID) }
            + [SessionKey(group: group, machineID: "m1", sessionID: "nobody"), SessionKey(group: group, machineID: "m9", sessionID: "a")]
    }

    @Test func eachKeyIsATaskAgentExactlyWhenTaskOfFindsItsTask() {
        let list = rows()
        let store = TasksStore(todoStore: TodoStore(cachedTodos: list, cacheWriter: nil, hubListChanged: {}))
        let agents = store.taskAgents()
        let group = AppModel.shared.hub?.group ?? ""
        for key in keys(list, group: group) + keys(list, group: group + "-another") {
            #expect(agents.contains(key) == (store.task(of: key) != nil), "\(key)")
        }
        #expect(agents.contains(SessionKey(group: group, machineID: "m1", sessionID: "a")))
        #expect(!agents.contains(SessionKey(group: group, machineID: "m1", sessionID: "b")), "released")
        #expect(!agents.contains(SessionKey(group: group, machineID: "m1", sessionID: "c")), "its task is done")
        #expect(!agents.contains(SessionKey(group: group, machineID: "m2", sessionID: "d")), "the owner's own to-do")
        #expect(agents.contains(SessionKey(group: group, machineID: "m2", sessionID: "e")), "an open task among two")
        #expect(agents.contains(SessionKey(group: group, machineID: "m5", sessionID: "h")), "a failed later round leaves it open")
        #expect(agents.contains(SessionKey(group: group, machineID: "m6", sessionID: "i")), "an empty origin")
    }

    @Test func theSameListAskedAHundredTimesIsGatheredOnce() async {
        let page = PageBox(TodosPage(list: rows()))
        let todoStore = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {}, read: { _, _ in page.value },
                                  v1: .on(features: TodoFeatures()), pushes: .immediate)
        defer { todoStore.forget() }
        let api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t"))
        let store = TasksStore(todoStore: todoStore)
        await todoStore.refresh(api: api)
        let first = store.taskAgents().keys
        for _ in 0..<100 {
            await todoStore.refresh(api: api)
            #expect(store.taskAgents().keys == first)
        }
        #expect(store.taskAgentsGathered == 1, "the same list: gathered once")

        page.value.list?.append(TodoItem(id: "new", title: "New", origin: "conv", agents: [agent("m4", "g")]))
        await todoStore.refresh(api: api)
        let group = AppModel.shared.hub?.group ?? ""
        #expect(store.taskAgents().contains(SessionKey(group: group, machineID: "m4", sessionID: "g")))
        #expect(store.taskAgentsGathered == 2)
    }
}

/// What the fake hub answers next; changed by the test between reads.
@MainActor
private final class PageBox {
    var value: TodosPage
    init(_ value: TodosPage) { self.value = value }
}
