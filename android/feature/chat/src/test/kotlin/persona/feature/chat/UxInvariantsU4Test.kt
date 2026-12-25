package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.chatlist.ChatListWindow
import persona.core.contracts.Item
import persona.core.contracts.MessageEcho
import persona.core.contracts.SessionKey
import persona.core.contracts.api.DeliveryState
import persona.core.contracts.api.OutboxMessage
import persona.core.domain.chatBubbles

/**
 * Wave 1 B4c (#40625) Android U4 coverage: "History scroll, send and undo."
 *
 * Drives the real ChatListWindow frozen-window state machine and the real optimistic-send reconciliation helpers:
 * - reading history keeps the frozen window and counts newer messages without moving the viewport;
 * - follow() resumes following only after the reader chooses it;
 * - optimistic sends reconcile 1:1 with their authoritative echo, including case-variant client_msg_id, without
 *   duplicates or flicker.
 *
 * Archive Undo is covered by the existing feature/assistant suites:
 * ConversationArchiveCoordinatorTest, AssistantArchiveRaceRegressionTest and AssistantArchiveUndoShotsTest.
 */
class UxInvariantsU4Test {
    private data class Msg(val id: String, val seq: Int, val incoming: Boolean = true)

    private val window = ChatListWindow<Msg>({ it.id }, compareBy { it.seq }, { it.incoming })
    private val initial = (1..50).map { Msg("m$it", it) }

    @Test fun readingHistoryKeepsItsAnchorAndCountsNewMessagesWithoutStealingControl() {
        window.freeze(initial)
        assertTrue(window.isFrozen)

        val live = initial + (51..60).map { Msg("m$it", it) }
        assertEquals("a frozen window never jumps to newer history", initial, window.items(live))
        assertTrue("newer messages are withheld while reading", window.hasWithheld(live))
        assertEquals(
            "messages newer than the reading boundary are counted",
            10,
            window.newMessageCount(live, below = initial[39], lastRead = initial[49]),
        )
        assertEquals("initial window values stay untouched", initial, window.items(live))

        // The reader explicitly advances to the withheld end: the new boundary admits them and keeps following held.
        assertTrue(window.advance(live))
        val advanced = window.items(live)
        assertEquals(live, advanced)
        assertFalse("no newer messages remain after the advance", window.hasWithheld(live))
        assertTrue("the window stays frozen until the reader returns to the latest", window.isFrozen)

        // Returning to the latest resumes following.
        window.follow()
        assertFalse(window.isFrozen)
        assertEquals(live, window.items(live))
    }

    @Test fun optimisticSendReconcilesOneToOneWithCaseVariantEchoAndWithdrawnQueue() {
        val key = SessionKey("m1", "s1")
        val outbox = listOf(
            OutboxMessage("c1-lower", key, "Book the tickets.", DeliveryState.Sending),
            OutboxMessage("c2-lower", key, "Pack the jackets.", DeliveryState.Queued),
        )
        // Before the authoritative echo both optimistic bubbles are visible once each.
        assertEquals(listOf("c1-lower", "c2-lower"), chatBubbles(outbox, key, emptyList()).map { it.clientMessageId })

        // The hub echoes the first message with a case-variant client_msg_id and the second with its own id.
        val items = listOf(
            Item("line-1#0", 1, role = "user", kind = "text", text = "Book the tickets.", clientMsgId = "C1-LOWER"),
            Item("c2-lower", 2, role = "user", kind = "text", text = "Pack the jackets."),
        )
        assertEquals("both optimistic bubbles reconcile 1:1 with their echoes", emptyList<String>(), chatBubbles(outbox, key, items).map { it.clientMessageId })
        assertTrue("MessageEcho matches the case-variant tag", MessageEcho.carries(items.first(), "c1-lower"))
        assertTrue("MessageEcho matches the own-id echo", MessageEcho.carries(items.last(), "c2-lower"))

        // A withdrawn queued message removes only its own optimistic bubble (case-insensitive).
        val queued = listOf(
            OutboxMessage("C3", key, "Take this back", DeliveryState.Queued),
            OutboxMessage("c4", key, "Still queued", DeliveryState.Queued),
        )
        assertEquals(
            listOf("c4"),
            chatBubbles(queued, key, emptyList(), withdrawnQueuedIds = listOf("c3")).map { it.clientMessageId },
        )
    }
}
