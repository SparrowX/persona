import Foundation
import Testing

@testable import Persona
import PersonaWire

/// The Thinking Effort section of `SessionModesMenu` shows exactly one status row (#41314 follow-up): a pending or
/// failed effort change, or the stopped session's next-start note, never the same change row twice.
struct SessionModesEffortStatusTests {
    /// A stopped Claude Code terminal session that can edit its modes (#28681).
    private let stoppedCaps = #","capabilities":{"read":true,"terminal":true},"read_only_reason":"stopped""#

    /// The Apple source tree next to the test target (`apple/PersonaTests` -> `apple`).
    private func code(_ relativePath: String) throws -> String {
        let apple = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        return try String(contentsOf: apple.appending(path: relativePath), encoding: .utf8)
    }

    private func session(
        status: String = "offline",
        state: String = "offline",
        agent: String = "claude",
        surface: String = "cli",
        extra: String = ""
    ) throws -> Session {
        let json = """
        {"machine_id":"m","session_id":"s1","title":"Tidy the notes","cwd":"/tmp/p","launcher":"\(agent)",\
        "status":"\(status)","state":"\(state)","agent":"\(agent)","agent_surface":"\(surface)"\(extra)}
        """
        return try JSON.decoder.decode(Session.self, from: Data(json.utf8))
    }

    // MARK: The single status row chosen for the section

    @Test func pendingEffortWinsOverTheNextStartNoteOnAStoppedSession() throws {
        let row = try session(extra: stoppedCaps + #","pending_effort":"max""#)
        #expect(row.canEditStoppedClaudeModes)
        let change = try #require(SessionModes.effortChange(row))
        #expect(SessionModes.effortStatus(row) == .change(change))
    }

    @Test func failedEffortChangeIsStillTheChangeRow() throws {
        let row = try session(extra: stoppedCaps + #","pending_effort":"high","effort_change_failed":true"#)
        let expected = try #require(SessionModes.effortChange(row))
        #expect(expected.failed)
        #expect(SessionModes.effortStatus(row) == .change(expected))
    }

    @Test func stoppedSessionWithoutPendingEffortShowsTheNextStartNote() throws {
        let row = try session(extra: stoppedCaps)
        #expect(SessionModes.effortStatus(row) == .nextStartNote)
    }

    @Test func runningSessionWithoutPendingEffortShowsNoStatusRow() throws {
        let row = try session(
            status: "working",
            state: "working",
            extra: #","pane_id":"p1","model":"opus","effort":"high","permission_mode":"acceptEdits""#
        )
        #expect(SessionModes.effortChange(row) == nil)
        #expect(SessionModes.effortStatus(row) == nil)
    }

    // MARK: The menu renders that one row once

    /// `SessionModesMenu` is the input-box mode menu; `SessionModeBar` (the composer chip menu) is a separate view and
    /// is intentionally excluded. Within the menu struct, the effort-change `Label` is the section's status row and
    /// may appear once per render.
    @Test func theThinkingEffortSectionDrawsTheChangeRowOnce() throws {
        let source = try code("Persona/Views/Chat/SessionModes.swift")
        let menuStart = try #require(source.range(of: "struct SessionModesMenu"))
        let menuEnd = try #require(
            source.range(of: "\nstruct QueuedModelKeep", range: menuStart.upperBound..<source.endIndex)
        )
        let menu = String(source[menuStart.lowerBound..<menuEnd.lowerBound])
        let sectionStart = try #require(menu.range(of: "Section(\"Thinking Effort\")"))
        let section = String(menu[sectionStart.lowerBound...])

        let renderedChangeRows = section
            .components(separatedBy: "Label(effortChange.spoken, systemImage: effortChange.symbol)")
            .count - 1
        #expect(renderedChangeRows == 1, "the effort-change status row must render exactly once")

        let nextStartRows = section.components(separatedBy: "Text(SessionModes.nextStartNote)").count - 1
        #expect(nextStartRows == 1, "the stopped-session next-start note renders exactly once")
    }
}
