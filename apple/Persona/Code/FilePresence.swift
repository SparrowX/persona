import Foundation
import SwiftUI

/// Where the paths of a conversation are looked up: its machine and working directory (relative paths are in it).
nonisolated struct FileScope: Hashable, Sendable {
    /// The machine, in its group of hubs (docs/protocol/multi-hub.md).
    var machine: MachineRef
    var cwd: String
}

/// Which paths mentioned in conversations are there on their machine (docs/apple/ios.md「File viewer」), so only those are
/// linked: a message may name another machine's file (the hub's ~/.persona/…), or one since deleted, and tapping it
/// only said it could not be opened. Asked in batches (GET /api/v1/machines/{mid}/stat) a moment after rows appear,
/// remembered per machine + directory + path. Until the answer comes, and when none can come (a node from before
/// the endpoint, no network), a path is plain text: better unlinked than a link that fails.
@MainActor @Observable
final class FilePresence {
    enum Kind: String, Decodable, Sendable { case file, dir, denied, missing }

    private struct Key: Hashable {
        var scope: FileScope
        var path: String
    }

    private struct Entry {
        var kind: Kind?
        var at: Date
    }

    /// A chat's list, while it is there.
    private struct Place { weak var pin: ChatPin? }

    /// What of an answer waits, and for which chats. With none of them left it is drawn like any other.
    private struct Held {
        var chats: [Place]
        /// The answer that takes a link's name away again; nil: the one known, whose name is not drawn yet.
        var later: Entry?

        var waits: Bool { chats.contains { $0.pin != nil } }
    }

    /// How a path is drawn: as it was written, as its file's name with an icon, or as written with an icon.
    private enum Look {
        case plain, name, icon

        init(_ kind: Kind?) {
            switch kind {
            case .file: self = .name
            case .dir, .denied: self = .icon
            case .missing, nil: self = .plain
            }
        }
    }

    /// The time, for how long an answer holds (tests move it).
    @ObservationIgnored var clock: () -> Date = { .now }

    private var known: [Key: Entry] = [:]
    /// Paths whose answer came while a chat that draws them was read above its newest end (`settled`).
    private var held: [Key: Held] = [:]
    /// The chats each path is drawn in.
    @ObservationIgnored private var drawn: [Key: [Place]] = [:]
    @ObservationIgnored private var waiting: [FileScope: Set<String>] = [:]
    /// The scopes whose rows wait for an answer now (`asking`).
    @ObservationIgnored private var underway: [FileScope] = []
    /// The one question about messages not drawn yet (`askAhead`), and when a scope that did not answer may be asked again.
    @ObservationIgnored private var ahead: Task<Void, Never>?
    @ObservationIgnored private var aheadAgain: [FileScope: Date] = [:]
    /// Whom to ask about each scope: its group's hub.
    @ObservationIgnored private var clients: [FileScope: APIClient] = [:]
    @ObservationIgnored private var flushing: Task<Void, Never>?
    /// How many times each group's socket connected: a question that fails after a reconnect it started before is
    /// not remembered (the hub is back).
    @ObservationIgnored private var connects: [String: Int] = [:]

    /// How long an answer holds: a file that is there stays linked a while; a missing one may be written soon (the
    /// agent says it will), so it is asked again sooner; no answer at all, sooner still.
    static func lifetime(_ kind: Kind?) -> TimeInterval {
        switch kind {
        case .file, .dir, .denied: 30 * 60
        case .missing: 2 * 60
        case nil: 60
        }
    }

    /// What is known of a path; nil while unknown.
    func kind(_ path: String, in scope: FileScope) -> Kind? {
        entry(Key(scope: scope, path: path))?.kind
    }

    /// The answer that holds: the one that waited, once nothing it waited for is left.
    private func entry(_ key: Key) -> Entry? {
        if let held = held[key], let later = held.later, !held.waits { return later }
        return known[key]
    }

    /// Whether a path is one to link: there as a file or a directory, or in a folder macOS keeps from personad (opening
    /// it says what to do).
    func linkable(_ path: String, in scope: FileScope) -> Bool {
        switch kind(path, in: scope) {
        case .file, .dir, .denied: true
        default: false
        }
    }

    /// Whether what a path's answer changes in the layout is drawn: its name in place of the path, its icon, its chip under
    /// the message. A row already on screen in a chat scrolled away from its newest end becomes a link at once, which moves
    /// nothing; the rest waits until the chat is back there, where the list keeps its end in place, so that no line moves
    /// under the reader (#40074). Drawn first with the answer known, a row has it all. `pin`: the chat's; nil (a lifted
    /// copy, the selection over it) draws what the chat does.
    func settled(_ path: String, in scope: FileScope, on pin: ChatPin?) -> Bool {
        guard let held = held[Key(scope: scope, path: path)], held.later == nil, held.waits else { return true }
        return pin != nil && !held.chats.contains { $0.pin === pin }
    }

    /// Whether a path has its own chip, card or picture under the message: it is there, and that moves no line being read.
    func shows(_ path: String, in scope: FileScope, on pin: ChatPin?) -> Bool {
        linkable(path, in: scope) && settled(path, in: scope, on: pin)
    }

    /// Asks once about the paths of messages not drawn yet, the newest first, so that most rows are drawn with their files'
    /// names the first time. Only a convenience: one request, only paths nothing is known of, and when the computer does not
    /// answer within `aheadWait` it is dropped, nothing remembered or asked again for a while. The rows ask for themselves.
    func askAhead(_ paths: [String], in scope: FileScope, api: APIClient?) {
        guard let api, !api.config.isDemo, ahead == nil, clock() >= aheadAgain[scope] ?? .distantPast else { return }
        var room = Self.aheadBytes
        let new = paths.filter { entry(Key(scope: scope, path: $0)) == nil }.prefix(Self.aheadMost).prefix { path in
            room -= path.utf8.reduce(1) { $0 + ($1 < 0x80 ? 1 : 3) }
            return room >= 0
        }
        guard !new.isEmpty else { return }
        ahead = Task { [weak self] in
            let answers = await Self.answers(within: Self.aheadWait) { try await api.stat(machine: scope.machine.id, paths: Array(new), cwd: scope.cwd) }
            guard let self else { return }
            ahead = nil
            let now = clock()
            guard let answers else {
                aheadAgain[scope] = now.addingTimeInterval(Self.lifetime(nil))
                return
            }
            // Only what is there: a node out of time for so many says `missing` too. And a row may have asked meanwhile.
            take(new.compactMap { p in
                let key = Key(scope: scope, path: p)
                guard let kind = answers[p], kind != .missing, self.known[key] == nil else { return nil }
                return (key, Entry(kind: kind, at: now))
            })
        }
    }

    /// The most paths of one `askAhead`, what a node takes in one question, and about how long its address may get.
    nonisolated static let aheadMost = 200
    private static let aheadBytes = 16_000
    static let aheadWait: Duration = .seconds(5)

    private static func answers(within limit: Duration, _ ask: @escaping @Sendable () async throws -> [String: Kind]) async -> [String: Kind]? {
        await withTaskGroup(of: [String: Kind]?.self) { group in
            group.addTask { try? await ask() }
            group.addTask {
                try? await Task.sleep(for: limit)
                return nil
            }
            let first = await group.next() ?? nil
            group.cancelAll()
            return first
        }
    }

    /// Asks about the paths not known (or known too long ago), together with whatever else rows ask for in the
    /// next moment. `pin`: the chat that draws them.
    func ask(_ paths: [String], in scope: FileScope, api: APIClient?, on pin: ChatPin? = nil) {
        if let pin {
            for p in paths {
                let key = Key(scope: scope, path: p), chats = drawn[key]?.filter { $0.pin != nil } ?? []
                if !chats.contains(where: { $0.pin === pin }) { drawn[key] = chats + [Place(pin: pin)] }
            }
        }
        guard let api, !api.config.isDemo else { return }
        let now = clock()
        let stale = paths.filter { p in
            guard let e = entry(Key(scope: scope, path: p)) else { return true }
            return now.timeIntervalSince(e.at) > Self.lifetime(e.kind)
        }
        guard !stale.isEmpty else { return }
        waiting[scope, default: []].formUnion(stale)
        clients[scope] = api
        guard flushing == nil else { return }
        flushing = Task { [weak self] in
            try? await Task.sleep(for: .milliseconds(150))
            await self?.flush()
        }
    }

    /// Whether rows of `scope` have asked and wait for the answer.
    func asking(in scope: FileScope) -> Bool { waiting[scope] != nil || underway.contains(scope) }

    private func flush() async {
        let batches = waiting
        underway += batches.keys
        defer { for scope in batches.keys { if let n = underway.firstIndex(of: scope) { underway.remove(at: n) } } }
        let clients = clients
        waiting = [:]
        self.clients = [:]
        flushing = nil
        for (scope, paths) in batches {
            guard let api = clients[scope] else { continue }
            let list = Array(paths)
            for start in stride(from: 0, to: list.count, by: 50) {
                let chunk = Array(list[start..<min(list.count, start + 50)])
                let connect = connects[scope.machine.group, default: 0]
                let answers = try? await api.stat(machine: scope.machine.id, paths: chunk, cwd: scope.cwd)
                // Failed across a reconnect: nothing is remembered, so the paths are asked again as their rows appear.
                if answers == nil, connects[scope.machine.group, default: 0] != connect { continue }
                let now = clock()
                take(chunk.map { p in
                    (Key(scope: scope, path: p), Entry(kind: answers?[p] ?? (answers == nil ? nil : .missing), at: now))
                })
            }
        }
    }

    private func take(_ answers: [(key: Key, entry: Entry)]) {
        var known = known, held = held
        var chats: [ChatPin] = []
        for (key, entry) in answers {
            let waits = held[key].map { $0.later == nil && $0.waits } ?? false
            if waits, Look(entry.kind) == Look(known[key]?.kind) { // the same again: whoever waits goes on, whoever draws it too
                known[key] = entry
                continue
            }
            let shown = waits ? .plain : Look(self.entry(key)?.kind)
            let reading = Look(entry.kind) == shown ? [] : (drawn[key] ?? []).compactMap(\.pin).filter(\.movesReader)
            if reading.isEmpty {
                known[key] = entry
                held[key] = nil
            } else {
                if shown == .plain {
                    known[key] = entry
                    held[key] = Held(chats: reading.map { Place(pin: $0) })
                } else {
                    known[key] = Entry(kind: self.entry(key)?.kind, at: entry.at)
                    held[key] = Held(chats: reading.map { Place(pin: $0) }, later: entry)
                }
                for pin in reading where !chats.contains(where: { $0 === pin }) { chats.append(pin) }
            }
        }
        self.known = known
        if !held.isEmpty || !self.held.isEmpty { self.held = held }
        for pin in chats {
            pin.whenAtNewest { [weak self, weak pin] in self?.settle(pin) }
        }
    }

    /// The chat is back at its newest end: what waited for it alone is drawn.
    private func settle(_ pin: ChatPin?) {
        var known = known, held = held
        for (key, one) in self.held {
            let chats = one.chats.filter { $0.pin != nil && $0.pin !== pin }
            if !chats.isEmpty { held[key]?.chats = chats; continue }
            if let later = one.later { known[key] = later }
            held[key] = nil
        }
        self.known = known
        self.held = held
    }

    /// A group's socket connected (again): the hub is back, so paths with no answer are asked again as their rows
    /// appear instead of staying plain text for up to `lifetime(nil)`.
    func reconnected(group: String) {
        connects[group, default: 0] += 1
        // Only assigned when something goes: `known` is observed, and every chat row reads it.
        // A name that waits to go because nothing answered stays: the hub is back.
        for (key, one) in held where key.scope.machine.group == group && one.later != nil && one.later?.kind == nil { held[key] = nil }
        let kept = known.filter { $0.key.scope.machine.group != group || $0.value.kind != nil }
        if kept.count != known.count { known = kept }
    }

    #if DEBUG
    /// Tests: what the cache holds for a path.
    func remembered(_ path: String, in scope: FileScope) -> (kind: Kind?, at: Date)? {
        known[Key(scope: scope, path: path)].map { ($0.kind, $0.at) }
    }
    #endif
}

nonisolated extension APIClient {
    /// GET /api/v1/machines/{mid}/stat: path → file / dir / denied / missing on that machine.
    func stat(machine: String, paths: [String], cwd: String) async throws -> [String: FilePresence.Kind] {
        struct Answer: Decodable {
            struct Stat: Decodable { var path: String; var kind: String }
            var stats: [Stat]
        }
        // One `paths` value, a path a line (the client's query is a dictionary; the hub also takes path=…&path=…).
        let data = try await request("GET", "/api/v1/machines/\(machine)/stat", query: ["paths": paths.joined(separator: "\n"), "cwd": cwd])
        let answer = try JSONDecoder().decode(Answer.self, from: data)
        var out: [String: FilePresence.Kind] = [:]
        for s in answer.stats { out[s.path] = FilePresence.Kind(rawValue: s.kind) ?? .missing }
        return out
    }
}

extension EnvironmentValues {
    /// The conversation's machine and directory, for linking the paths it mentions (set by ChatView).
    @Entry var fileScope: FileScope? = nil
}
