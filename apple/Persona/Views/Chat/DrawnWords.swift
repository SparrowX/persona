import Foundation
import MarkdownUI
import PersonaKit
import PersonaWire
import SwiftUI

/// A block's words as its `Text` draws them, character for character, with their links: what the glyphs of its layout are
/// counted in (`DrawnPlaces`). Neither the block's Markdown nor `renderPlainText()` is that: a heading's
/// Markdown has its `#`s, a line break its two spaces, `<br>` is one character drawn. Pictures are left out, being a
/// character only once they are loaded.
nonisolated struct DrawnWords: Sendable {
    struct Target: Sendable {
        var range: NSRange
        var url: URL
    }

    private(set) var text = ""
    /// The links to the web and to files on the computer, one each even where code or emphasis splits its words.
    private(set) var links: [Target] = []
    /// Where a tap has a meaning of its own, not the word's: links of every kind, and code.
    private(set) var taken: [NSRange] = []
    /// Where a space of the source is not drawn: MarkdownUI leaves it out after bold, a link or code that starts a line, and the
    /// words on both sides stand together (`**beta** gamma` as `betagamma`). In order.
    private(set) var seams: [Int] = []

    /// The words with those spaces, to tell one word from the next.
    var spaced: String {
        guard !seams.isEmpty else { return text }
        let out = NSMutableString(string: text)
        for at in seams.reversed() { out.insert(" ", at: at) }
        return out as String
    }

    /// Where the character at `at` is in `spaced`, and where a range of `spaced` is in `text`.
    func inSpaced(_ at: Int) -> Int { at + seams.count { $0 <= at } }
    func fromSpaced(_ range: NSRange) -> NSRange {
        NSRange(location: range.location - seams.enumerated().count { $0.element + $0.offset < range.location }, length: range.length)
    }

    /// Where each line starts that a break ends, in UTF-16.
    var paragraphs: [Int] { [0] + text.utf16.enumerated().filter { $0.element == 0x0A }.map { $0.offset + 1 } }

    private static let memo = TextMemo<DrawnWords>(limit: 512)

    /// A Markdown block's, worked out once (docs/apple/performance.md, P4). `spaces`: on a page that draws a line break of the
    /// source as a space (`markdownSoftBreakMode(.space)`, as the knowledge base does).
    static func of(_ content: MarkdownContent, spaces: Bool = false) -> DrawnWords {
        let markdown = content.renderMarkdown()
        return memo((spaces ? " " : "\n") + markdown) { _ in DrawnWords(markdown: markdown, spaces: spaces) }
    }

    /// Words with their links, as they are drawn (`PathText`).
    init(_ words: AttributedString) {
        for run in words.runs { add(String(words[run.range].characters), link: run.link) }
    }

    init(text: String, links: [(range: NSRange, url: URL)]) {
        self.text = text
        self.links = links.map { Target(range: $0.range, url: $0.url) }
    }

    /// As MarkdownUI draws a block's inline nodes (`TextInlineRenderer`), a line break in the source being one
    /// (`markdownSoftBreakMode(.lineBreak)`, as in every chat) or a space (`spaces`).
    init(markdown: String, spaces: Bool = false) {
        let heading = markdown.prefix { $0 == "#" }.count
        let block = (1...6).contains(heading) && markdown.dropFirst(heading).first == " " ? String(markdown.dropFirst(heading + 1)) : markdown
        // A picture in a link draws nothing (`AttributedString` has none), but its words would be counted.
        let shown = block.contains("[![") ? Self.withoutLinkedPictures(block) : block
        guard let parsed = try? AttributedString(markdown: SingleTildeEscape.apply(shown), options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)) else { return }
        // After a break the next words lose the space they start with: the next at the top, or in the same emphasis or link.
        var skips = false, nestedSkips = false
        for run in parsed.runs where run.imageURL == nil {
            let words = String(parsed[run.range].characters), intent = run.inlinePresentationIntent ?? []
            let top = run.link == nil && intent.isDisjoint(with: [.emphasized, .stronglyEmphasized, .strikethrough])
            if top { nestedSkips = false }
            // Code as written; in a link the parser does not say it is code, and every span of a chat is one that copies it.
            if intent.contains(.code) || run.link.flatMap(CodeCopyURL.parse) != nil {
                add(words, link: run.link, code: true)
            } else if intent.contains(.inlineHTML) { // tags that touch are one run
                for (words, breaks) in Self.breaks(words) {
                    add(breaks ? "\n" : words, link: run.link)
                    if breaks { if top { skips = true } else { nestedSkips = true } }
                }
            } else {
                // Inside a link the parser gives tags as words.
                for (words, breaks) in run.link == nil ? [(words, false)] : Self.breaks(words) {
                    if breaks {
                        add("\n", link: run.link)
                        nestedSkips = true
                        continue
                    }
                    let lines = words.components(separatedBy: "\n")
                    for (n, line) in lines.enumerated() {
                        var line = line[...]
                        let hard = n < lines.count - 1 && line.hasSuffix("  ")
                        if n < lines.count - 1 { while line.last == " " { line.removeLast() } }
                        if !line.isEmpty {
                            if top ? skips : nestedSkips {
                                if line.first?.isWhitespace == true { seam() }
                                line = line.drop { $0.isWhitespace }
                            }
                            if top { skips = false } else { nestedSkips = false }
                            add(String(line), link: run.link)
                        }
                        guard n < lines.count - 1 else { continue }
                        if spaces, !hard { // a `<br>` right before it has taken the space
                            if top ? !skips : !nestedSkips { add(" ", link: run.link) } else { seam() }
                            if top { skips = false } else { nestedSkips = false }
                        } else {
                            add("\n", link: run.link)
                            if !hard { if top { skips = true } } else if top { skips = false } else { nestedSkips = false }
                        }
                    }
                }
            }
        }
    }

    private static let linkedPicture = try! NSRegularExpression(pattern: #"(`+)(?!`).*?(?<!`)\1(?!`)|\[!\[[^\]]*\]\([^)]*\)\]\("#, options: .dotMatchesLineSeparators)

    /// A link whose words are a picture without the picture, code left as it is.
    private static func withoutLinkedPictures(_ markdown: String) -> String {
        let out = NSMutableString(string: markdown)
        for m in linkedPicture.matches(in: markdown, range: NSRange(location: 0, length: out.length)).reversed() where m.range(at: 1).location == NSNotFound {
            out.replaceCharacters(in: m.range, with: "[](")
        }
        return out as String
    }

    /// `words` cut at its `<br>`s, which are line breaks, in whatever spelling (MarkdownUI's `HTMLTag`).
    private static func breaks(_ words: String) -> [(words: String, breaks: Bool)] {
        guard words.contains("<") else { return [(words, false)] }
        var out: [(String, Bool)] = [], rest = words[...]
        while let tag = rest.range(of: #"</?br(?![A-Za-z0-9])[^>]*>"#, options: [.regularExpression, .caseInsensitive]) {
            if tag.lowerBound > rest.startIndex { out.append((String(rest[..<tag.lowerBound]), false)) }
            out.append(("", true))
            rest = rest[tag.upperBound...]
        }
        if !rest.isEmpty { out.append((String(rest), false)) }
        return out
    }

    private mutating func seam() {
        if !text.isEmpty, text.last != "\n" { seams.append(text.utf16.count) }
    }

    private mutating func add(_ words: String, link url: URL?, code: Bool = false) {
        let range = NSRange(location: text.utf16.count, length: words.utf16.count)
        text += words
        if url != nil || code, range.length > 0 { taken.append(range) }
        guard let url, range.length > 0, LinkAddress(url) != nil || LinkLift.path(url) != nil else { return }
        if let last = links.last, last.url == url, NSMaxRange(last.range) == range.location {
            links[links.count - 1].range.length += range.length
        } else {
            links.append(Target(range: range, url: url))
        }
    }
}

/// Walks the lines of a block's layout, telling where in its words (`DrawnWords`) each glyph is. A layout counts characters
/// from 0 again after every line break, an empty line has no glyphs at all, and a picture is one character there.
nonisolated struct DrawnPlaces {
    private let starts: [Int]
    /// Pictures the words have a character of their own for (a plain text with a mark before it).
    private let marks: Set<Int>
    private var paragraph = -1, last = -1, ended = true
    private var pictures: [Int] = []

    init(_ words: DrawnWords) {
        starts = words.paragraphs
        marks = words.text.contains("\u{FFFC}") ? Set(words.text.utf16.enumerated().filter { $0.element == 0xFFFC }.map(\.offset)) : []
    }

    /// The next line, before asking about its glyphs.
    mutating func next(_ line: Text.Layout.Line) {
        guard !line.isEmpty else { return begin(ended: true) }
        var low = Int.max, high = -1
        for run in line {
            for glyph in [run.first, run.last] {
                guard let at = glyph?.characterIndices.first.map(Self.offset) else { continue }
                low = min(low, at)
                high = max(high, at)
            }
        }
        if ended || low <= last { begin(ended: false) }
        last = max(last, high)
        for run in line where Self.isPicture(run) {
            if let at = run.first?.characterIndices.first.map(Self.offset), let place = place(at), !marks.contains(place) { pictures.append(at) }
        }
    }

    private mutating func begin(ended: Bool) {
        paragraph += 1
        last = -1
        pictures = []
        self.ended = ended
    }

    /// How many lines a layout has that a break ends (and the last): what the words' `paragraphs` are when it is of them.
    static func paragraphs(in layout: Text.Layout) -> Int {
        var places = DrawnPlaces(DrawnWords(text: "", links: []))
        for line in layout { places.next(line) }
        return places.paragraph + 1
    }

    /// Where the character a layout counts as `at` is in the words.
    private func place(_ at: Int) -> Int? {
        starts.indices.contains(paragraph) ? starts[paragraph] + at - pictures.count { $0 < at } : nil
    }

    /// Where a glyph of that line is in the words; nil for a picture, or when the layout is not of these words.
    func place(of glyph: Text.Layout.RunSlice) -> Int? {
        guard let at = glyph.characterIndices.first.map(Self.offset), !pictures.contains(at) else { return nil }
        return place(at)
    }

    /// A character index as an offset into the text's characters (UTF-16, as the layout counts them).
    static func offset(_ i: Text.Layout.CharacterIndex) -> Int {
        // `CharacterIndex` is a frozen wrapper of one Int (its offset); there is no public accessor.
        unsafeBitCast(i, to: Int.self)
    }

    /// Whether a run is a picture in the words: it has no descent.
    static func isPicture(_ run: Text.Layout.Run) -> Bool { run.typographicBounds.descent == 0 && run.typographicBounds.ascent > 0 }
}
