import struct MarkdownUI.Markdown
import struct MarkdownUI.MarkdownContent
import PersonaKit
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// A linked file in the words of a message: its name with its icon before it, and its whole path on a long press (#40074).
@MainActor
struct InlineFileIconsTests {
    private static func content(_ source: String, names: [String: String] = [:]) -> MarkdownContent {
        MarkdownContent(PathMarkdown(source).linked(plainCode: true, names: names, marks: { _ in true }) { _ in true }.markdown)
    }

    /// The same as a chat parses it, with the space behind what starts a line (`LineStartSpaces`).
    private static func chat(_ source: String) -> MarkdownContent {
        MarkdownContent(lines: PathMarkdown(source).linked(plainCode: true, names: ["/work/a.md": "a.md", "/work/b.md": "b.md"], marks: { _ in true }) { _ in true }.markdown)
    }

    @Test func anIconStandsBeforeEachFileWhereItsPlaceIs() throws {
        let block = Self.content("报告 `/work/报告.pdf` 和 /work/a.md:12，目录 /work/data，看 [视频](/work/%E8%AF%BE.mp4)", names: ["/work/报告.pdf": "报告.pdf", "/work/a.md": "a.md"])
        let plain = DrawnWords.of(block).text as NSString
        let icons = InlineFileIcons.icons(in: .of(block), folders: ["/work/data"])
        let drawn = icons.sorted { $0.key < $1.key }.map { (plain.substring(from: $0.key), $0.value) }
        #expect(drawn.map { $0.0.dropFirst(PathMarkdown.mark.count).prefix(4) } == ["报告.p", "a.md", "/wor", "视频"])
        #expect(drawn.map(\.1) == [InlineFileIcon("a.pdf", folder: false, link: Theme.accent), InlineFileIcon("a.md", folder: false, link: Theme.accent),
                                  InlineFileIcon("", folder: true, link: Theme.accent), InlineFileIcon("a.mp4", folder: false, link: Theme.accent)])
        #expect(Set(drawn.map(\.1.symbol)).count == 4)
    }

    @Test func wordsWithoutALinkedFileHaveNone() {
        #expect(InlineFileIcons.icons(in: .of(MarkdownContent("见 [网页](https://example.com/a.pdf) 和 `a.md`")), folders: []).isEmpty)
        #expect(InlineFileIcons.icons(in: .of(MarkdownContent("一个 \(PathMarkdown.mark)空格")), folders: []).isEmpty)
    }

    @Test func aLongPressKnowsEachLinkAndItsWholePath() throws {
        let block = Self.content("看 /work/深处/a.md:12 和 https://example.com/x", names: ["/work/深处/a.md": "a.md"])
        let words = LookupSource.markdown(block).drawn
        let file = try #require(words.links.first)
        #expect(words.links.count == 2)
        #expect((words.text as NSString).substring(with: file.range) == PathMarkdown.mark + "a.md:12")
        let lift = LinkLift(url: file.url, words: "a.md:12", rect: .zero) {}
        #expect(lift.path == "/work/深处/a.md:12")
        #expect(lift.mismatch == nil)
        #expect(LinkLift(url: try #require(URL(string: "https://example.com/x")), words: "", rect: .zero) {}.path == nil)
    }

    @Test func yourOwnMessageReadsTheSame() {
        let text = "看 /work/a.md 和 /work/data"
        let words = PathText.attributed(text, PathRefs.find(in: text), link: .blue, names: ["/work/a.md": "a.md"], marks: ["/work/a.md", "/work/data"])
        #expect(String(words.characters) == "看 \(PathMarkdown.mark)a.md 和 \(PathMarkdown.mark)/work/data")
        let icons = InlineFileIcons.icons(in: DrawnWords(words), folders: ["/work/data"], link: .blue)
        #expect(icons[2] == InlineFileIcon("a.md", folder: false, link: .blue))
        #expect(icons.count == 2)
        #expect(LookupSource.linked(words).drawn.links.count == 2)
    }

    /// Only the blocks with a link read their glyphs for a press; a code span that copies is not one.
    @Test func onlyBlocksWithALinkArePressed() {
        func has(_ source: String) -> Bool {
            LookupSource.markdown(MarkdownContent(CodeCopyMarkdown.linked(PathMarkdown(source).linked(plainCode: true, marks: { _ in true }) { $0 == "/work/a.md" }.markdown))).drawn.links.isEmpty == false
        }
        #expect(has("看 `/work/a.md`") && has("[提纲](/work/a.md)") && has("见 https://example.com"))
        #expect(!has("普通的一段，运行 `make test`") && !has("没有这个文件 `/work/b.md`"))
        #expect(LookupSource.linked(AttributedString("看 a.md")).drawn.links.isEmpty)
    }

    /// The text view over the words while they are selected leaves the icons' room, or its lines would not lie on theirs.
    @Test func selectedWordsKeepTheIconsRoomAndCopyWithoutIt() {
        let look = ReplyText.Look(.reply(quiet: false), traits: UITraitCollection(preferredContentSizeCategory: .large))
        let reply = ReplyText.attributed(PathMarkdown("看 `/work/a.md` 里").linked(plainCode: true, names: ["/work/a.md": "a.md"], marks: { _ in true }) { _ in true }.markdown, look: look, width: 360)
        #expect(reply.string == "看 \(PathMarkdown.mark)a.md 里")
        #expect(ReplyText.copyText(reply) == "看 a.md 里")
        let own = ReplyText.plain("看 \(PathMarkdown.mark)a.md", look: look)
        #expect(own.string == "看 \(PathMarkdown.mark)a.md")
        #expect(ReplyText.copyText(own) == "看 a.md")
    }

    /// Selected, no way out of the words takes the icons' room along: the system's own actions, a drag, a whole table, which
    /// copies as it was written.
    @Test func whatIsTakenOfASelectionHasNoRoomForIcons() throws {
        let written = "看 `/work/a.md` 里\n\n| 文件 | 说明 |\n| --- | --- |\n| `/work/a.md` | 好 |"
        let linked = PathMarkdown(written).linked(plainCode: true, names: ["/work/a.md": "a.md"], marks: { _ in true }) { _ in true }.markdown
        let v = LiftUITextView()
        v.frame = CGRect(x: 0, y: 0, width: 320, height: 600)
        v.show(linked, .reply(quiet: false), written: written)
        v.layoutIfNeeded()
        let line = "看 \(PathMarkdown.mark)a.md 里", length = line.utf16.count
        #expect(v.text.hasPrefix(line))
        func range(_ from: Int, _ to: Int) throws -> UITextRange {
            let start = try #require(v.position(from: v.beginningOfDocument, offset: from)), end = try #require(v.position(from: v.beginningOfDocument, offset: to))
            return try #require(v.textRange(from: start, to: end))
        }
        v.selectedRange = NSRange(location: 0, length: length)
        #expect(try v.text(in: range(0, length)) == "看 a.md 里")
        #expect(try v.text(in: range(0, length - 1)) == String(line.dropLast()), "any other range is as it is laid out")
        // Look Up reads the words up to the selection and after it too.
        v.selectedRange = NSRange(location: length - 1, length: 1)
        #expect(try v.text(in: range(0, length - 1)) == "看 a.md ")
        v.selectedRange = NSRange(location: 0, length: 1)
        #expect(try v.text(in: range(1, length)) == " a.md 里")
        #expect(v.textDragDelegate === v)
        #expect(try ReplyText.copyText(v.part(range(0, (v.text as NSString).length))) == written.replacing("看 `/work/a.md`", with: "看 a.md"))
    }

    private struct Seen: TextRenderer {
        let layout: (Text.Layout) -> Void
        func draw(layout: Text.Layout, in ctx: inout GraphicsContext) { self.layout(layout) }
    }

    /// The word a tap on the last letter of each line of a block finds (word lookup), drawn by the chat's theme.
    private static func tapped(_ words: LookupSource, _ view: some View) -> [String]? {
        var layout: Text.Layout?
        _ = ImageRenderer(content: view.textRenderer(Seen { layout = $0 }).frame(width: 360)).uiImage
        guard let layout else { return nil }
        let drawn = words.drawn(as: [(.zero, layout)])
        guard let glyphs = LookupGeometry.glyphs(in: [(.zero, layout)], words: drawn) else { return nil }
        return layout.indices.compactMap { n in
            guard let last = glyphs.last(where: { $0.line == n && $0.at.map { (drawn.text as NSString).character(at: $0) > 0x20 } ?? false }),
                  let at = LookupGeometry.characterIndex(at: CGPoint(x: last.box.midX, y: last.box.midY), in: glyphs) else { return nil }
            return drawn.word(at: at)?.word
        }
    }

    /// A layout counts from 0 again after every line break: a tap on a later line found a word of the first one.
    @Test(arguments: [
        ("alpha beta\ngamma delta", false, ["beta", "delta"]),
        ("### alpha beta<br>gamma delta", false, ["beta", "delta"]),
        ("alpha **beta**<br>gamma `code` delta", false, ["beta", "delta"]),
        ("see [web](https://example.com) beta\n`/work/a.md` delta", false, ["beta", "delta"]),
        ("alpha\n**beta** gamma", false, ["alpha", "gamma"]), // MarkdownUI draws no space after what starts a line
        // A break drawn as a space, as in the knowledge base, keeps a wide indent after it; in a chat it is no part of the line.
        ("alpha beta\ngamma delta  \nepsilon zeta", true, ["delta", "zeta"]),
        ("alpha beta\n\u{3000}\u{3000}gamma delta  \nepsilon zeta", true, ["delta", "zeta"]),
        ("alpha beta\n\u{3000}\u{3000}gamma delta\nepsilon zeta", false, ["beta", "delta", "zeta"]),
        ("alpha<br>\nbeta gamma  \ndelta", true, ["alpha", "gamma", "delta"]),
    ])
    func aTapFindsTheWordOfItsLine(source: String, spaces: Bool, words: [String]) {
        let content = Self.content(source, names: ["/work/a.md": "a.md"])
        #expect(Self.tapped(.markdown(content), Markdown(content).markdownSoftBreakMode(spaces ? .space : .lineBreak).markdownTheme(.persona)) == words)
    }

    @Test(arguments: [
        ("alpha\n**beta** gamma", ["alpha", "gamma"]),
        ("**Name:** Ada<br>\n**Age:** seven<br>\n`/work/a.md` delta", ["Ada", "seven", "delta"]),
        ("alpha<br>**beta** gamma<br>\n[web](https://example.com) delta", ["alpha", "gamma", "delta"]),
    ])
    func aTapFindsTheWordBehindWhatStartsALine(source: String, words: [String]) {
        let content = Self.chat(source)
        #expect(Self.tapped(.markdown(content), Markdown(content).markdownSoftBreakMode(.lineBreak).markdownTheme(.persona)) == words)
        #expect(DrawnWords.of(content).spaced == DrawnWords.of(content).text, "no space is left out")
    }

    /// The inbox's summary counts the mark before it as a character.
    @Test func aTapFindsTheWordAfterAMark() {
        let text = Text(Image(systemName: Theme.Icon.success)) + Text(verbatim: " hello there\nsee you")
        #expect(Self.tapped(.plain("\u{FFFC} hello there\nsee you"), text) == ["there", "you"])
    }

    /// Where the renderer leaves a space out, the words are still two, and so is their sentence.
    @Test func aSpaceThatIsNotDrawnStillPartsTheWords() throws {
        let drawn = DrawnWords.of(MarkdownContent("alpha\n**beta** gamma\n[site](https://example.com) delta, *zeta* kappa."))
        #expect(drawn.text == "alpha\nbetagamma\nsitedelta, zeta kappa.")
        func at(_ word: String) -> Int { (drawn.text as NSString).range(of: word).location }
        for word in ["alpha", "beta", "gamma", "delta", "zeta", "kappa"] {
            let found = try #require(drawn.word(at: at(word) + 1))
            #expect(found.word == word && (drawn.text as NSString).substring(with: found.range) == word)
        }
        #expect(drawn.word(at: at("gamma"))?.context == "beta gamma" && drawn.word(at: at("site")) == nil)
        #expect(TextLookupWords.occurrences(of: ["gamma"], in: drawn.spaced).map(drawn.fromSpaced) == [(drawn.text as NSString).range(of: "gamma")])
    }

    @Test func aTapOnALinkOrCodeIsNoLookup() {
        let drawn = DrawnWords.of(MarkdownContent(CodeCopyMarkdown.linked("run `make` or see [web](https://example.com) now")))
        #expect(drawn.taken.map { (drawn.text as NSString).substring(with: $0) } == ["make", "web"])
    }

    /// A block, and where the places of its icons are in its words as drawn.
    private nonisolated static let blocks: [(String, [Int])] = [
        ("### 1. `/work/a.md`", [3]),
        ("**文件：** x  \n日志：`/work/a.md` 和 `/work/b.md`", [9, 18]),
        ("第一行\n看 `/work/a.md`", [6]),
        ("x<br>`/work/a.md` 里<br> `/work/b.md`", [2, 10]), // the space after a break is not drawn
        ("一<br><br>`/work/a.md`", [3]),
        ("<b>x</b><br>`/work/a.md`", [9]),
        ("[a<br>b](https://example.com) `/work/a.md`", [4]),
        ("用 [`<br>`](persona-copy:%3Cbr%3E) 换行，见 `/work/a.md`", [12]),
        ("بعد `/work/a.md`", [4]),
        ("**粗 `/work/a.md`** 后 ![x^2](persona-math:abc) 看 `/work/b.md`", [2, 14]),
        ("> 引用 `/work/a.md`", [3]),
        ("- 一\n- 看 `/work/a.md`", [2]),
        ("| 文件 | 说明 |\n| --- | --- |\n| `/work/a.md` | x<br>`/work/b.md` |", [0, 2]),
        ("🎉👨‍👩‍👧 `/work/a.md`", [11]),
    ]

    /// The blocks of a real reply, drawn by the chat's theme: an icon in every place, whatever stands before it (a heading's
    /// `#`s, a line break's two spaces, `<br>`, a picture that is not loaded are not characters of the words).
    @Test(arguments: blocks)
    func iconsAreDrawnInEveryKindOfBlock(_ source: String, _ places: [Int]) throws {
        try drawsIcons(Self.content(source, names: ["/work/a.md": "a.md", "/work/b.md": "b.md"]), at: places, source)
    }

    @Test(arguments: [("**一** 二<br>\n**三** `/work/a.md`", [7]), ("x<br>`/work/a.md` 里<br>`/work/b.md` 外", [2, 11]), ("一\n`/work/a.md` 二\n**三** `/work/b.md`", [2, 13])])
    func iconsAreDrawnBehindWhatStartsALine(_ source: String, _ places: [Int]) throws {
        try drawsIcons(Self.chat(source), at: places, source)
    }

    private func drawsIcons(_ content: MarkdownContent, at places: [Int], _ source: String) throws {
        nonisolated(unsafe) var drawn: [Int] = []
        InlineFileIconRenderer.drew = { drawn.append($0) }
        defer { InlineFileIconRenderer.drew = nil }
        let renderer = ImageRenderer(content: Markdown(content)
            .markdownTheme(.persona).markdownSoftBreakMode(.lineBreak).environment(\.fileIconFolders, []).frame(width: 600))
        #expect(renderer.uiImage != nil)
        #expect(Set(drawn) == Set(places), "\(source): \(drawn)")
    }

    /// An answer drawn in parts names its files over all of them, and a name does not wait for the answers.
    @Test func filesThatEndAlikeKeepTheirFoldersAcrossParts() {
        let part = PathMarkdown("看 `/work/a/index.ts`")
        #expect(LinkedMarkdown.names(part, among: ["/work/a/index.ts", "/work/b/index.ts"])["/work/a/index.ts"] == "a/index.ts")
        #expect(LinkedMarkdown.names(part, among: [])["/work/a/index.ts"] == "index.ts")
    }
}
