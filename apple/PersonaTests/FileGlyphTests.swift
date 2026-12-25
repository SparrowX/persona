import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// A file's icon and color by its name (`FileGlyph`): the list of extensions the web has too (`spec/fixtures/file-kinds`),
/// and colors that read as an icon wherever the app draws one.
@MainActor
struct FileGlyphTests {
    private struct Fixture: Decodable {
        struct Kind: Decodable {
            var kind: String
            var color: String?
            var extensions: [String]
        }
        var kinds: [Kind]
        var other: [String]
    }

    /// The list's named colors, as the app has them.
    private static let colors: [String: Color] = [
        "red": Theme.Hue.red, "indigo": Theme.Hue.document, "orange": Theme.Hue.orange, "green": Theme.Hue.green,
        "teal": Theme.Hue.teal, "purple": Theme.Hue.purple, "pink": Theme.Hue.pink,
    ]

    private static func fixture() throws -> Fixture {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: root.appending(path: "spec/fixtures/file-kinds/kinds.json")))
    }

    @Test func everyExtensionHasItsKind() throws {
        let fixture = try Self.fixture()
        #expect(fixture.kinds.count == FileGlyph.allCases.count - 1) // every kind but `other`
        for row in fixture.kinds {
            for ext in row.extensions {
                for path in ["a.\(ext)", "/work/复习 资料.\(ext.uppercased())"] {
                    #expect(String(describing: FileGlyph(path)) == row.kind, "\(path)")
                }
            }
            let glyph = try #require(row.extensions.first.map { FileGlyph("a.\($0)") })
            #expect(glyph.tint == (try row.color.map { try #require(Self.colors[$0], "\($0)") }), "\(row.kind)")
        }
        #expect(Set(FileGlyph.byExtension.keys) == Set(fixture.kinds.flatMap(\.extensions))) // the web's has no other either
        for name in fixture.other { #expect(FileGlyph(name) == .other, "\(name)") }
    }

    @Test func aFileTheAppDoesNotKnowIsPlain() {
        #expect(FileViewer.symbol(for: "/work/invite.ics") == Theme.Icon.file)
        #expect(FileViewer.symbol(for: "/work/notes/") == Theme.Icon.folder)
        #expect(FileGlyph("/work/old.pdf/") == .other) // a folder, so not red
        #expect(FileViewer.symbol(for: "/work/app.swift") == Theme.Icon.code)
    }

    @Test func coloredKindsDifferInShapeToo() {
        let colored = FileGlyph.allCases.filter { $0.tint != nil }
        #expect(colored.count == 7)
        #expect(Set(colored.map(\.symbol)).count == colored.count)
    }

    /// A page or a sheet, in light and dark.
    private static let looks: [(String, UITraitCollection)] = [("light", .light), ("dark", .dark)].flatMap { (look: (String, UIUserInterfaceStyle)) in
        [("", UIUserInterfaceLevel.base), (" sheet", .elevated)].map { level in
            (look.0 + level.0, UITraitCollection { $0.userInterfaceStyle = look.1; $0.userInterfaceLevel = level.1 })
        }
    }

    /// 3:1 as an icon on every page and grouped page, their cards, and a sheet's.
    @Test func everyColorReadsOnEveryBackground() {
        let grounds: [UIColor] = [.systemBackground, .systemGroupedBackground, .secondarySystemBackground, .secondarySystemGroupedBackground, .tertiarySystemBackground]
        for (look, traits) in Self.looks {
            for glyph in FileGlyph.allCases {
                guard let tint = glyph.tint else { continue }
                for (i, ground) in grounds.enumerated() where !(traits.userInterfaceLevel == .elevated && i > 3) { // nothing sits that high
                    let ground = ground.resolvedColor(with: traits)
                    #expect(StyleSpecTests.contrast(tint, Color(uiColor: ground), traits.userInterfaceStyle) >= 3, "\(glyph) \(look) ground \(i)")
                }
            }
        }
    }

    /// 3:1 on the tile a sent file's card has: 14% of the icon's own color, over the card's fill, over a page or a sheet.
    @Test func everyColorReadsOnItsOwnTile() {
        for (look, traits) in Self.looks {
            let card = Self.over(UIColor(Theme.Fill.well).resolvedColor(with: traits), UIColor.systemBackground.resolvedColor(with: traits))
            for glyph in FileGlyph.allCases {
                guard let tint = glyph.tint else { continue }
                let tile = Self.over(UIColor(tint).resolvedColor(with: traits).withAlphaComponent(0.14), card)
                #expect(StyleSpecTests.contrast(tint, Color(uiColor: tile), traits.userInterfaceStyle) >= 3, "\(glyph) \(look)")
            }
        }
    }

    /// `top`, with its opacity, laid over `under`.
    private static func over(_ top: UIColor, _ under: UIColor) -> UIColor {
        func parts(_ c: UIColor) -> [CGFloat] {
            var r: CGFloat = 0, g: CGFloat = 0, b: CGFloat = 0, a: CGFloat = 0
            c.getRed(&r, green: &g, blue: &b, alpha: &a)
            return [r, g, b, a]
        }
        let a = parts(top), b = parts(under)
        let c = (0..<3).map { a[$0] * a[3] + b[$0] * (1 - a[3]) }
        return UIColor(red: c[0], green: c[1], blue: c[2], alpha: 1)
    }
}
