import CoreGraphics
import Foundation
import Testing
@testable import Persona

struct AttachLayoutTests {
    @MainActor @Test func theTwoTabsStartWithMediaAndFiles() {
        #expect(AttachTab.allCases == [.media, .context])
        #expect(AttachTab.allCases.map(\.accessibilityID) == ["attach-tab-media", "attach-tab-context"])
        #expect(AttachLayout.barWidth(width: 402) == 240)
        #expect(AttachLayout.barWidth(width: 200) == 156)
        #expect(AttachLayout.barWidth(width: 0) == 0)
    }

    @MainActor @Test func theContextCardCombinesMentionsAndAllThreePickers() {
        let actions = AttachContextAction.all(in: nil)
        #expect(actions == [.mention, .pick(.knowledge), .pick(.todo), .pick(.inbox)])
        #expect(actions.map(\.id) == [
            "composer-menu-mention", "attach-context-knowledge", "attach-context-todo", "attach-context-inbox",
        ])
        let menu = AttachMenuSection.common(camera: nil, mention: { _ in }, context: { _ in })
        #expect(menu.flatMap(\.rows).map(\.id) == actions.map(\.id))
    }

    @Test func initialWidthUsesTheSafeAreaWhenAvailable() {
        #expect(AttachLayout.initialWidth(safeWidth: 402, boundsWidth: 402) == 402)
        #expect(AttachLayout.initialWidth(safeWidth: 720, boundsWidth: 800) == 720)
        #expect(AttachLayout.initialWidth(safeWidth: 0, boundsWidth: 402) == 402)
        #expect(AttachLayout.initialWidth(safeWidth: 0, boundsWidth: 0) == 0)
        #expect(AttachLayout.initialWidth(safeWidth: -1, boundsWidth: -1) == 0)
    }

    @Test func reopeningPreservesAnAccurateSheetWidthUnlessTheWindowChangesOrTheSheetNoLongerFits() {
        #expect(AttachLayout.reopenWidth(current: 0, lastSeed: 0, nextSeed: 402) == 402)
        #expect(AttachLayout.reopenWidth(current: 0, lastSeed: 402, nextSeed: 402) == 402)
        #expect(AttachLayout.reopenWidth(current: 402, lastSeed: 402, nextSeed: 402) == nil)
        #expect(AttachLayout.reopenWidth(current: 540, lastSeed: 800, nextSeed: 800) == nil)
        #expect(AttachLayout.reopenWidth(current: 800, lastSeed: 800, nextSeed: 402) == 402)
        #expect(AttachLayout.reopenWidth(current: 402, lastSeed: 402, nextSeed: 800) == 800)
        #expect(AttachLayout.reopenWidth(current: 800, lastSeed: 402, nextSeed: 402) == 402)
        #expect(AttachLayout.reopenWidth(current: 402, lastSeed: 402, nextSeed: 0) == nil)
    }

    @Test func theFixedGridCannotWidenTheMeasuredSheet() throws {
        let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let source = try String(contentsOf: apple.appending(path: "Persona/Views/Chat/AttachSheet.swift"), encoding: .utf8)
        let code = source.split(whereSeparator: \.isWhitespace).joined(separator: " ")
        let bounds = "minWidth: .zero, maxWidth: .infinity"
        let pageFrame = ".frame(\(bounds), maxHeight: .infinity, alignment: .top)"
        let frame = ".frame(\(bounds))"
        #expect(code.contains("bar(width: layoutWidth) } \(pageFrame) .background(surface.ignoresSafeArea()) .onGeometryChange"))
        #expect(code.contains("\(pageFrame) } @ViewBuilder private func photos("))
        #expect(code.contains("\(frame) .animation(reduceMotion ? nil : Theme.Motion.attachBarSwap"))
        #expect(code.contains("} \(frame) } \(frame) .id(state.gridGeneration)"))
        #expect(code.contains("let layoutWidth = state.layoutWidth"))
        #expect(!code.contains("@State private var width:"))
        #expect(!code.contains("state.initialWidth"))
    }

    /// Three equal square columns that fit the width, on the pixel (#4312): the camera's cell is one of them.
    @Test func theGridsCellsAreEqualAndFit() {
        #expect(AttachLayout.cell(width: 0) == 0)
        #expect(AttachLayout.cell(width: -1) == 0)
        #expect(AttachLayout.cell(width: 1) == 0)
        #expect(AttachLayout.cell(width: 402, columns: 0) == 0)
        #expect(AttachLayout.cell(width: 402, scale: 0) == 0)
        #expect(AttachLayout.cell(width: 402) == 400.0 / 3)
        for width in [320.0, 375, 390, 393, 402, 430, 440] as [CGFloat] {
            let cell = AttachLayout.cell(width: width)
            let row = cell * CGFloat(Theme.Attach.columns) + Theme.Attach.gridSpacing * CGFloat(Theme.Attach.columns - 1)
            #expect(row <= width, "a row is wider than \(width)")
            #expect(width - row < 1, "a row leaves a gap at \(width)")
            #expect((cell * 3).rounded() == cell * 3, "the cell is off the pixel at \(width)")
            let twice = AttachLayout.cell(width: width, scale: 2)
            #expect((twice * 2).rounded() == twice * 2, "the cell is off a 2x pixel at \(width)")
        }
    }
}
