import Foundation

/// The space after bold, code, a link or a formula that starts a line, kept when the line is drawn. MarkdownUI (2.4.1) drops
/// the spaces the next words start with after a line break, and past a formatted run those are the ones behind it: under
/// another line, "**Check** landscape" read "Checklandscape". It drops none after a hard break, which it draws the same, so the
/// break before such a line is made one with the two spaces Markdown writes it with, which are the break's and not the words'.
/// After a `<br>`, a table cell's break, it drops them too: one space more there is the one it drops.
///
/// Only for pages that draw a line break as one (`markdownSoftBreakMode(.lineBreak)`): the others draw it as a space, and
/// would break the line. The last step before the text is parsed: what is copied or searched is the text itself.
///
/// Where a line may be code or a block of tags, or cannot be told, it stays as it is, and so does a text with CRs.
public nonisolated enum LineStartSpaces {
    public static func apply(_ markdown: String) -> String {
        guard !markdown.utf8.contains(13) else { return markdown }
        let lines = markdown.utf8.split(separator: 10, omittingEmptySubsequences: false).map(Substring.init) // by bytes: it runs at every redraw of a streaming reply
        guard markdown.utf8.contains(UInt8(ascii: "<")) || lines.indices.dropFirst().contains(where: {
            !words(lines[$0 - 1]).isEmpty && startsFormatted(words(lines[$0]))
        }) else { return markdown }
        let prose = SingleTildeEscape.prose(lines)
        var out = lines, start: Int?
        for i in 0...lines.count {
            if i < lines.count, prose[i] {
                start = start ?? i
            } else if let from = start {
                guard mend(&out, from..<i) else { break }
                start = nil
            }
        }
        return out.joined(separator: "\n")
    }

    /// Lines of words with none between them that is not. False: tags opened there go on past them.
    private static func mend(_ lines: inout [Substring], _ block: Range<Int>) -> Bool {
        // Six spaces in, in a list, may be code in it; four or five go on with an item (outside a list, `prose` has taken them for code).
        let indent = SingleTildeEscape.leadingIndent(lines[block.lowerBound])
        guard indent < 6 else { return true }
        let text = lines[block].joined(separator: "\n")
        guard !text.utf8.contains(UInt8(ascii: "\\")) || !text.contains("\\`"), codeItem.firstMatch(in: text, range: NSRange(location: 0, length: text.utf16.count)) == nil else { return true }
        let code = text.utf8.contains(UInt8(ascii: "`")) ? PathMarkdown.codeSpans(Array(text.utf16)).map(\.whole) : []
        var at = 0, span = 0 // where the line starts in `text`, and the code from there on
        var inList = indent >= 4, afterWords = false
        /// Asked from the start on.
        func inCode(_ at: Int) -> Bool {
            while span < code.count, NSMaxRange(code[span]) <= at { span += 1 }
            return span < code.count && NSLocationInRange(at, code[span])
        }
        for i in block {
            let line = lines[i], end = at + line.utf16.count, deep = SingleTildeEscape.leadingIndent(line) >= 4
            defer { at = end + 1 }
            let words = words(line)
            if isTags(words) { // drawn as written, up to a blank line or the tag's end
                return !verbatim.contains { tag, close in
                    words.prefix(tag.count).lowercased() == tag && !lines[i..<block.upperBound].contains { $0.lowercased().contains(close) }
                }
            }
            if !deep {
                inList = SingleTildeEscape.listContent(String(words)) != nil || inList && !words.hasPrefix("#")
                afterWords = !words.hasPrefix("#") && !words.utf8.contains(UInt8(ascii: "|")) && !words.utf8.allSatisfy("-*_= \t".utf8.contains)
            }
            if deep, !inList, !afterWords { continue } // code under a heading, a rule or a table
            let quoted = line[..<words.startIndex].split(separator: ">", omittingEmptySubsequences: false).dropFirst()
            if quoted.contains(where: { SingleTildeEscape.leadingIndent($0) > 4 }) { // may be code in its quote, and so may what is under it
                (inList, afterWords) = (false, false)
                continue
            }
            if line.utf8.contains(UInt8(ascii: "<")) { lines[i] = spaced(line) { inCode(at + $0) } }
            if i + 1 < block.upperBound, startsFormatted(self.words(lines[i + 1])), !line.hasSuffix("  "),
               line.utf8.reversed().prefix(while: { $0 == UInt8(ascii: "\\") }).count.isMultiple(of: 2), !inCode(end) {
                lines[i] += "  "
            }
        }
        return true
    }

    /// Tags whose blocks go on past blank lines, and what ends them.
    private static let verbatim = ["<!--": "-->", "<pre": "</pre>", "<script": "</script>", "<style": "</style>", "<textarea": "</textarea>"]
    /// An item whose words are code: more than four spaces behind its mark.
    private static let codeItem = try! NSRegularExpression(pattern: #"^[ \t>]*(?:[-+*]|[0-9]{1,9}[.)])(?: {5}| *\t[ \t])"#, options: .anchorsMatchLines)
    /// Marks before a sign or a space may be the end of what they opened before the tag.
    private static let breakTag = try! NSRegularExpression(pattern: #"(?<!\\)<br[ \t]*/?>(?=[*_~]+[\p{L}\p{N}]|`|!?\[|<https?:)"#, options: .caseInsensitive)

    /// `line` with a space after each `<br>` right before a formatted run.
    private static func spaced(_ line: Substring, except: (Int) -> Bool) -> Substring {
        let out = NSMutableString(string: String(line))
        let tags = breakTag.matches(in: String(line), range: NSRange(location: 0, length: out.length)).map(\.range).filter { !except($0.location) }
        for tag in tags.reversed() { out.insert(" ", at: NSMaxRange(tag)) }
        return Substring(out as String)
    }

    /// Whether a line starts a block of tags: with one that is no break or address, or is a break alone.
    private static func isTags(_ words: Substring) -> Bool {
        guard words.utf8.first == UInt8(ascii: "<") else { return false }
        guard words.prefix(3).lowercased() == "<br" else { return !["<http", "<mailto"].contains { words.prefix($0.count).lowercased() == $0 } }
        return words.firstIndex(of: ">").map { words[$0...].dropFirst().allSatisfy(\.isWhitespace) } ?? false
    }

    /// A line past its indent and quote marks.
    private static func words(_ line: Substring) -> Substring {
        line[line.utf8.drop { $0 == UInt8(ascii: " ") || $0 == UInt8(ascii: "\t") || $0 == UInt8(ascii: ">") }.startIndex...]
    }

    /// Whether a line may start with something formatted (the parser says): a hard break before another line is drawn the same,
    /// but for one of pictures only, which stay side by side.
    private static func startsFormatted(_ words: Substring) -> Bool {
        guard let first = words.utf8.first else { return false }
        if words.hasPrefix("![") || words.hasPrefix("[![") {
            return pictures.firstMatch(in: String(words), range: NSRange(location: 0, length: words.utf16.count)) == nil
        }
        if "*_~`[<".utf8.contains(first) { return true }
        // An address is a link as it is.
        return words.utf8.prefix { $0 != UInt8(ascii: " ") }.contains(UInt8(ascii: "@")) || ["www.", "http"].contains { words.prefix(4).lowercased() == $0 }
    }

    private static let pictures: NSRegularExpression = {
        let address = #"\((?:[^()\\]|\\.|\([^()]*+\))*+\)"#, words = #"!\[(?:[^\[\]\\]|\\.|\[[^\[\]]*+\])*+\]"#
        return try! NSRegularExpression(pattern: #"^(?:\s++|\[(?=!\[)|\#(words)\#(address)|\]\#(address)|<[^>]*+>)*+$"#)
    }()
}
