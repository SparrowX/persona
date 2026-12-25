import Foundation
import Testing
@testable import PersonaKit

/// Paths in messages linked where they are there (docs/apple/ios.md「File viewer」): the same cases as the web's
/// web/src/lib/path-refs.test.ts and web/src/ui/PathLinks.test.tsx.
struct PathRefsTests {
    private func paths(_ t: String) -> [String] {
        PathRefs.find(in: t).map { r in r.line.map { "\(r.path):\($0)" + (r.column.map { ":\($0)" } ?? "") } ?? r.path }
    }

    private func slice(_ t: String, _ r: PathRef) -> String { (t as NSString).substring(with: r.range) }

    @Test func findsAbsoluteHomeAndRelativePathsWithAFolder() {
        #expect(paths("读 /tmp/persona-tasks/1664-lark-test.md 并完整执行这个任务") == ["/tmp/persona-tasks/1664-lark-test.md"])
        #expect(paths("看 ~/code/app/README.md 和 web/src/lib/api.ts") == ["~/code/app/README.md", "web/src/lib/api.ts"])
        #expect(paths("目录 /var/log/ 里") == ["/var/log/"])
    }

    @Test func takesALine() {
        #expect(paths("见 server/internal/node/files.go:63 和 web/src/ui/Markdown.tsx:322:7") == ["server/internal/node/files.go:63", "web/src/ui/Markdown.tsx:322:7"])
        #expect(paths("改了 src/a.ts:12-20，还有 /x/y/b.go#L8") == ["src/a.ts:12", "/x/y/b.go:8"])
        let t = "at src/a.ts:12."
        let r = PathRefs.find(in: t)[0]
        #expect(r.path == "src/a.ts" && r.line == 12)
        #expect(slice(t, r) == "src/a.ts:12")
    }

    @Test func endsAnASCIIPathAtChineseFullWidthPunctuationAndAFullStop() {
        #expect(paths("写到 /tmp/a.md里了") == ["/tmp/a.md"])
        #expect(paths("已写入 /tmp/out/report.md。") == ["/tmp/out/report.md"])
        #expect(paths("See /tmp/out/report.md.") == ["/tmp/out/report.md"])
        #expect(paths("（/tmp/a/b.txt）") == ["/tmp/a/b.txt"])
        let t = "See /tmp/out/report.md."
        #expect(slice(t, PathRefs.find(in: t)[0]) == "/tmp/out/report.md")
    }

    @Test func takesNamesInAnyScriptOutsideBackticks() {
        // a Chinese file name, Chinese folders, with and without an extension, a folder
        #expect(paths("已保存到 /home/me/.persona/assistant/report/报表_2026H2.xlsx") == ["/home/me/.persona/assistant/report/报表_2026H2.xlsx"])
        #expect(paths("在 ~/文档/项目/notes.md 里") == ["~/文档/项目/notes.md"])
        #expect(paths("合同在 /home/me/资料/合同 和 /var/log/归档/") == ["/home/me/资料/合同", "/var/log/归档/"])
        // Japanese, Korean, accents (a combining one too), mixed scripts
        #expect(paths("~/ドキュメント/会議メモ.txt と /Users/me/デスクトップ/レポート.pdf") == ["~/ドキュメント/会議メモ.txt", "/Users/me/デスクトップ/レポート.pdf"])
        #expect(paths("~/문서/보고서.hwp, ~/Café/menu\u{301}.txt") == ["~/문서/보고서.hwp", "~/Café/menu\u{301}.txt"])
        #expect(paths("/srv/data/2026年/sales-売上_v2.csv") == ["/srv/data/2026年/sales-売上_v2.csv"])
        // the line, with a Chinese word after it
        #expect(paths("见 /tmp/报告/main.go:12行 和 ~/项目/说明.md#L3") == ["/tmp/报告/main.go:12", "~/项目/说明.md:3"])
        // a relative one has an ASCII first folder in text, so the words before it stay out
        #expect(paths("请看docs/设计/说明.md") == ["docs/设计/说明.md"])
        #expect(paths("请看文档/报告.md").isEmpty)
        // where it is: UTF-16, past a character outside the BMP
        let t = "𠀋 /tmp/𠀋/报告.md"
        #expect(slice(t, PathRefs.find(in: t)[0]) == "/tmp/𠀋/报告.md")
    }

    @Test func endsAPathAtChineseAndJapanesePunctuationNotAtTheNames() {
        #expect(paths("已写入 /tmp/报告/第四季度.docx。") == ["/tmp/报告/第四季度.docx"])
        #expect(paths("先看 /tmp/报告.md，再看 /tmp/数据.csv、/tmp/图表.png；") == ["/tmp/报告.md", "/tmp/数据.csv", "/tmp/图表.png"])
        #expect(paths("（/tmp/资料/a.txt）「~/笔记/待办.md」『~/メモ/買い物.txt』") == ["/tmp/资料/a.txt", "~/笔记/待办.md", "~/メモ/買い物.txt"])
        #expect(paths("见：/tmp/报告.md！") == ["/tmp/报告.md"])
    }

    @Test func endsANameBeforeAChineseOrJapaneseWordRightAfterItsExtension() {
        #expect(paths("写到 /tmp/报告.md里了") == ["/tmp/报告.md"])
        #expect(paths("~/ドキュメント/メモ.txtを開いて") == ["~/ドキュメント/メモ.txt"])
        // two paths joined by the Chinese word for "and"
        #expect(paths("/tmp/报告.md和/tmp/数据.csv") == ["/tmp/报告.md", "/tmp/数据.csv"])
    }

    @Test func leavesURLsWordsWithASlashVersionsAndRootsAlone() {
        #expect(paths("https://example.com/a/b.md and //cdn/x/y.js").isEmpty)
        #expect(paths("model deepseek/v4.1-flash, and/or, /tmp alone, 1/2").isEmpty)
        #expect(paths("a ~ b / c").isEmpty)
        #expect(paths("网址 https://example.com/a/b 不算").isEmpty)
        // a path right after a URL and its punctuation
        #expect(paths("链接 https://example.com/a，文件在/tmp/报告/a.md") == ["/tmp/报告/a.md"])
    }

    @Test func takesAPathInBackticksWhole() {
        #expect(paths("生成了 `~/报告/第四季度.docx`") == ["~/报告/第四季度.docx"])
        let r = PathRefs.find(in: "在 `~/My Notes/todo.md:3`")[0]
        #expect(r.path == "~/My Notes/todo.md" && r.line == 3)
        let s = PathRefs.find(in: "`/tmp/a.md:12`")[0]
        #expect(s.path == "/tmp/a.md" && s.line == 12) // the line comes off a whole span too
        // both the whole span and the paths in it are candidates; what is there decides
        #expect(paths("`/tmp/a.md 和 /tmp/b.md`") == ["/tmp/a.md 和 /tmp/b.md", "/tmp/a.md", "/tmp/b.md"])
    }

    @Test func asksAboutEachPathOnce() {
        #expect(PathRefs.unique(PathRefs.find(in: "src/a.ts:1 src/a.ts:2 `src/a.ts`")) == ["src/a.ts"])
    }

    @Test func aCodeSpanThatIsAWholePath() {
        #expect(PathRefs.codePathRef("src/a.ts:12").map { [$0.path, "\($0.line ?? 0)"] } == ["src/a.ts", "12"])
        let r = PathRefs.codePathRef(" /tmp/x/y.md ")
        #expect(r?.path == "/tmp/x/y.md" && r?.range == NSRange(location: 1, length: 11))
        #expect(PathRefs.codePathRef("~/报告/第四季度.docx")?.path == "~/报告/第四季度.docx")
        let rel = PathRefs.codePathRef("docs/设计/说明.md:7")
        #expect(rel?.path == "docs/设计/说明.md" && rel?.line == 7 && rel?.whole == true)
        #expect(PathRefs.codePathRef("和/或") == nil)
        #expect(PathRefs.codePathRef("ls /tmp/x/y.md") == nil)
        #expect(PathRefs.codePathRef("/tmp") == nil)
        #expect(PathRefs.codePathRef("https://example.com/a/b") == nil)
    }

    @Test func picksTheOnesThereTheLongerFirstNoneOverlapping() {
        let t = "`/tmp/a.md 和 /tmp/b.md`"
        let there: Set = ["/tmp/a.md", "/tmp/b.md"]
        #expect(PathRefs.pick(PathRefs.find(in: t)) { there.contains($0) }.map(\.path) == ["/tmp/a.md", "/tmp/b.md"])
        #expect(PathRefs.pick(PathRefs.find(in: t)) { _ in true }.map(\.path) == ["/tmp/a.md 和 /tmp/b.md"])
        #expect(PathRefs.pick(PathRefs.find(in: "x /tmp/a/b.md")) { _ in false }.isEmpty)
    }

    @Test func whileStreamingLeavesOutTheWordStillBeingWritten() {
        #expect(PathRefs.unique(PathRefs.find(in: PathRefs.written("写到 /tmp/persona-tasks/1664-lark-test.md 了，再看 /tmp/jar"))) == ["/tmp/persona-tasks/1664-lark-test.md"])
        #expect(PathRefs.written("/tmp/jar") == "")
        #expect(PathRefs.written("a /tmp/x/y.md\n") == "a /tmp/x/y.md")
    }

    @Test func theLinkCarriesThePathAndTheLine() throws {
        let url = try #require(PathLinkURL.make("~/My Notes/报告 (1).md", line: 12))
        #expect(!url.absoluteString.contains(" ") && !url.absoluteString.contains("("))
        let back = try #require(PathLinkURL.parse(url))
        #expect(back.path == "~/My Notes/报告 (1).md" && back.line == 12)
        #expect(PathLinkURL.parse(try #require(PathLinkURL.make("src/a.ts", line: nil)))?.line == nil)
        #expect(PathLinkURL.parse(URL(string: "https://example.com/a")!) == nil)
    }

    /// Each ASCII letter or digit could be taken two ways, so a key ending in a hash was tried 2^n ways: seconds for
    /// this 16-character last part, minutes for 22, hours for a 32-character hash (#8903).
    @Test func finishesAtOnceOnALongLastPartWithNoExtension() {
        let key = "bucket/2024/1/1/0123456789abcdef"
        let hash32 = "0123456789abcdef0123456789abcdef"
        let started = ContinuousClock.now
        #expect(paths("the image key is \(key) in the store") == [])
        #expect(paths("the image key is `\(key)`") == [])
        #expect(paths("saved to /\(key)") == ["/\(key)"])
        #expect(paths("saved to bucket/2024/1/1/\(hash32).png") == ["bucket/2024/1/1/\(hash32).png"])
        #expect(paths("saved to ~/报告/\(hash32)") == ["~/报告/\(hash32)"])
        #expect(ContinuousClock.now - started < .milliseconds(500))
    }

    /// The answer an iPhone froze on until the watchdog killed it (#9173): model names in code spans, an organization
    /// then a long ASCII name with no extension. Before #8911 each was tried 2^n ways in the row's body: 120 ms for a
    /// 28-character one, more than five seconds (never, in practice) for the 33 to 40-character ones below.
    @Test func finishesAtOnceOnModelNamesInCodeSpans() {
        let names = ["acme/halfbody_person_detection", "acme/head-detection-v2", "acme/image-eva02-large-tagger-v1",
                     "vendor/dinov3-vitl16-pretrain-lvd1689m", "lab/eva02_large_patch14_clip_336", "acme/ml-tagger-onnx"]
        let answer = "模型已经在后台下载：\n\n| 模型 | 大小 |\n|---|---:|\n"
            + names.map { "| `\($0)` v1.0_s | 1.2 GB |" }.joined(separator: "\n")
            + "\n\n下载日志：`work/download_heavy.log`，清单：`work/models/manifest.json`。对比图：`~/Pictures/对比图-v2.1/正面vs背面.jpg`、`侧面vs背面.jpg`。"
        let started = ContinuousClock.now
        for name in names { #expect(PathRefs.codePathRef(name) == nil, "\(name) is no file") }
        #expect(PathMarkdown(answer).paths == ["work/download_heavy.log", "work/models/manifest.json", "~/Pictures/对比图-v2.1/正面vs背面.jpg"])
        #expect(ContinuousClock.now - started < .milliseconds(200))
    }
}

/// An answer's Markdown with its paths linked: only the ones there, in text and whole code spans, with the line;
/// code blocks, links and formulas left alone.
struct PathMarkdownTests {
    private let there: Set = ["src/a.ts", "~/notes/"]
    private func link(_ p: String, _ line: Int? = nil) -> String { PathLinkURL.make(p, line: line)!.absoluteString }

    @Test func linksTextAndCodeSpansWithTheLineAndLeavesCodeBlocksAndLinksAlone() {
        let md = "改了 `src/a.ts:12`，见 src/a.ts:40 和 ~/notes/。\n\n```\ncat src/a.ts\n```\n\n[链接](https://example.com/src/a.ts) 和 <https://example.com/x/src/a.ts>"
        let p = PathMarkdown(md)
        #expect(p.paths == ["src/a.ts", "~/notes/"])
        let out = p.linked { there.contains($0) }
        #expect(out.paths == ["src/a.ts", "~/notes/"])
        #expect(out.markdown == "改了 [`src/a.ts:12`](\(link("src/a.ts", 12)))，见 [src/a.ts:40](\(link("src/a.ts", 40))) 和 [~/notes/](\(link("~/notes/")))。"
                + "\n\n```\ncat src/a.ts\n```\n\n[链接](https://example.com/src/a.ts) 和 <https://example.com/x/src/a.ts>")
    }

    @Test func linksOnlyThePathsThatAreThere() {
        let md = "读 /tmp/persona-tasks/1664-lark-test.md 并完整执行这个任务，别动 /tmp/other/x.md"
        let out = PathMarkdown(md).linked { $0 == "/tmp/persona-tasks/1664-lark-test.md" }
        #expect(out.markdown == "读 [/tmp/persona-tasks/1664-lark-test.md](\(link("/tmp/persona-tasks/1664-lark-test.md"))) 并完整执行这个任务，别动 /tmp/other/x.md")
        // nothing there (or no answer yet): the same Markdown
        #expect(PathMarkdown(md).linked { _ in false }.markdown == md)
    }

    @Test func leavesFormulasIndentedCodeAndCodeSpansThatAreNotPathsAlone() {
        // a formula is an inline image by now (`MathMarkdown`)
        let md = "公式 ![src/a.ts](persona-math:src%2Fa.ts) 和 `cat src/a.ts`\n\n    src/a.ts"
        let p = PathMarkdown(md)
        #expect(p.paths.isEmpty)
    }

    /// Where code is drawn in the body's color (iOS, #2984), a path's code span is linked as its words, so it stays blue.
    @Test func aCodeSpanLinkedAsItsWords() {
        let md = "见 `src/__init__.py:3` 和 `~/notes/a[1].md`。"
        let p = PathMarkdown(md)
        let out = p.linked(plainCode: true) { _ in true }.markdown
        #expect(out == "见 [src/\\_\\_init\\_\\_.py:3](\(link("src/__init__.py", 3))) 和 [\\~/notes/a\\[1\\].md](\(link("~/notes/a[1].md")))。")
        #expect(p.linked { _ in true }.markdown.contains("[`src/__init__.py:3`]"))
    }

    @Test func linksAPathWhoseNamesAreNotASCIIWholeAndLeavesTheWordsGluedToItOut() {
        let md = "已保存到 /home/me/report/报表_2026H2.xlsx，摘要在 ~/ドキュメント/メモ.txtにあります。"
        let there: Set = ["/home/me/report/", "/home/me/report/报表_2026H2.xlsx", "~/ドキュメント/メモ.txt"]
        let p = PathMarkdown(md)
        #expect(p.paths == ["/home/me/report/报表_2026H2.xlsx", "~/ドキュメント/メモ.txt"])
        let out = p.linked { there.contains($0) }
        #expect(out.markdown == "已保存到 [/home/me/report/报表_2026H2.xlsx](\(link("/home/me/report/报表_2026H2.xlsx")))，"
                + "摘要在 [~/ドキュメント/メモ.txt](\(link("~/ドキュメント/メモ.txt")))にあります。")
    }

    @Test func aWholeSpanWithChineseAndSpaces() {
        let md = "生成了 `~/报告/第四季度 终稿.docx`。"
        let out = PathMarkdown(md).linked { $0 == "~/报告/第四季度 终稿.docx" }
        #expect(out.markdown == "生成了 [`~/报告/第四季度 终稿.docx`](\(link("~/报告/第四季度 终稿.docx")))。")
    }
}

/// Where a line's links are, so its paths and code spans are left alone (`PathMarkdown.protectedRanges`, #9173): the
/// matches the expression it replaced found, in one pass.
struct ProtectedRangesTests {
    /// The expression the scanner replaced: the reference for what it has to find.
    private static let expression = try! NSRegularExpression(pattern: #"!?\[[^\]\n]*\]\([^)\n]*\)|!?\[[^\]\n]*\]\[[^\]\n]*\]|<[^\s<>]+>|^\s*\[[^\]\n]+\]:.*$"#)

    private func expected(_ line: String) -> [NSRange] {
        Self.expression.matches(in: line, range: NSRange(location: 0, length: (line as NSString).length)).map(\.range)
    }

    /// The same numbers on every run, so a failure can be run again.
    private struct Seeded: RandomNumberGenerator {
        var state: UInt64
        mutating func next() -> UInt64 {
            state &+= 0x9E37_79B9_7F4A_7C15
            var z = state
            z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
            z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
            return z ^ (z >> 31)
        }
    }

    @Test func findsWhatTheExpressionFound() {
        let written = ["见 [文档](https://example.com/a/b.md) 和 ![公式](persona-math:x%2Fy)", "[a][ref] 和 [b][]", "<https://example.com/x>",
                       "  [ref]: https://example.com/a.md \"标题\"", "[ref]:", "[]: x", "[a](b", "[a]", "![a](u) ![b](", "<a b>", "<>",
                       "[a](u)[b](v)<w>", "!![a](u)", "[[a](u)", "[a]]((u)", "[a](u))", "\u{3000}[r]: x", "[r]: x\r", ""]
        for line in written { #expect(PathMarkdown.protectedRanges(in: line) == expected(line), "\(line)") }
        var rng = Seeded(state: 9173)
        let pieces = ["[", "]", "(", ")", "<", ">", "!", ":", " ", "\t", "\u{3000}", "a", "中", "/", ".md"]
        for _ in 0..<5_000 {
            let line = (0..<Int.random(in: 0...24, using: &rng)).map { _ in pieces.randomElement(using: &rng)! }.joined()
            #expect(PathMarkdown.protectedRanges(in: line) == expected(line), "\(line)")
        }
    }

    /// The expression looked for each `[`'s `]` from scratch: 1.5 s for this line, and copying code had no time limit.
    @Test func staysFastOnALineOfUnclosedBrackets() {
        let lines = [String(repeating: "[", count: 8_000), String(repeating: "![x](u ", count: 1_200), String(repeating: "[a](", count: 2_000)]
        let started = ContinuousClock.now
        for line in lines {
            #expect(PathMarkdown.protectedRanges(in: line).isEmpty)
            #expect(PathMarkdown(line + " `src/a.ts`").paths == ["src/a.ts"])
            #expect(CodeCopyMarkdown.linked(line + " `x`").hasSuffix("(\(CodeCopyURL.make("x")!.absoluteString))"))
        }
        #expect(ContinuousClock.now - started < .milliseconds(300))
    }

    // MARK: A linked file's name and icon (#40074)

    @Test func aLinkedFileReadsAsItsName() {
        let md = "报告在 `/work/a/报告 终稿.md`，数据 /work/a/data.csv:12 和 /work/b/data.csv，目录 /work/a"
        let p = PathMarkdown(md)
        let names = PathMarkdown.names(of: ["/work/a/报告 终稿.md", "/work/a/data.csv", "/work/b/data.csv"])
        #expect(names == ["/work/a/报告 终稿.md": "报告 终稿.md", "/work/a/data.csv": "a/data.csv", "/work/b/data.csv": "b/data.csv"])
        let m = PathMarkdown.mark
        let out = p.linked(plainCode: true, names: names, marks: { _ in true }) { _ in true }.markdown
        #expect(out.contains("[\(m)报告 终稿.md](persona-path:"))
        #expect(out.contains("[\(m)a/data.csv:12](persona-path:/work/a/data.csv?line=12)"))
        #expect(out.contains("[\(m)b/data.csv](persona-path:"))
        #expect(out.contains("[\(m)/work/a](persona-path:/work/a)")) // a folder keeps its whole path
        #expect(p.linked(plainCode: true) { _ in true }.markdown.contains("[/work/a/data.csv:12](")) // as before without names
    }

    /// An icon at the end of a line and its name on the next would read as two things.
    @Test func noLineBreaksAfterAnIconsPlace() {
        #expect(PathMarkdown.mark.unicodeScalars.allSatisfy { $0.value == 0x2007 }) // figure space: UAX #14 class GL
    }

    @Test func namesTakeFoldersOnlyWhereTheyEndAlike() {
        #expect(PathMarkdown.names(of: ["a.md", "/x/a.md", "/y/z/a.md"]) == ["a.md": "a.md", "/x/a.md": "x/a.md", "/y/z/a.md": "z/a.md"])
        #expect(PathMarkdown.names(of: [#"C:\\Work\\notes.md"#])[#"C:\\Work\\notes.md"#] == "notes.md")
    }

    @Test func anOptionsValueStaysAsWritten() {
        let names = ["/work/a.log": "a.log"]
        for (line, whole) in [("run --out /work/a.log", true), ("run -o=/work/a.log", true), ("see /work/a.log", false), ("a - /work/a.log", false), ("x--y /work/a.log", false)] {
            let out = PathMarkdown(line).linked(names: names) { _ in true }.markdown
            #expect(out.contains("[/work/a.log](") == whole, "\(line): \(out)")
        }
    }

    @Test func aWrittenLinkToAFileTakesTheMarkToo() {
        let md = "看 [讲义](/work/%E8%AE%B2%E4%B9%89.pdf) 和 [空格](</work/my notes.md>)、[网页](https://example.com/a.pdf)、![图](/work/a.png)、`[x](/work/c.md)`"
        let p = PathMarkdown(md)
        #expect(p.writtenPaths == ["/work/讲义.pdf", "/work/my notes.md"])
        let out = p.linked(marks: { _ in true }) { $0 == "/work/讲义.pdf" }.markdown
        #expect(out.hasPrefix("看 [\(PathMarkdown.mark)讲义](/work/%E8%AE%B2%E4%B9%89.pdf) 和"))
        #expect(p.linked(marks: { _ in true }) { _ in false }.markdown == md)
        #expect(p.linked { _ in true }.markdown.contains("[讲义](")) // no mark unless asked
    }

    /// The words that are bold, italic or struck through, as Markdown reads them.
    private func emphasized(_ markdown: String) throws -> String {
        let words = try AttributedString(markdown: SingleTildeEscape.apply(markdown), options: .init(interpretedSyntax: .full))
        return words.runs.filter { $0.inlinePresentationIntent.map { !$0.isDisjoint(with: [.stronglyEmphasized, .emphasized, .strikethrough]) } ?? false }
            .map { String(words[$0.range].characters) }.joined(separator: "|")
    }

    /// Bold that ends (or starts) in a path right beside a letter would show its asterisks with a link there: the path stays words.
    @Test func linkingChangesNoEmphasis() throws {
        for marks in ["**", "*", "***", "~~"] {
            for (beside, links) in [("里", false), ("x", false), ("3", false), ("🎉", false), ("€", false), ("，", true), ("）", true), (" ", true), ("", true), ("(", true), ("+", true)] {
                let closing = ["\(marks)见 /work/a.md\(marks)\(beside)", "\(marks)见 /work/a.md:12\(marks)\(beside)"]
                for text in marks == "~~" ? closing : closing + ["\(beside)\(marks)src/a.ts 见\(marks)"] { // after a `~` it is no path
                    let p = PathMarkdown(text), out = p.linked { _ in true }.markdown
                    #expect(p.paths.isEmpty != links && out.contains("](persona-path:") == links, "\(text)")
                    #expect(try emphasized(out).replacing("|", with: "") == emphasized(text).replacing("|", with: "") && !emphasized(text).isEmpty, "\(text)")
                }
            }
        }
        // An emoji's selector is what stands beside the marks after it, the emoji's sign beside the ones before it.
        #expect(PathMarkdown("‼️**src/a.ts** 改了").paths.isEmpty && PathMarkdown("**看 src/a.ts**‼️").paths == ["src/a.ts"])
        // The path is a link wherever else it stands.
        #expect(PathMarkdown("- **src/f1.ts**说明\n- **src/f2.ts**：说明").paths == ["src/f2.ts"])
        #expect(PathMarkdown("**见 /work/a.md**里，再看 /work/a.md。").linked { _ in true }.markdown == "**见 /work/a.md**里，再看 [/work/a.md](persona-path:/work/a.md)。")
    }

    /// Where a link changes no emphasis, a mark beside the path is no reason to leave it out.
    @Test(arguments: ["**修改**src/a.ts 的入口", "在**前端**src/app.ts 里", "src/a.ts**已删除**", "看 /work/a.md~谢谢", "**见 /work/a.md 吧**里",
                      "**`/work/a.md`**里", "**看 src/a.ts，再看 src/b.ts**。", "**标题：\nsrc/a.ts**\n后面", "\\**src/a.ts 见"])
    func aMarkBesideAPathDoesNotCostItsLink(_ text: String) throws {
        let p = PathMarkdown(text), out = p.linked { _ in true }.markdown
        #expect(p.spots.count == PathRefs.textRefs(in: text).count && !p.spots.isEmpty, "\(text)")
        #expect(try emphasized(out).replacing("|", with: "") == emphasized(text).replacing("|", with: ""), "\(text)")
    }

    /// A code block above, a long list, a file that is not there: the paragraph is read as it stands, whichever paths are links.
    @Test func aParagraphIsReadAsItStands() throws {
        #expect(PathMarkdown("```sh\nmake\n\nmake test\n```\n**src/a.ts** 是入口").paths == ["src/a.ts"])
        #expect(PathMarkdown("$$\nx\n\ny\n$$\n**src/a.ts** 是入口").paths == ["src/a.ts"])
        let list = (1...160).map { "\($0). **src/feature/part\($0)/index.ts**：这一部分的入口，改了读取的顺序，别的没有动过，测试也一起补上了。" }.joined(separator: "\n")
        #expect(list.utf16.count > 8000 && PathMarkdown(list).spots.count == 40) // as many as an answer has links
        for text in ["**src/a.ts**src/b.ts", "见**src/a.ts 的\n    - 说明** 里"] {
            let p = PathMarkdown(text)
            for there in [["src/a.ts"], ["src/b.ts"], ["src/a.ts", "src/b.ts"]] {
                #expect(try emphasized(p.linked { there.contains($0) }.markdown).replacing("|", with: "") == emphasized(text).replacing("|", with: ""), "\(text) \(there)")
            }
        }
    }

    /// Every item of a list has its links by the same rule, the last as the first.
    @Test func aListIsLinkedAllTheWayDown() {
        for (item, links) in [("- **修改**src/f$.ts 的入口", 1), ("* **修改**src/f$.ts 的入口", 1), ("*   **修改**src/f$.ts 的入口", 1), ("- **src/f$.ts**说明", 0), ("- **src/f$.ts**：说明", 1), ("$. 跑 `make x`，**看 src/f$.ts**，再停", 1)] {
            let list = (1...30).map { item.replacing("$", with: "\($0)") }.joined(separator: "\n")
            #expect(PathMarkdown(list).spots.count == 30 * links, "\(item)")
        }
    }

    /// However long the paragraph, the same words have the same links every time: what is read is counted, not timed.
    @Test(arguments: [300, 1190, 2400, 7900]) func theSameWordsAlwaysHaveTheSameLinks(size: Int) {
        for (beyond, links) in [("里面。", 0), ("，里面。", 5)] {
            let text = (0..<5).map { "先看顺序，**入口在 src/feature/app\($0).ts**\(beyond)" + String(repeating: "补充说明的文字，没有路径也没有标记。", count: max(0, size / 5 - 40) / 18) }.joined()
            #expect((0..<20).allSatisfy { _ in PathMarkdown(text).spots.count == links }, "\(size) \(beyond)")
        }
    }

    /// Whatever stands around the paths, the words that are emphasized are the same with links as without.
    @Test func linkingChangesNoEmphasisInRandomText() throws {
        var state: UInt64 = 7
        func next(_ n: Int) -> Int { state = state &* 6364136223846793005 &+ 1442695040888963407; return Int(state >> 33) % n }
        let pieces = ["**", "**", "*", "***", "~~", "_", "\\*", "src/a.ts", "src/b.ts", "/work/c.md", "/work/d_e.md:3", "里", "见", "word", " ", " ", "，", "（", "）", "`x`", "`/work/a.md`", "\n", "\n- ", "🎉", "3", "[w](https://example.com)"]
        var linked = 0
        for _ in 0..<1500 {
            let text = (0..<(4 + next(9))).map { _ in pieces[next(pieces.count)] }.joined()
            let p = PathMarkdown(text), out = p.linked { _ in true }.markdown
            linked += p.spots.count
            #expect(try emphasized(out).replacing("|", with: "") == emphasized(text).replacing("|", with: ""), "\(text.debugDescription) → \(out.debugDescription)")
        }
        #expect(linked > 800)
    }

    @Test func aReferenceLinkToAFileTakesTheMarkToo() throws {
        let md = "看 [讲义][n] 和 [笔记][]，[网页][w]、`[x][n]`\n\n[n]: </work/讲义 1.pdf> \"标题\"\n[笔记]: /work/a.md:3\n[w]: https://example.com/a.pdf"
        let p = PathMarkdown(md)
        #expect(p.writtenPaths == ["/work/讲义 1.pdf"] && p.paths.isEmpty)
        let out = p.linked(marks: { _ in true }) { _ in true }.markdown
        #expect(out == md.replacing("看 [讲义][n]", with: "看 [\(PathMarkdown.mark)讲义][n]"))
        func links(_ text: String) throws -> [URL] {
            try AttributedString(markdown: text, options: .init(interpretedSyntax: .full)).runs.compactMap { $0.link }
        }
        #expect(try links(out) == links(md) && links(md).count == 3) // all still links, the one whose words are its name too
    }

    @Test func aReferenceIsReadAsMarkdownDoes() throws {
        func paths(_ text: String) -> [String] { PathMarkdown(text).writtenPaths }
        #expect(paths("[a][N  x]\n\n[n X]: /work/a.md") == ["/work/a.md"]) // any case, spaces as one
        #expect(paths("[a][n]\n\n[n]: /work/a.md\n[n]: /work/b.md") == ["/work/a.md"]) // the first counts
        #expect(paths("[n]: /work/a.md 'T'\n[m]: /work/b.md\n\n[a][n] [b][m]") == ["/work/a.md", "/work/b.md"])
        // No definition: words go before it in the paragraph, more after it, a code block, not defined at all.
        for text in ["[a][n] 看\n[n]: /work/a.md", "[a][n]\n\n[n]: /work/a.md 和别的", "[a][n]\n\n```\n[n]: /work/a.md\n```", "[a][n]\n\n#标签\n[n]: /work/a.md", "[a][n]\n\n[n]: /work/a.md \"没写完", "[a][]\n\n[ ]: /work/a.md", "[a][ ]\n\n[ ]: /work/a.md", "[a][n]\n\n    [n]: /work/a.md", "[a][n]"] {
            #expect(paths(text).isEmpty, "\(text)")
            let parsed = try AttributedString(markdown: text, options: .init(interpretedSyntax: .full))
            #expect(!parsed.runs.contains { $0.link != nil }, "\(text)")
        }
    }

    /// `!` right before a link makes it a picture: a path or a code span there stays as it was written.
    @Test func nothingAfterAnExclamationMarkBecomesALink() {
        for text in ["注意!src/a.ts 改了", "注意!/work/a.md", "注意!`/work/a.md`", "**注意!**`make` !`x`"] {
            #expect(!PathMarkdown(text).linked { _ in true }.markdown.contains("!["), "\(text)")
            #expect(!CodeCopyMarkdown.linked(text).contains("!["), "\(text)")
        }
        #expect(PathMarkdown("注意！src/a.ts，! src/b.ts").paths == ["src/a.ts", "src/b.ts"]) // a full-width one is no mark, nor one apart
        #expect(CodeCopyMarkdown.linked("**注意!**`make`").contains("[`make`](persona-copy:make)"))
    }

    @Test func aWrittenLinksPathIsReadAsMarkdownDoes() {
        func paths(_ line: String) -> [String] { PathMarkdown(line).writtenPaths }
        #expect(paths("[a](/work/a.ts:12) [b](/work/b.ts:3-9) [c](/work/c.ts#L4)") == ["/work/a.ts", "/work/b.ts", "/work/c.ts"])
        #expect(paths(#"[a](/work/a.md "Title") [b](</work/my (1).md>) [c](/work/x(2).md)"#) == ["/work/a.md", "/work/my (1).md", "/work/x(2).md"])
        // Not links: a space outside angle brackets, an escaped bracket, code, a picture.
        #expect(paths(#"[a](/work/my notes.md) \[b](/work/b.md) `[c](/work/c.md)` ![d](/work/d.png)"#).isEmpty)
        #expect(paths(#"\\[a](/work/a.md)"#) == ["/work/a.md"]) // an escaped backslash, then a link
    }

    @Test func anOptionsValueNamesNothing() {
        let p = PathMarkdown("run --out /work/x/a.log then see /work/y/a.log")
        #expect(p.paths == ["/work/x/a.log", "/work/y/a.log"] && p.nameable == ["/work/y/a.log"])
        let ns = "--out\u{3000}/work/a.log" as NSString
        #expect(PathMarkdown.isOptionValue(ns, before: 6))
    }

    @Test func aWrittenLinkOpensAtItsLine() throws {
        func local(_ s: String) throws -> String {
            let url = try #require(URL(string: s))
            let (path, line) = try #require(PathLinkURL.local(url))
            return path + " \(line ?? 0)"
        }
        #expect(try local("/work/a.ts:12") == "/work/a.ts 12")
        #expect(try local("/work/a.ts:12:5") == "/work/a.ts 12")
        #expect(try local("src/a.ts#L7-L9") == "src/a.ts 7")
        #expect(try local("/work/a.ts") == "/work/a.ts 0")
        #expect(PathLinkURL.local(try #require(URL(string: "https://example.com/a:12"))) == nil)
    }

    @Test func aPathWhoseNameWaitsKeepsItsCode() {
        let out = PathMarkdown("看 `/work/a.md` 和 `/work/b.md`").linked(plainCode: true, names: ["/work/b.md": "b.md"], marks: { $0 == "/work/b.md" },
                                                                    asCode: { $0 == "/work/a.md" }) { _ in true }.markdown
        #expect(out == "看 [`/work/a.md`](persona-path:/work/a.md) 和 [\(PathMarkdown.mark)b.md](persona-path:/work/b.md)")
    }
}
