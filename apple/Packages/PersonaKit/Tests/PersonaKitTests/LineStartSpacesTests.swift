import Foundation
@testable import PersonaKit
import Testing

struct LineStartSpacesTests {
    @Test(arguments: [
        ("one\n**Check** landscape", "one  \n**Check** landscape"),
        ("one\n`make` runs", "one  \n`make` runs"),
        ("one\n[a.ts](persona-path:a) changed", "one  \n[a.ts](persona-path:a) changed"),
        ("one\n*soft* and\n~~gone~~ too", "one  \n*soft* and  \n~~gone~~ too"),
        ("one\n<https://example.com> says", "one  \n<https://example.com> says"),
        ("one\nme@example.com wrote\nwww.example.com has", "one  \nme@example.com wrote  \nwww.example.com has"),
        ("one\n![x^2](persona-math:x) is", "one  \n![x^2](persona-math:x) is"),
        // In an item and a quote, and a line that goes on with one without its mark.
        ("- one\n  **Check** landscape\n- two", "- one  \n  **Check** landscape\n- two"),
        ("1. one\n\n   more\n   `make` runs", "1. one\n\n   more  \n   `make` runs"),
        ("- one\n\n    - two\n      **Check** landscape", "- one\n\n    - two  \n      **Check** landscape"),
        ("1. **Step**\n\n    more\n    **Check** landscape", "1. **Step**\n\n    more  \n    **Check** landscape"),
        ("1. **Step**\n\n    > one\n    > **Check** landscape", "1. **Step**\n\n    > one  \n    > **Check** landscape"),
        ("> Steps:\n    **Build** it\n    **Run** it", "> Steps:  \n    **Build** it  \n    **Run** it"),
        ("> one\n> **Check** landscape\n**and** more", "> one  \n> **Check** landscape  \n**and** more"),
        // A tag's break, a table cell's only one.
        ("| a | b |\n|-|-|\n| one<br>**Check** landscape | `x`<br/>`y` z |", "| a | b |\n|-|-|\n| one<br> **Check** landscape | `x`<br/> `y` z |"),
        ("one<BR />[a](b) c", "one<BR /> [a](b) c"),
        ("**Name:** Ada<br>\n**Age:** 36", "**Name:** Ada<br>  \n**Age:** 36"),
        ("Steps:\n    **Build** it\n    **Run** it", "Steps:  \n    **Build** it  \n    **Run** it"),
        // Tags in a block of code, or closed, are no reason to leave the rest.
        ("one\n**two** three\n\n```html\n<!-- a -->\n*b\n```\n\nfour\n**five** six", "one  \n**two** three\n\n```html\n<!-- a -->\n*b\n```\n\nfour  \n**five** six"),
        ("<!-- one -->\n\ntwo\n**three** four", "<!-- one -->\n\ntwo  \n**three** four"),
        ("ends in \\\\\n**Check** landscape", "ends in \\\\  \n**Check** landscape"),
    ])
    func keepsTheSpaceBehindWhatStartsALine(_ text: String, _ drawn: String) {
        #expect(LineStartSpaces.apply(text) == drawn)
        #expect(LineStartSpaces.apply(drawn) == drawn)
    }

    @Test(arguments: [
        "one\ntwo\n\n**three** four", "one  \n**two** three", "one\\\n**two** three", "**one** two",
        // Code stays as it is written: a block, one in a list or a quote, four spaces in, a span over two lines.
        "```\none\n*two = 3;\n```", "- one\n  ```c\n  a\n  *b = 1;\n  ```", "> ```\n> a\n> [b]\n> ```", "    a\n    *b = 1;", "\ta\n\t[b]",
        "- one\n\n        a\n        *b = 1;", ">     a\n>     *b = 1;", "> one\n>\n>     a\n>     *b = 1;", "> # one\n>     a<br>**b**", ">> one\n>>\n>>     a\n>>     [b]", "1. one\n>\n>     a\n>     [b]", "> one\n>>     a\n>>     [b]", "> - one\n>\n>       a\n>       *b = 1;", "see `a\n*b* c`", "``one<br>**two**``", "-     a\n      [b]<br>`c`",
        // Marks that end what they opened before the tag, and a tag that is none.
        "**one<br>** two", "**one<br>**, two", "one\\<br>**two** three",
        // Pictures alone, side by side; formulas and tags in blocks.
        "![a](b)\n![c](d)\n[![e](f)](g)", "![a](b)\n![c [d]](e_(f).png)", "$$\na\n[b]\n$$", "<div>\none\n**two** three\n</div>", "<br>\n**two** three",
        "<!-- one\n\ntwo\n**three** four -->", "<pre>\none\n\ntwo\n**three** four\n</pre>", "- one\n\n      - two\n      *b = 1;", "***\n    - one\n    *b = 1;<br>**c**", "| a |\n|-|\n    one\n    *b = 1;", "- one\n# two\n    three\n    *b = 1;",
        "one\r\n**two** three", "",
    ])
    func leavesTheRest(_ text: String) {
        #expect(LineStartSpaces.apply(text) == text)
    }

    /// A reply as it streams in: a line does not change once the next has its first letter, and none is added or taken away.
    @Test func aStreamedReplyKeepsItsLines() {
        let reply = "one two\n**Check** landscape\n- item\n  `make` runs\n> said\n> **so** it is\n\n| a |\n|-|\n| b<br>**c** d |"
        for n in 0...reply.count {
            let sofar = String(reply.prefix(n)), drawn = LineStartSpaces.apply(sofar)
            #expect(drawn.split(separator: "\n", omittingEmptySubsequences: false).count == sofar.split(separator: "\n", omittingEmptySubsequences: false).count)
            #expect(drawn.filter { $0 != " " } == sofar.filter { $0 != " " })
        }
    }
}
