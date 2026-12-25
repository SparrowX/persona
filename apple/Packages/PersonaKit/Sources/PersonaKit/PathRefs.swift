import Foundation

/// A path a message names (docs/apple/ios.md「File viewer」), with the line it points at: `path:12`, `path:12:5`,
/// `path:12-20` (the first line), `path#L12`. The same rules as the web's `web/src/lib/path-refs.ts`.
public nonisolated struct PathRef: Hashable, Sendable {
    /// Where it is in the text (UTF-16): the path and its line.
    public var range: NSRange
    /// The path as written, without the line: what the machine is asked about (`FilePresence`).
    public var path: String
    public var line: Int?
    public var column: Int?
    /// A code span that is one path (`~/My Notes/a.md`), not an ASCII path found in text.
    public var whole = false
}

/// Finds the paths in text:
///
/// - `~/x`, `/x/y` (two parts at least: `/tmp` alone is a word), or relative with a folder and an extension (`src/a.ts`;
///   a letter-led extension, so `deepseek/v4.1` is not a file).
/// - Its names may be in any script (「~/报告/第四季度.docx」, 「~/ドキュメント/メモ.txt」). Outside backticks it ends at a
///   space, at punctuation other than `_ . @ + -` (full-width 「，。、（）」 too) and before a Chinese word right after an
///   extension (「/tmp/a.md里」); a relative one starts with an ASCII folder (「notes/报告.md」), so the words before it stay
///   out; a sentence's full stop after it is not part of it. In backticks the whole span is one, whatever it is written
///   in, spaces too; the paths in a span are candidates too (「/a.md 和 /b.md」): what is there decides.
/// - Not inside a URL or a longer word.
public nonisolated enum PathRefs {
    /// A name: ASCII, or a letter or digit of any other script not right after an extension. The two never take the
    /// same character: an ASCII letter or digit could otherwise go either way, and a long run of them that ends in no
    /// match (a hash with no extension) is tried every way, which hangs the chat (#8903, the web's #8894).
    private static let seg = #"(?:[A-Za-z0-9_.@+\-]|(?<!\.[A-Za-z][A-Za-z0-9]{0,7})(?![A-Za-z0-9])[\p{L}\p{M}\p{N}])+"#
    private static let line = #"(?::(\d{1,7})(?::(\d{1,5}))?(?:[-–]\d{1,7})?|#L(\d{1,7})(?:-L?\d{1,7})?)?"#
    /// A relative path starts with an ASCII folder, so the Chinese words before it stay out.
    private static let text = try! NSRegularExpression(pattern:
        #"(?<![A-Za-z0-9_/:.\-~])(~(?:/"# + seg + #")+/?|/"# + seg + "(?:/" + seg + #")+/?|[A-Za-z0-9_.@\-]+(?:/"# + seg
        + #")+\.[A-Za-z][A-Za-z0-9]{0,7})"# + line + #"(?![A-Za-z0-9_/\-])"#)
    private static let codeSpan = try! NSRegularExpression(pattern: "`([^`\\n]+)`")
    /// A line at the end of a code span (`~/My Notes/a.md:3`).
    private static let trailingLine = try! NSRegularExpression(pattern: "(?:" + line.dropFirst(3).dropLast(2) + ")$")
    /// A whole code span that is a path: `~/` or `/` then words separated by single spaces.
    private static let whole = try! NSRegularExpression(pattern: "^~?/[^\\s`]+(?: [^\\s`]+)*$")
    private static let fullStops = try! NSRegularExpression(pattern: "(?<=[^./])\\.+$")

    /// The paths in plain text, in order (the longer first at one place), at most `limit`. All of it within
    /// `BoundedRegex.budget`: past that, what was found by then (#9108: a row's paths kept a recording's app at full CPU
    /// in the background until iOS killed it).
    public static func find(in text: String, limit: Int = 40) -> [PathRef] {
        let ns = text as NSString
        let deadline = BoundedRegex.deadline()
        var out: [PathRef] = []
        for m in BoundedRegex.matches(codeSpan, in: text, until: deadline).matches {
            let inner = m.range(at: 1)
            if let r = codePathRef(ns.substring(with: inner), until: deadline) { out.append(shifted(r, by: inner.location)) }
        }
        for r in textRefs(in: text, until: deadline) where !out.contains(where: { $0.range == r.range }) { out.append(r) }
        out.sort { $0.range.location != $1.range.location ? $0.range.location < $1.range.location : $0.range.length > $1.range.length }
        return Array(out.prefix(limit))
    }

    /// The paths of text as outside backticks, there or in them, as far as they are found by `deadline`.
    public static func textRefs(in text: String, until deadline: ContinuousClock.Instant = BoundedRegex.deadline()) -> [PathRef] {
        let ns = text as NSString
        return BoundedRegex.matches(Self.text, in: text, until: deadline).matches.compactMap { ref(m: $0, in: ns) }
    }

    /// The path a whole code span is (`/tmp/a.md`, `src/a.ts:12`, 「~/报告/第四季度.docx」), or nil; its range is in `code`.
    /// Nil too when `deadline` comes first.
    public static func codePathRef(_ code: String, until deadline: ContinuousClock.Instant = BoundedRegex.deadline()) -> PathRef? {
        let ns = code as NSString
        let lead = ns.length - (code.drop { $0 == " " } as Substring).utf16.count
        let t = code.trimmingCharacters(in: .whitespaces)
        let tn = t as NSString
        guard !t.isEmpty, !t.hasPrefix("//"), !t.contains("://") else { return nil }
        // Whole: the line taken off its end, the rest a path from the root or home, Chinese and spaces too.
        var path = t, lineNo: Int?, col: Int?
        if let m = BoundedRegex.firstMatch(trailingLine, in: t, until: deadline), m.range.length > 0 {
            path = tn.substring(to: m.range.location)
            lineNo = number(m, 1, tn) ?? number(m, 3, tn)
            col = lineNo == nil ? nil : number(m, 2, tn)
        }
        if BoundedRegex.firstMatch(whole, in: path, until: deadline) != nil {
            let parts = path.split(separator: "/").count
            if parts >= (path.hasPrefix("~") ? 1 : 2), !isRoot(path) {
                return PathRef(range: NSRange(location: lead, length: tn.length), path: path, line: lineNo == 0 ? nil : lineNo,
                               column: lineNo == nil || lineNo == 0 ? nil : col, whole: true)
            }
        }
        // Or one path that is the whole span (`ios/Persona/Foo.swift`, 「docs/设计/说明.md」).
        if var r = textRefs(in: t, until: deadline).first, r.range.location == 0, r.range.length == tn.length {
            r.whole = true
            return shifted(r, by: lead)
        }
        return nil
    }

    /// Each path once, in order, for asking the machine.
    public static func unique(_ refs: [PathRef], limit: Int = 24) -> [String] { unique(refs.map(\.path), limit: limit) }

    public static func unique(_ paths: [String], limit: Int) -> [String] {
        var out: [String] = []
        for p in paths where !out.contains(p) {
            out.append(p)
            if out.count >= limit { break }
        }
        return out
    }

    /// The refs to link: the ones `linkable` says yes to, in order, none overlapping (the first, the longer at one place).
    public static func pick(_ refs: [PathRef], linkable: (String) -> Bool) -> [PathRef] {
        var out: [PathRef] = []
        var at = 0
        for r in refs where r.range.location >= at && linkable(r.path) {
            out.append(r)
            at = NSMaxRange(r.range)
        }
        return out
    }

    /// A streaming text without its last word, which may be a path still being written (`/tmp/jar…`).
    public static func written(_ text: String) -> String {
        guard let r = text.range(of: #"\s\S*$"#, options: .regularExpression) else { return "" }
        return String(text[..<r.lowerBound])
    }

    private static func ref(m: NSTextCheckingResult, in ns: NSString) -> PathRef? {
        var path = ns.substring(with: m.range(at: 1))
        let hasLine = m.range.length > m.range(at: 1).length
        // A sentence's full stop (or an ellipsis) is not part of the path, unless the path is only dots.
        if !hasLine { path = fullStops.stringByReplacingMatches(in: path, range: NSRange(location: 0, length: (path as NSString).length), withTemplate: "") }
        guard !path.isEmpty, path != "~", !isRoot(path) else { return nil }
        let lineNo = number(m, 2, ns) ?? number(m, 4, ns)
        let length = hasLine ? m.range.length : (path as NSString).length
        return PathRef(range: NSRange(location: m.range.location, length: length), path: path,
                       line: lineNo == 0 ? nil : lineNo, column: lineNo == nil || lineNo == 0 ? nil : number(m, 3, ns))
    }

    private static func isRoot(_ p: String) -> Bool { p.range(of: "^~?/+$", options: .regularExpression) != nil }

    private static func number(_ m: NSTextCheckingResult, _ group: Int, _ ns: NSString) -> Int? {
        let r = m.range(at: group)
        return r.location == NSNotFound ? nil : Int(ns.substring(with: r))
    }

    private static func shifted(_ r: PathRef, by n: Int) -> PathRef {
        var r = r
        r.range.location += n
        return r
    }
}

/// The link a path in a message is drawn with (`persona-path:<path>?line=N`): the chat's `openURL` opens it in the
/// file viewer, at its line.
public nonisolated enum PathLinkURL {
    public static let scheme = "persona-path"
    /// ASCII letters and digits and `/-._~` stay; everything else (spaces, Chinese, parentheses) is percent-encoded,
    /// so the link stays one Markdown destination.
    private static let kept = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789/-._~")

    public static func make(_ path: String, line: Int?) -> URL? {
        guard let p = path.addingPercentEncoding(withAllowedCharacters: kept) else { return nil }
        return URL(string: scheme + ":" + p + (line.map { "?line=\($0)" } ?? ""))
    }

    public static func parse(_ url: URL) -> (path: String, line: Int?)? {
        guard url.scheme == scheme else { return nil }
        var rest = String(url.absoluteString.dropFirst(scheme.count + 1))
        var line: Int?
        if let q = rest.range(of: "?line=") {
            line = Int(rest[q.upperBound...])
            rest = String(rest[..<q.lowerBound])
        }
        guard let path = rest.removingPercentEncoding, !path.isEmpty else { return nil }
        return (path, line)
    }

    /// A Markdown destination that names a file on the session's computer, absolute or relative to its cwd. URLs with
    /// a scheme or a host keep their existing handling; in particular http(s), file, data and attachment URLs are not
    /// machine paths here.
    public static func localPath(_ url: URL) -> String? {
        guard url.scheme == nil, url.host == nil else { return nil }
        let path = url.path(percentEncoded: false)
        return path.isEmpty ? nil : path
    }

    /// The file and the line such a destination names: `/work/a.ts:12` and `/work/a.ts#L12`, as the web opens them.
    public static func local(_ url: URL) -> (path: String, line: Int?)? {
        guard let written = localPath(url) else { return nil }
        let path = PathMarkdown.withoutLine(written)
        let line = path.count < written.count ? written.dropFirst(path.count + 1) : url.fragment()?.hasPrefix("L") == true ? url.fragment()!.dropFirst() : ""
        return (path, Int(line.prefix { $0.isASCII && $0.isNumber }))
    }
}

/// An answer's Markdown, ready to have its paths linked (`linked`): where the paths are in it, outside code blocks,
/// formulas and links (written or bare), and the code spans that are a whole path (the span is the link). Linking them changes
/// no bold, italics or strikethrough (`keepingEmphasis`).
public nonisolated struct PathMarkdown: Sendable {
    public struct Spot: Sendable {
        public var range: NSRange
        public var ref: PathRef
        /// A whole code span: linked as written, backticks and all.
        public var code: Bool
    }

    /// A link the answer writes itself (`[label](/work/notes.md)`, or `[label][name]` with the name defined) to a file on the computer.
    public struct Written: Sendable {
        /// Where its label starts, past the `[`.
        public var label: Int
        public var path: String
    }

    /// Goes before a linked file's name, and holds the place its icon is drawn in: two figure spaces, a little wider than the
    /// text is high. No line breaks after one, so an icon never ends a line with its name on the next (it would after an EM
    /// QUAD). It is part of the link, so a tap on the icon opens the file.
    public static let mark = "\u{2007}\u{2007}"

    public let source: String
    public let spots: [Spot]
    public let written: [Written]
    /// Each path named in the words once, for asking the machine.
    public let paths: [String]
    /// The ones that may read as their file's name: not those written only as the value of a command's option.
    public let nameable: [String]
    /// The paths of the links the answer writes itself, for asking too.
    public var writtenPaths: [String] { written.map(\.path) }
    /// Every path to ask the machine about, once.
    public var asked: [String] { PathRefs.unique(paths + writtenPaths, limit: 40) }

    public init(_ source: String, limit: Int = 40) {
        self.source = source
        // One budget for the whole answer, however many lines it has (#9108).
        let deadline = BoundedRegex.deadline()
        var spots: [Spot] = []
        var written: [Written] = []
        var fence: MarkdownFence?
        var at = 0
        let lines = source.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        let references = Self.references(in: lines)
        for line in lines {
            defer { at += (line as NSString).length + 1 }
            let t = line.trimmingCharacters(in: .whitespaces)
            if let f = fence {
                if f.isClosed(by: t) { fence = nil }
                continue
            }
            if let f = MarkdownFence.opening(t) { fence = f; continue }
            if line.hasPrefix("    ") || line.hasPrefix("\t") { continue } // indented code (as `Links.markdown`)
            for s in Self.spots(in: line, until: deadline) {
                var s = s
                s.range.location += at
                s.ref.range.location += at
                spots.append(s)
            }
            if written.count < limit {
                written += Self.written(in: line, references: references).map { Written(label: $0.label + at, path: $0.path) }
            }
            if spots.count >= limit { break }
        }
        self.spots = Self.keepingEmphasis(Array(spots.prefix(limit)), in: source)
        self.written = Array(written.prefix(limit))
        paths = PathRefs.unique(self.spots.map(\.ref))
        let ns = source as NSString
        nameable = PathRefs.unique(self.spots.filter { !Self.isOptionValue(ns, before: $0.range.location) }.map(\.ref))
    }

    /// The source with the paths `linkable` says yes to as links, and which paths those are. `plainCode`: a whole code
    /// span is linked as its words (Markdown's marks escaped), not as code: where code is drawn in the body's color
    /// (iOS, #2984), a path that opens keeps the link's. `names`: the paths written as their file's name (`names(of:)`),
    /// with the line they had; the value of a command's option stays as written. `marks`: the paths
    /// that get `mark`, before their words or before the label of a link the answer writes itself. `asCode`: the paths whose code
    /// span stays one, `plainCode` or not: the same letters in the same font as before it was a link.
    public func linked(plainCode: Bool = false, names: [String: String] = [:], marks: (String) -> Bool = { _ in false },
                       asCode: (String) -> Bool = { _ in false },
                       _ linkable: (String) -> Bool) -> (markdown: String, paths: Set<String>) {
        let ns = source as NSString
        var out = ""
        var at = 0
        var linked: Set<String> = []
        func mark(_ path: String) -> String { marks(path) ? Self.mark : "" }
        var pending = written.filter { marks($0.path) }[...]
        func copy(to end: Int) { // the words as they are, with a mark in the labels on the way
            while let w = pending.first, w.label <= end {
                pending = pending.dropFirst()
                guard w.label >= at, linkable(w.path) else { continue }
                out += ns.substring(with: NSRange(location: at, length: w.label - at)) + mark(w.path)
                at = w.label
                linked.insert(w.path)
            }
            out += ns.substring(with: NSRange(location: at, length: end - at))
            at = end
        }
        for s in spots where s.range.location >= at && linkable(s.ref.path) {
            guard let url = PathLinkURL.make(s.ref.path, line: s.ref.line) else { continue }
            copy(to: s.range.location)
            let whole = ns.substring(with: s.range)
            let plain = plainCode && !asCode(s.ref.path)
            var words = s.code && plain ? Self.words(of: whole) : whole
            if let name = names[s.ref.path], !Self.isOptionValue(ns, before: s.range.location) {
                let short = name + ns.substring(with: s.ref.range).dropFirst(s.ref.path.count)
                words = s.code && !plain ? "`" + short + "`" : Self.escaped(short)
            }
            out += "[" + mark(s.ref.path) + words + "](" + url.absoluteString + ")"
            at = NSMaxRange(s.range)
            linked.insert(s.ref.path)
        }
        if !pending.isEmpty { copy(to: ns.length) }
        guard !linked.isEmpty else { return (source, []) }
        out += ns.substring(from: at)
        return (out, linked)
    }

    /// A code span's words as Markdown text: the backticks off (and the one space CommonMark takes off each end),
    /// the marks Markdown reads inside a line escaped.
    static func words(of span: String) -> String {
        var inner = span.drop { $0 == "`" }
        while inner.last == "`" { inner = inner.dropLast() }
        var text = String(inner)
        if text.count > 2, text.hasPrefix(" "), text.hasSuffix(" "), !text.allSatisfy({ $0 == " " }) {
            text = String(text.dropFirst().dropLast())
        }
        return escaped(text)
    }

    /// Words as Markdown text: the marks Markdown reads inside a line escaped.
    static func escaped(_ text: String) -> String {
        text.reduce(into: "") { out, c in
            if "\\`*_[]()<>!|~#$".contains(c) { out.append("\\") }
            out.append(c)
        }
    }

    /// Each path as its file's name, with as many of its folders as tell it from the others that end alike; the web's rule
    /// (`web/src/lib/path-labels.ts`, `pathNames`). The separators stay as written.
    public static func names(of paths: [String]) -> [String: String] {
        let all = PathRefs.unique(paths, limit: paths.count).map { ($0, Array($0.replacing("\\", with: "/"))) }
        var out: [String: String] = [:]
        for (path, letters) in all {
            var at = (letters.lastIndex(of: "/") ?? -1) + 1
            while at > 0, all.contains(where: { $0.0 != path && ("/" + $0.1).hasSuffix("/" + letters[at...]) }) {
                at = at > 1 ? (letters[..<(at - 1)].lastIndex(of: "/") ?? -1) + 1 : 0
            }
            out[path] = String(path.dropFirst(at))
        }
        return out
    }

    /// Whether what follows is the value of a command's option (`--out /work/a.log`, `-o=`): it means something as written.
    public static func isOptionValue(_ source: NSString, before end: Int) -> Bool {
        let start = max(0, end - 64)
        var words = Array(source.substring(with: NSRange(location: start, length: end - start)))
        if let q = words.last, "\"'`".contains(q) { words.removeLast() }
        if words.last == "=" { words.removeLast() } else {
            let spaced = words.count
            while let c = words.last, c.isWhitespace { words.removeLast() }
            guard words.count < spaced else { return false }
        }
        var name: [Character] = []
        while let c = words.last, c.isASCII, c.isLetter || c.isNumber || c == "-" || c == "_" { name.insert(words.removeLast(), at: 0) }
        let dashes = name.prefix { $0 == "-" }.count
        guard (1...2).contains(dashes), name.count > dashes, name[dashes].isLetter else { return false }
        return words.last?.isWhitespace ?? (start == 0)
    }

    /// The links to a file on the computer that a line writes itself, `[label](path)` or `[label][name]` with the name defined
    /// in `references`: where each label starts, and the path, without its line (`PathLinkURL.local`).
    static func written(in line: String, references: [String: String] = [:]) -> [(label: Int, path: String)] {
        guard line.contains("](") || line.contains("][") && !references.isEmpty else { return [] }
        let u = Array(line.utf16)
        let code = codeSpans(u)
        return protectedRanges(in: line).compactMap { r in
            guard u[r.location] == 0x5B, !code.contains(where: { NSIntersectionRange($0.whole, r).length == r.length }) else { return nil }
            let escapes = u[..<r.location].reversed().prefix { $0 == 0x5C }.count
            guard escapes % 2 == 0, let close = u[r.location...].firstIndex(of: 0x5D), close + 1 < u.count else { return nil }
            if u[close + 1] == 0x5B { // not `[name][]`: a mark in its label would be part of the name
                return references[Self.reference(String(decoding: u[(close + 2)..<(NSMaxRange(r) - 1)], as: UTF16.self))].map { (r.location + 1, $0) }
            }
            guard u[close + 1] == 0x28, let path = destination(u, from: close + 2).flatMap(Self.file) else { return nil }
            return (r.location + 1, path)
        }
    }

    /// The file on the computer a written link's destination names; nil for any other.
    private static func file(_ destination: String) -> String? {
        guard let url = URL(string: destination), let path = PathLinkURL.local(url)?.path else { return nil }
        return path.contains("/") || path.contains(".") ? path : nil
    }

    /// The files the text's reference definitions name (`[name]: /work/a.md "Title"`), by name; the first of a name counts. Only a
    /// definition where one may stand, outside a code block and not going on with a paragraph's words.
    private static func references(in lines: [String]) -> [String: String] {
        guard lines.contains(where: { $0.contains("]:") }) else { return [:] }
        var out: [String: String] = [:], seen: Set<String> = []
        var fence: MarkdownFence?, may = true
        for line in lines {
            let t = line.trimmingCharacters(in: .whitespaces)
            if let f = fence {
                if f.isClosed(by: t) { fence = nil }
                may = true
                continue
            }
            if let f = MarkdownFence.opening(t) { fence = f; continue }
            guard may, !t.isEmpty, line.prefix(4) != "    ", !line.hasPrefix("\t") else { may = t.isEmpty; continue }
            let u = Array(t.utf16)
            guard u[0] == 0x5B, let close = u.firstIndex(of: 0x5D), close > 1, close + 1 < u.count, u[close + 1] == 0x3A,
                  let to = destination(u, from: close + 2, inLink: false) else { may = t.hasPrefix("#") && [" ", nil].contains(t.drop { $0 == "#" }.first); continue }
            let name = reference(String(decoding: u[1..<close], as: UTF16.self))
            guard !name.isEmpty else { may = false; continue }
            if seen.insert(name).inserted { out[name] = file(to) }
        }
        return out
    }

    /// A reference's name as CommonMark compares it: in any case, a run of spaces as one.
    private static func reference(_ name: String) -> String {
        name.split(whereSeparator: \.isWhitespace).joined(separator: " ").lowercased()
    }

    /// A link's destination, from past its `(`, as CommonMark reads it: in angle brackets, or without spaces and with its
    /// parentheses in pairs; then a title, if any, and the `)`; not `inLink`, a definition's, which ends its line. nil when it is
    /// neither.
    private static func destination(_ u: [UInt16], from start: Int, inLink: Bool = true) -> String? {
        let space: Set<UInt16> = [0x20, 0x09], escape: UInt16 = 0x5C, paren: UInt16 = 0x28, closeParen: UInt16 = 0x29
        var i = start, out: [UInt16] = []
        func skip() { while i < u.count, space.contains(u[i]) { i += 1 } }
        /// Past an escaped mark, which stands for itself.
        func escaped() -> Bool {
            guard u[i] == escape, i + 1 < u.count, u[i + 1] < 0x80, let c = Unicode.Scalar(u[i + 1]), CharacterSet.punctuationCharacters.union(.symbols).contains(c) else { return false }
            out.append(u[i + 1])
            i += 2
            return true
        }
        skip()
        guard i < u.count else { return nil }
        if u[i] == 0x3C {
            i += 1
            while i < u.count, u[i] != 0x3E {
                if u[i] == 0x3C { return nil }
                if !escaped() { out.append(u[i]); i += 1 }
            }
            guard i < u.count else { return nil }
            i += 1
        } else {
            var depth = 0
            while i < u.count, !space.contains(u[i]) {
                if escaped() { continue }
                if u[i] == closeParen, depth == 0 { break }
                depth += u[i] == paren ? 1 : u[i] == closeParen ? -1 : 0
                out.append(u[i])
                i += 1
            }
            guard depth == 0 else { return nil }
        }
        let bare = i
        skip()
        if i < u.count, i > bare, let end = [0x22: 0x22, 0x27: 0x27, 0x28: 0x29][u[i]] as UInt16? { // a title
            i += 1
            while i < u.count, u[i] != end { i += u[i] == escape ? 2 : 1 }
            guard i < u.count else { return nil }
            i += 1
            skip()
        }
        return (inLink ? i < u.count && u[i] == closeParen : i >= u.count && !out.isEmpty) ? String(decoding: out, as: UTF16.self) : nil
    }

    /// `path` without the line at its end (`:12`, `:12:5`, `:12-20`), as the web's `PATH_LINE_END`.
    public static func withoutLine(_ path: String) -> String {
        path.replacingOccurrences(of: #":\d{1,7}(?::\d{1,5})?(?:[-–]\d{1,7})?(?:,\d{1,7}(?:[-–]\d{1,7})?)*$"#, with: "", options: .regularExpression)
    }

    /// Links written ([text](url), images: the formulas are `![tex](persona-math:…)`), reference links, and <autolinks>
    /// (bare links are made those by `Links.markdown` first), and a line that defines a reference (`[a]: url`): where
    /// paths and code spans are left alone. Ranges in UTF-16, in order.
    ///
    /// The same matches as `!?\[[^\]\n]*\]\([^)\n]*\)|!?\[[^\]\n]*\]\[[^\]\n]*\]|<[^\s<>]+>|^\s*\[[^\]\n]+\]:.*$`, but
    /// in one pass: the expression looked for each `[`'s `]` from scratch, so a line of 8,000 unclosed `[` took 1.5 s
    /// (#9173), with no time limit when copying code (`CodeCopy`).
    static func protectedRanges(in line: String) -> [NSRange] {
        let u = Array(line.utf16)
        let n = u.count
        guard n > 0 else { return [] }
        let newline: UInt16 = 0x0A, open: UInt16 = 0x5B, close: UInt16 = 0x5D, paren: UInt16 = 0x28, closeParen: UInt16 = 0x29
        // From each place, the first `]` (or `)`) before the line ends; n when there is none.
        var nextClose = [Int](repeating: n, count: n + 1), nextParen = [Int](repeating: n, count: n + 1)
        for i in stride(from: n - 1, through: 0, by: -1) {
            nextClose[i] = u[i] == close ? i : u[i] == newline ? n : nextClose[i + 1]
            nextParen[i] = u[i] == closeParen ? i : u[i] == newline ? n : nextParen[i + 1]
        }
        func space(_ c: UInt16) -> Bool { Unicode.Scalar(c)?.properties.isWhitespace ?? false }
        /// `[text](url)` or `[text][ref]` from the `[` at `i`: where it ends (past its last character).
        func bracketed(_ i: Int) -> Int? {
            let j = nextClose[i + 1]
            guard j + 1 < n else { return nil }
            if u[j + 1] == paren, nextParen[j + 2] < n { return nextParen[j + 2] + 1 }
            if u[j + 1] == open, nextClose[j + 2] < n { return nextClose[j + 2] + 1 }
            return nil
        }
        var out: [NSRange] = []
        var i = 0
        while i < n {
            var end: Int?
            if u[i] == 0x21, i + 1 < n, u[i + 1] == open { end = bracketed(i + 1) } // ![image](url)
            if end == nil, u[i] == open { end = bracketed(i) }
            if end == nil, u[i] == 0x3C { // <autolink>
                var k = i + 1
                while k < n, u[k] != 0x3C, u[k] != 0x3E, !space(u[k]) { k += 1 }
                if k < n, u[k] == 0x3E, k > i + 1 { end = k + 1 }
            }
            if end == nil, i == 0 { // [ref]: url, the whole line
                var k = 0
                while k < n, space(u[k]), u[k] != newline { k += 1 }
                if k < n, u[k] == open, nextClose[k + 1] < n, nextClose[k + 1] > k + 1,
                   nextClose[k + 1] + 1 < n, u[nextClose[k + 1] + 1] == 0x3A {
                    var e = n
                    if let nl = u[(nextClose[k + 1] + 2)...].firstIndex(where: { $0 == newline || $0 == 0x0D }) { e = nl }
                    end = e
                }
            }
            if let e = end, e > i {
                out.append(NSRange(location: i, length: e - i))
                i = e
            } else {
                i += 1
            }
        }
        return out
    }

    /// The paths of one line (outside a code block), as far as they are found by `deadline`.
    private static func spots(in line: String, until deadline: ContinuousClock.Instant) -> [Spot] {
        let ns = line as NSString
        let code = codeSpans(Array(line.utf16))
        let links = protectedRanges(in: line)
            .filter { r in !code.contains { NSLocationInRange(r.location, $0.whole) } }
        func covered(_ r: NSRange) -> Bool {
            links.contains { NSIntersectionRange($0, r).length > 0 } || code.contains { NSIntersectionRange($0.whole, r).length > 0 }
        }
        var out: [Spot] = []
        for c in code where !links.contains(where: { NSIntersectionRange($0, c.whole).length > 0 }) && !afterBang(c.whole.location, in: ns) {
            guard var r = PathRefs.codePathRef(ns.substring(with: c.inner), until: deadline) else { continue }
            r.range.location += c.inner.location
            out.append(Spot(range: c.whole, ref: r, code: true))
        }
        for r in PathRefs.textRefs(in: line, until: deadline) where !covered(r.range) && !afterBang(r.range.location, in: ns) {
            out.append(Spot(range: r.range, ref: r, code: false))
        }
        return out.sorted { $0.range.location < $1.range.location }
    }

    /// The spots whose links leave the text's bold, italics and strikethrough as they are. Markdown opens and closes emphasis by the
    /// characters on both sides of its marks, and a link has a bracket where the path had a letter: `**see /work/a.md**x` would
    /// show its asterisks. No rule of ours says which marks pair up: the parser reads the paragraph with the links and without,
    /// and a path whose link changes anything stays words.
    ///
    /// Most paths with a mark beside them need no reading: with a space on the marks' far side, or a sign at the path's edge
    /// (`/work/…`), the marks read as before; nor does a paragraph whose marks are all alike (`pairedMarks`). What is read is counted (`weight`), not timed (a streaming reply does this on the
    /// main thread): the same words always have the same links. A path there was no room for stays words with
    /// a letter beyond its marks, where a link would undo them, and is a link with a sign there, where it hardly ever does.
    private static func keepingEmphasis(_ spots: [Spot], in source: String) -> [Spot] {
        let ns = source as NSString, limit = 1000, room = 2 * limit
        /// What reading a stretch costs, in characters: marks, code, links and lines cost the parser more than plain words.
        func weight(_ r: NSRange) -> Int { ns.substring(with: r).utf8.reduce(r.length) { $0 + ("*_~`[<\n".utf8.contains($1) ? 15 : 0) } }
        /// The code point the parser sees at `at`, right after a mark or (`last`) right before one.
        func scalar(_ at: Int, last: Bool = false) -> Unicode.Scalar? {
            guard at >= 0, at < ns.length else { return nil }
            let scalars = ns.substring(with: ns.rangeOfComposedCharacterSequence(at: at)).unicodeScalars
            return last ? scalars.last : scalars.first
        }
        func mark(_ at: Int) -> Bool { at >= 0 && at < ns.length && "*_~".utf16.contains(ns.character(at: at)) }
        /// Neither a space nor a sign, as the parser tells them.
        func letter(_ at: Int, last: Bool = false) -> Bool {
            scalar(at, last: last).map { $0.isASCII ? CharacterSet.alphanumerics.contains($0) : $0.properties.generalCategory != .spaceSeparator && !CharacterSet.punctuationCharacters.contains($0) } ?? false
        }
        func space(_ at: Int) -> Bool { scalar(at).map { "\t\n\u{0C}\r".unicodeScalars.contains($0) || $0.properties.generalCategory == .spaceSeparator } ?? true }
        /// The far sides of the marks beside a path that a link there may make read otherwise: whether each is a letter.
        func far(_ s: Spot) -> [Bool] {
            var before = s.range.location - 1, after = NSMaxRange(s.range)
            if mark(before) { let c = ns.character(at: before); while before >= 0, ns.character(at: before) == c { before -= 1 } }
            if mark(after) { let c = ns.character(at: after); while after < ns.length, ns.character(at: after) == c { after += 1 } }
            return (before < s.range.location - 1 && letter(s.range.location) && !space(before) ? [letter(before, last: true)] : [])
                + (after > NSMaxRange(s.range) && letter(NSMaxRange(s.range) - 1) && !space(after) ? [letter(after)] : [])
        }
        func asks(_ s: Spot) -> Bool { !s.code && (!far(s).isEmpty || mark(s.range.location) || mark(NSMaxRange(s.range) - 1)) }
        guard spots.contains(where: asks) else { return spots }
        var out: [Spot] = [], rest = spots[...], left = room, read = 0
        while let first = rest.first {
            guard asks(first) else { out.append(first); rest = rest.dropFirst(); continue }
            let block = paragraph(around: first.range.location, in: ns, limit: limit, weight: weight)
            let cost = weight(block) + 50
            let here = rest.prefix { NSLocationInRange($0.range.location, block) }
            rest = rest.dropFirst(here.count)
            let asked = here.filter(asks)
            // The room is for all the lines up to a blank one, which is as much as a streaming reply finishes at a time.
            if ns.substring(with: NSRange(location: read, length: max(0, block.location - read))).split(separator: "\n", omittingEmptySubsequences: false)
                .dropLast().contains(where: { $0.allSatisfy(\.isWhitespace) }) { left = room }
            read = NSMaxRange(block)
            /// The paragraph's words with `links` made in it, each stretch after what it is: bold, italic, struck through.
            func emphasis(_ links: [Spot]) -> String? {
                left -= cost
                guard left >= 0 else { return nil }
                let text = NSMutableString(string: ns.substring(with: block))
                for s in links.reversed() {
                    text.replaceCharacters(in: NSRange(location: s.range.location - block.location, length: s.range.length),
                                           with: "[" + ns.substring(with: s.range) + "](" + PathLinkURL.scheme + ":a)")
                }
                guard let words = try? AttributedString(markdown: SingleTildeEscape.apply(text as String), options: .init(interpretedSyntax: .full)) else { return nil }
                var out = "", last: InlinePresentationIntent?
                for run in words.runs {
                    let kind = (run.inlinePresentationIntent ?? []).intersection([.stronglyEmphasized, .emphasized, .strikethrough])
                    if kind != last { out += "\u{0}\(kind.rawValue)"; last = kind }
                    out += String(words.characters[run.range])
                }
                return out
            }
            var kept: [Spot] = []
            if let paired = pairedMarks(asked, in: ns, block: block) {
                kept = paired
            } else if 2 * cost <= left, let written = emphasis([]) {
                // Marks with a path on both sides: either file may be missing on the computer, so each is tried without the other.
                let shared = zip(asked, asked.dropFirst()).contains { a, b in (NSMaxRange(a.range)..<max(NSMaxRange(a.range), b.range.location)).allSatisfy(mark) }
                if !shared, emphasis(asked) == written {
                    kept = asked
                } else if shared || asked.count > 1 {
                    for s in asked {
                        guard left >= cost else { if !far(s).contains(true) { kept.append(s) }; continue }
                        if (!shared || emphasis([s]) == written) && emphasis(kept + [s]) == written { kept.append(s) }
                    }
                }
            } else {
                kept = asked.filter { !far($0).contains(true) }
            }
            out += here.filter { s in !asks(s) || kept.contains { $0.range == s.range } }
        }
        return out
    }

    /// The paths of `asked` whose links undo nothing, for a paragraph whose marks are all the same run of asterisks (`**`), every
    /// first of two able to open and every second to close. Markdown then pairs them in that order and no other way, whatever else
    /// they are able to do, so a link is fine where the marks beside it still can what they did. nil: the marks are not so plain.
    private static func pairedMarks(_ asked: [Spot], in ns: NSString, block: NSRange) -> [Spot]? {
        let text = ns.substring(with: block), u = Array(text.utf16)
        guard !u.contains(0x5C), !u.contains(0x3C) else { return nil } // an escape, a tag
        let code = codeSpans(u).map(\.whole), links = protectedRanges(in: text)
        enum Side { case space, sign, letter }
        /// What is beside a mark; `last`: before it, where the parser sees the last code point of a character (an emoji's selector).
        func side(_ at: Int, last: Bool = false) -> Side {
            guard at >= 0, at < u.count else { return .space }
            let scalars = (text as NSString).substring(with: (text as NSString).rangeOfComposedCharacterSequence(at: at)).unicodeScalars
            guard let c = last ? scalars.last : scalars.first else { return .space }
            if c.isASCII { return c.properties.isWhitespace ? .space : CharacterSet.alphanumerics.contains(c) ? .letter : .sign }
            return c.properties.generalCategory == .spaceSeparator ? .space : CharacterSet.punctuationCharacters.contains(c) ? .sign : .letter
        }
        func opens(_ before: Side, _ after: Side) -> Bool { after == .letter || after == .sign && before != .letter }
        var runs: [NSRange] = [], i = 0
        while i < u.count {
            if let span = code.first(where: { $0.location == i }) { i = NSMaxRange(span); continue }
            guard "*_~".utf16.contains(u[i]) else { i += 1; continue }
            if u[i] == 0x5F, side(i - 1, last: true) == .letter, side(i + 1) == .letter { i += 1; continue } // `a_b` is a word
            if u[i] == 0x2A, i + 1 < u.count, [0x20, 0x09].contains(u[i + 1]), u[..<i].reversed().prefix(while: { $0 != 0x0A }).allSatisfy({ $0 == 0x20 }) { i += 1; continue } // a bullet
            guard u[i] == 0x2A, !links.contains(where: { NSLocationInRange(i, $0) }) else { return nil }
            let start = i
            while i < u.count, u[i] == 0x2A { i += 1 }
            runs.append(NSRange(location: start, length: i - start))
            guard runs[0].length == i - start, i == u.count || !"_~".utf16.contains(u[i]), start == 0 || !"_~".utf16.contains(u[start - 1]) else { return nil }
        }
        /// Whether run `n` still does its part, with a link's bracket on the sides given.
        func works(_ n: Int, before: Side? = nil, after: Side? = nil) -> Bool {
            let b = before ?? side(runs[n].location - 1, last: true), a = after ?? side(NSMaxRange(runs[n]))
            return n % 2 == 0 ? opens(b, a) : opens(a, b)
        }
        guard runs.count % 2 == 0, runs.indices.allSatisfy({ works($0) }) else { return nil }
        return asked.filter { s in
            let start = s.range.location - block.location, end = NSMaxRange(s.range) - block.location
            return runs.indices.allSatisfy { n in
                NSMaxRange(runs[n]) == start ? works(n, after: .sign) : runs[n].location == end ? works(n, before: .sign) : true
            }
        }
    }

    /// The lines around `at` that emphasis may go through: up to a blank one, a list's next item, a code block or a formula on each
    /// side; a table's row by itself. When they weigh more than `limit`, the line alone.
    private static func paragraph(around at: Int, in ns: NSString, limit: Int, weight: (NSRange) -> Int) -> NSRange {
        func line(_ at: Int) -> NSRange { ns.lineRange(for: NSRange(location: at, length: 0)) }
        func words(_ line: NSRange) -> Substring { ns.substring(with: line).drop(while: \.isWhitespace) }
        /// A numbered item's number.
        func number(_ words: Substring) -> Substring? {
            let digits = words.prefix { $0.isASCII && $0.isNumber }, rest = words.dropFirst(digits.count)
            return !digits.isEmpty && (rest.hasPrefix(". ") || rest.hasPrefix(") ")) ? digits : nil
        }
        // Four spaces in, a marker may be more of a paragraph's words, and so may a number but 1 under words that are no item.
        func item(_ own: NSRange) -> Bool {
            let whole = ns.substring(with: own), w = whole.drop { $0 == " " }
            guard whole.count - w.count < 4 else { return false }
            if ["- ", "* ", "+ "].contains(w.prefix(2)) { return true }
            guard let n = number(w) else { return false }
            guard n != "1", own.location > 0 else { return true }
            let above = line(own.location - 1) // the item before it, or more of that item's words
            return number(words(above)) != nil || ns.substring(with: above).hasPrefix("  ")
        }
        func outside(_ line: NSRange) -> Bool { let w = words(line); return w.isEmpty || ["```", "~~~", "$$", "\\[", "\\]"].contains { w.hasPrefix($0) } }
        let own = line(at)
        var first = own, out = own, sum = weight(own) + 50
        if words(own).hasPrefix("|") { return own }
        while out.location > 0, !item(first), sum <= limit {
            first = line(out.location - 1)
            if outside(first) { break }
            out = NSUnionRange(first, out)
            sum += weight(first)
        }
        while NSMaxRange(out) < ns.length, sum <= limit {
            let next = line(NSMaxRange(out))
            if outside(next) || item(next) { break }
            out = NSUnionRange(out, next)
            sum += weight(next)
        }
        return sum <= limit ? out : own
    }

    /// Whether an exclamation mark stands right before `at`: with a link there Markdown would read a picture (`![a.ts](…)`).
    static func afterBang(_ at: Int, in line: NSString) -> Bool { at > 0 && line.character(at: at - 1) == 0x21 }

    /// A line's code spans: a run of backticks to the next run of the same length (the span, and what is in it).
    static func codeSpans(_ u: [UInt16]) -> [(whole: NSRange, inner: NSRange)] {
        var spans: [(NSRange, NSRange)] = []
        var i = 0
        while i < u.count {
            guard u[i] == 0x60 else { i += 1; continue }
            var n = 0
            while i + n < u.count, u[i + n] == 0x60 { n += 1 }
            var j = i + n
            var closed = false
            while j < u.count {
                if u[j] == 0x60 {
                    var m = 0
                    while j + m < u.count, u[j + m] == 0x60 { m += 1 }
                    if m == n {
                        spans.append((NSRange(location: i, length: j + m - i), NSRange(location: i + n, length: j - i - n)))
                        i = j + m
                        closed = true
                        break
                    }
                    j += m
                } else {
                    j += 1
                }
            }
            if !closed { i += n }
        }
        return spans
    }
}
