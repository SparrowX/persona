import struct MarkdownUI.Markdown
import struct MarkdownUI.MarkdownContent
import PersonaKit
import SwiftUI
import Testing
@testable import Persona

/// The space behind bold, code or a link that starts a line, as a chat draws it (`LineStartSpaces`).
@MainActor
struct LineStartSpacesLookTests {
    private struct Line: Equatable {
        var glyphs: Int
        var top: CGFloat
        var height: CGFloat
    }

    private final class Texts {
        var lines: [[Line]] = []
    }

    private struct Reader: TextRenderer {
        nonisolated(unsafe) let texts: Texts

        func draw(layout: Text.Layout, in context: inout GraphicsContext) {
            texts.lines.append(layout.map { line in
                Line(glyphs: line.reduce(0) { $0 + $1.count }, top: line.typographicBounds.rect.minY, height: line.typographicBounds.rect.height)
            })
            for line in layout { context.draw(line) }
        }
    }

    /// The lines of each text of a reply as it is drawn.
    private func drawn(_ content: MarkdownContent) -> [[Line]] {
        let texts = Texts()
        let renderer = ImageRenderer(content: Markdown(content).markdownTheme(.persona).markdownSoftBreakMode(.lineBreak)
            .textRenderer(Reader(texts: texts)).frame(width: 600))
        #expect(renderer.uiImage != nil)
        return texts.lines
    }

    /// In a paragraph, an item, a quote and a table's cell. No line is added, and each is where and as high as it was, so that
    /// the words selected in place still lie on the words drawn (`ReplyText`, which never lost the space).
    @Test(arguments: [
        ("one\n**Check** landscape\n`make` runs", ["one", "Check landscape", "make runs"]),
        ("- one\n  **Check** landscape", ["one", "Check landscape"]),
        ("> one\n> [Check](https://example.com) landscape", ["one", "Check landscape"]),
        ("| a |\n| --- |\n| one<br>**Check** landscape |", ["one", "Check landscape"]),
    ])
    func isDrawnOnTheSameLines(_ source: String, _ words: [String]) {
        let content = AssistantRowText(source).markdown, after = drawn(content), before = drawn(MarkdownContent(source))
        #expect(after.contains { $0.map(\.glyphs) == words.map(\.count) }, "\(after)")
        #expect(before.contains { $0.map(\.glyphs) != words.map(\.count) && $0.count == words.count }, "MarkdownUI keeps it now: this can go")
        #expect(after.map { $0.map(\.top) } == before.map { $0.map(\.top) })
        #expect(after.map { $0.map(\.height) } == before.map { $0.map(\.height) })
    }

    /// The words a tap looks up are the ones drawn, and the selected ones the ones written.
    @Test func isInTheWordsLookedUpAndSelected() {
        let source = "one\n**Check** landscape"
        #expect(DrawnWords.of(AssistantRowText(source).markdown).text == "one\nCheck landscape")
        let look = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .large))
        #expect(ReplyText.copyText(ReplyText.attributed(source, look: look, width: 360)) == "one\nCheck landscape")
    }

    /// Its blocks are parsed one by one while a reply streams in, and all at once when it is done: no word changes then.
    @Test func readsTheSameOnceTheReplyIsDone() {
        let reply = "Two parts\n**Check** the page\n\n```html\n<!-- header -->\n```\n\nThen\n**Run** it", blocks = StreamChunks.split(reply)
        for texts in [drawn(AssistantRowText(reply).markdown), (blocks.done + [blocks.tail]).flatMap { drawn(MarkdownMemo.lines($0)) }] {
            let lines = texts.map { $0.map(\.glyphs) }
            #expect(lines.contains(["Two parts", "Check the page"].map(\.count)) && lines.contains(["Then", "Run it"].map(\.count)), "\(lines)")
        }
    }

    /// While a reply streams in, a line drawn whole stays as it is through every letter of the next, half a "**" too.
    @Test(arguments: ["Two things\n**Check** landscape\n`make` runs", "- one\n  **Check** landscape\n  *so* on", "> said\n> **Check** landscape\n> [a](https://example.com) b"])
    func aLineStaysAsItIsWhileTheNextIsWritten(_ reply: String) {
        var whole: [Int] = []
        for n in 1...reply.count {
            let lines = drawn(StreamTail.content(String(reply.prefix(n)))).map { $0.map(\.glyphs) }.max { $0.count < $1.count } ?? []
            #expect(lines.starts(with: whole), "\(reply.prefix(n).debugDescription): \(whole) → \(lines)")
            whole = lines.dropLast()
        }
        #expect(whole.count == 2)
    }
}
