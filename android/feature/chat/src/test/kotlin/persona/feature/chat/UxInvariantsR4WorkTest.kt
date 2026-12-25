package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item

/**
 * Wave 1 B4c (#40625) Android R4 coverage: main-thread work is bounded and does not grow with chat size or history
 * length. Drives the real MarkdownPrewarm split cache with a large history and a streaming final reply.
 */
class UxInvariantsR4WorkTest {
    @Test fun largeHistoryPrewarmReusesEveryUnchangedReplyWhenTheLastOneStreams() {
        val items = buildList {
            for (i in 1..5000) {
                if (i % 5 == 0) add(Item("u$i", i, role = "user", kind = "text", text = "Question $i"))
                else add(Item("a$i", i, role = "assistant", kind = "text", text = "Reply $i with **markdown** and `code`."))
            }
            add(Item("a-last", 5001, role = "assistant", kind = "text", text = "Streaming reply"))
        }
        val prewarm = MarkdownPrewarm(limit = 80)
        val first = prewarm.split(items)
        val firstAll = first.first + first.second
        assertTrue("prewarm is bounded by the reply limit", firstAll.size <= 80)
        assertEquals("Streaming reply", firstAll.first { it.key.startsWith("a-last/") }.text)

        // The last reply streams: only its MarkdownText is split again; all other 79 replies are the same objects.
        val streamed = items.dropLast(1) + items.last().copy(text = "Streaming reply with more words")
        val second = prewarm.split(streamed)
        val secondAll = second.first + second.second
        assertEquals(firstAll.size, secondAll.size)
        val firstOthers = firstAll.filterNot { it.key.startsWith("a-last/") }
        val secondOthers = secondAll.filterNot { it.key.startsWith("a-last/") }
        assertEquals(firstOthers.size, secondOthers.size)
        for (i in firstOthers.indices) assertSame("unchanged reply $i is not re-split", firstOthers[i], secondOthers[i])
        assertEquals("Streaming reply with more words", secondAll.first { it.key.startsWith("a-last/") }.text)
    }
}
