import Foundation
import Observation
import Testing
@testable import Persona
import PersonaWire

/// `TodoStore.supersededFailedStarts(now:)` (#40471): worked out once per list and views, and while no put-off date passes,
/// and always the set `TodoTriageLogic.supersededFailedStarts` works out each time.
@MainActor
struct TodoSupersededMemoTests {
    private let now = ISO8601DateFormatter().date(from: "2026-11-10T12:00:00Z")!
    private let api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t"))

    private func ago(_ minutes: Double) -> Date { now.addingTimeInterval(-minutes * 60) }

    private func todo(_ id: String, _ title: String, done: Double? = nil, failed: Bool = false, until: Double? = nil) -> TodoItem {
        var t = TodoItem(id: id, title: title, doneAt: done.map(ago), createdAt: ago(300), updatedAt: ago(done ?? 2), origin: "conv")
        if failed { t.startError = "computer offline" }
        t.somedayUntil = until.map { now.addingTimeInterval($0 * 60) }
        return t
    }

    /// Failed starts, what covers them (open, finished, put off until a date that passes during the test, the hub's view),
    /// what never does, and many unrelated to-dos.
    private func rows() -> [TodoItem] {
        [
            todo("f-index", "Rebuild search index", done: 1, failed: true),
            todo("later-index", "Rebuild search index", until: 60),
            todo("f-notes", "Ship the release notes", done: 3, failed: true),
            todo("done-notes", "Ship the release notes", done: 2),
            todo("f-certs", "Rotate signing certs", done: 4, failed: true),
            todo("later-certs", "Rotate signing certs", until: 180),
            todo("f-window", "Deploy billing worker", failed: true),
            todo("f-alone", "Nothing covers this", done: 5, failed: true),
        ] + (0..<200).map { todo("t\($0)", "Unrelated \($0)", done: $0.isMultiple(of: 3) ? Double($0) : nil) }
    }

    private let supersededView = TodoSummary(
        phase: .done, section: .done, reason: .superseded,
        line: TodoLine(key: "superseded", args: ["todo_id": "outside", "todo_title": "Deploy billing worker v2"]), rank: 0)

    private func store(_ page: @escaping () -> TodosPage) -> TodoStore {
        TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {}, read: { _, _ in page() },
                  v1: .on(features: TodoFeatures()), pushes: .immediate)
    }

    @Test func theSetIsTheOneWorkedOutEachTimeAtEveryMoment() async {
        var page = TodosPage(list: rows())
        let store = store { page }
        defer { store.forget() }
        await store.refresh(api: api)
        // before, at and after each put-off date, forwards and back
        let minutes: [Double] = [-120, 0, 30, 59, 60, 61, 90, 179, 180, 181, 600, 0, 59.99, 60, -1, 240, 30]
        for m in minutes {
            let at = now.addingTimeInterval(m * 60)
            #expect(store.supersededFailedStarts(now: at)
                    == TodoTriageLogic.supersededFailedStarts(store.todos, now: at, views: store.views), "at \(m) minutes")
        }
        #expect(store.supersededFailedStarts(now: now) == ["f-notes"])
        #expect(store.supersededFailedStarts(now: now.addingTimeInterval(61 * 60)) == ["f-notes", "f-index"])
        #expect(store.supersededFailedStarts(now: now.addingTimeInterval(181 * 60)) == ["f-notes", "f-index", "f-certs"])

        // the hub's view marks one superseded: a change of views alone works the set out again
        page.views = ["f-window": supersededView]
        await store.refresh(api: api)
        #expect(store.views["f-window"] == supersededView)
        for m in minutes {
            let at = now.addingTimeInterval(m * 60)
            #expect(store.supersededFailedStarts(now: at)
                    == TodoTriageLogic.supersededFailedStarts(store.todos, now: at, views: store.views), "views changed, at \(m) minutes")
        }
        #expect(store.supersededFailedStarts(now: now) == ["f-notes", "f-window"])
    }

    @Test func theSameListPushedAHundredTimesIsWorkedOutOnceAndRedrawsNothing() async {
        var page = TodosPage(list: rows(), views: ["f-window": supersededView])
        let store = store { page }
        defer { store.forget() }
        await store.refresh(api: api)
        _ = store.supersededFailedStarts(now: now)
        #expect(store.supersededWorkedOut == 1)
        let revisions = (store.todosRevision, store.viewsRevision)

        let changed = Flag()
        withObservationTracking { _ = (store.todos, store.views) } onChange: { changed.set() }
        for i in 0..<100 {
            await store.refresh(api: api)
            // the moments a draw asks at move on, within the same stretch between put-off dates
            #expect(store.supersededFailedStarts(now: now.addingTimeInterval(Double(i))).contains("f-notes"))
        }
        #expect(store.supersededWorkedOut == 1, "the same list and views: nothing worked out again")
        // worked out later in a stretch, the set serves earlier moments of the same stretch too
        _ = store.supersededFailedStarts(now: now.addingTimeInterval(90 * 60))
        #expect(store.supersededWorkedOut == 2, "another stretch: worked out")
        #expect(store.supersededFailedStarts(now: now.addingTimeInterval(61 * 60)).contains("f-index"))
        #expect(store.supersededWorkedOut == 2, "an earlier moment of the same stretch: reused")
        #expect(store.todosRevision == revisions.0 && store.viewsRevision == revisions.1)
        #expect(!changed.value, "nothing a view reads changed")

        page.list?.append(todo("done-index", "Rebuild search index", done: 1))
        await store.refresh(api: api)
        #expect(store.supersededFailedStarts(now: now) == ["f-notes", "f-window", "f-index"])
        #expect(store.supersededWorkedOut == 3)
    }

    @Test func theTasksStoreAsksOnlyForAListWithEachTodoOnce() async {
        let once = TodoStore(cachedTodos: rows(), cacheWriter: nil, hubListChanged: {})
        #expect(TasksStore(todoStore: once).supersededFailedStarts(now: now) == ["f-notes"])
        var twice = rows()
        twice.append(todo("f-alone", "Rebuild search index", done: 1))
        let doubled = TodoStore(cachedTodos: twice, cacheWriter: nil, hubListChanged: {})
        #expect(!doubled.listsEachTodoOnce)
        #expect(TasksStore(todoStore: doubled).supersededFailedStarts(now: now) == nil, "the caller works it out from its own list")
    }
}

/// Set from an observation's change handler, read by the test.
private final class Flag: @unchecked Sendable {
    private let lock = NSLock()
    private var on = false
    func set() { lock.withLock { on = true } }
    var value: Bool { lock.withLock { on } }
}
