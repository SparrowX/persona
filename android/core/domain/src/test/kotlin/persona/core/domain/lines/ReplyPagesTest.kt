package persona.core.domain.lines

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item
import persona.core.contracts.Visualization

/**
 * The HTML pages a turn's replies show (`visualization` items, #41216): part of the answer, never a step of the work
 * (super rule 2). One shown on the way stands before the last words, one of the last words after them.
 */
class ReplyPagesTest {
    private fun item(seq: Int, kind: String, role: String = "assistant", text: String? = null, part: Int = 0, tool: String? = null, id: String? = null) =
        LineItem(Item("$seq#$part", seq, role = role, kind = kind, text = text, toolUseId = id, toolName = tool,
            visualization = if (kind == "visualization") Visualization("page-$seq.html") else null))

    private fun kinds(lines: List<ChatLine>) = lines.map { line ->
        when (line) {
            is ChatLine.Row -> line.row.type + " " + line.id
            is ChatLine.Work -> "work " + line.steps.size
            else -> line::class.simpleName
        }
    }

    private val asked = item(1, "text", "user", "Which region is slow?")
    private val work = listOf(item(2, "tool_use", tool = "Bash", id = "t"), item(3, "tool_result", "user", "ok", id = "t"))

    @Test fun aReplysPagesFollowItsWords() {
        val lines = chatLines(listOf(asked) + work + item(4, "text", text = "Europe is.") + item(4, "visualization", part = 1) +
            item(4, "visualization", part = 2)).lines
        assertEquals(listOf("user 1#0", "work 1", "reply 4#0", "visualization 4#1", "visualization 4#2"), kinds(lines))
    }

    @Test fun aPageShownOnTheWayStaysOutOfTheWork() {
        val lines = chatLines(listOf(asked, item(2, "text", text = "The first numbers:"), item(2, "visualization", part = 1)) +
            item(3, "tool_use", tool = "Bash", id = "t") + item(4, "tool_result", "user", "ok", id = "t") + item(5, "text", text = "Europe is.")).lines
        assertEquals(listOf("user 1#0", "work 2", "visualization 2#1", "reply 5#0"), kinds(lines))
    }

    @Test fun aPageAloneIsAnAnswer() {
        val snapshot = chatLines(listOf(asked, item(2, "visualization")))
        assertEquals(listOf("user 1#0", "visualization 2#0"), kinds(snapshot.lines))
        assertTrue(snapshot.lines.none { it is ChatLine.EmptyResponse })
    }
}
