package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item
import persona.core.contracts.UndeliveredMessage
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.ChatRow
import persona.core.domain.lines.LineItem

/**
 * #38509 Android Phase 1: failed server undelivered rows merge into the timestamp timeline while only active
 * waiting rows stay anchored at the bottom. These are plain JVM tests of [placeUndelivered].
 */
class ChatUndeliveredPlacementTest {

    private fun userLine(id: String, at: String): ChatLine.Row =
        ChatLine.Row(ChatRow("user", LineItem(Item(id, seq = 1, role = "user", kind = "text", text = id, ts = at))))

    private fun undelivered(
        id: String,
        at: String,
        state: String = "failed",
        reason: String? = null,
        queued: Boolean = false,
    ): UndeliveredMessage =
        UndeliveredMessage(id = id, text = id, at = at, state = state, reason = reason, queued = queued)

    // Timestamps are ten minutes apart, well beyond the two-minute clock slack the line time is adjusted by.
    private val oldLine = userLine("L_old", "2026-12-24T10:00:00Z")
    private val midLine = userLine("L_mid", "2026-12-24T10:10:00Z")
    private val newLine = userLine("L_new", "2026-12-24T10:20:00Z")
    private val newestFirstLines = listOf(newLine, midLine, oldLine)

    @Test fun failedMessageSitsAboveTheFirstNewerLineByTimestamp() {
        val failed = undelivered("f1", "2026-12-24T10:05:00Z")
        val placement = placeUndelivered(newestFirstLines, listOf(failed))

        assertEquals(listOf("f1"), placement.before["L_mid"]?.map { it.id })
        assertTrue(placement.rest.isEmpty())
    }

    @Test fun multipleFailedMessagesLandAtTheirOwnTimelinePositions() {
        val early = undelivered("f_early", "2026-12-24T10:05:00Z")
        val late = undelivered("f_late", "2026-12-24T10:15:00Z")
        val placement = placeUndelivered(newestFirstLines, listOf(early, late))

        assertEquals(listOf("f_early"), placement.before["L_mid"]?.map { it.id })
        assertEquals(listOf("f_late"), placement.before["L_new"]?.map { it.id })
        assertTrue(placement.rest.isEmpty())
    }

    @Test fun severalFailuresSharingOneAnchorKeepStableInputOrder() {
        // All after L_mid's slack-adjusted time (10:08) but before L_new's (10:18), so they share L_new.
        val f1 = undelivered("f1", "2026-12-24T10:12:00Z")
        val f2 = undelivered("f2", "2026-12-24T10:13:00Z")
        val f3 = undelivered("f3", "2026-12-24T10:14:00Z")
        val placement = placeUndelivered(newestFirstLines, listOf(f1, f2, f3))

        // The bucket is ascending (timestamp, input order); the reader renders it reversed above the anchor line.
        assertEquals(listOf("f1", "f2", "f3"), placement.before["L_new"]?.map { it.id })
    }

    @Test fun equalTimestampFailuresKeepDeterministicInputOrder() {
        val a = undelivered("tie_a", "2026-12-24T10:05:00Z")
        val b = undelivered("tie_b", "2026-12-24T10:05:00Z")
        val c = undelivered("tie_c", "2026-12-24T10:05:00Z")
        val placement = placeUndelivered(newestFirstLines, listOf(a, b, c))

        assertEquals(listOf("tie_a", "tie_b", "tie_c"), placement.before["L_mid"]?.map { it.id })
    }

    @Test fun emptyHistoryKeepsEveryRowAtTheBottom() {
        val failed = undelivered("f1", "2026-12-24T10:05:00Z")
        val waiting = undelivered("w1", "2026-12-24T10:06:00Z", state = "waiting")
        val placement = placeUndelivered(emptyList(), listOf(failed, waiting))

        assertTrue(placement.before.isEmpty())
        assertEquals(listOf("f1", "w1"), placement.rest.map { it.id })
    }

    @Test fun onlyWaitingRowsAlwaysStayAnchoredAtTheBottom() {
        val waiting = listOf(
            undelivered("w_send", "2026-12-24T10:01:00Z", state = "waiting"),
            undelivered("w_receipt", "2026-12-24T10:02:00Z", state = "waiting", reason = "awaiting_receipt"),
            undelivered("w_queue", "2026-12-24T10:03:00Z", state = "waiting", queued = true),
        )
        val placement = placeUndelivered(newestFirstLines, waiting)

        assertTrue(placement.before.isEmpty())
        assertEquals(listOf("w_send", "w_receipt", "w_queue"), placement.rest.map { it.id })
    }

    @Test fun mixedTimelineFailuresAndBottomWaiting() {
        val failedOld = undelivered("f_old", "2026-12-24T10:05:00Z")
        val failedNew = undelivered("f_new", "2026-12-24T10:15:00Z")
        val waiting = undelivered("w_now", "2026-12-24T10:25:00Z", state = "waiting", reason = "awaiting_receipt")
        val placement = placeUndelivered(newestFirstLines, listOf(failedOld, waiting, failedNew))

        assertEquals(listOf("f_old"), placement.before["L_mid"]?.map { it.id })
        assertEquals(listOf("f_new"), placement.before["L_new"]?.map { it.id })
        // Waiting is not pulled into the timeline even though it has the newest timestamp.
        assertEquals(listOf("w_now"), placement.rest.map { it.id })
    }

    @Test fun failedRowWithNoNewerLineStaysAtTheBottom() {
        // Latest history line is 10:20 (effective ~10:18 after slack); the failure is later than that.
        val failedAfterHistory = undelivered("f_late", "2026-12-24T10:30:00Z")
        val placement = placeUndelivered(newestFirstLines, listOf(failedAfterHistory))

        assertTrue(placement.before.isEmpty())
        assertEquals(listOf("f_late"), placement.rest.map { it.id })
    }

    @Test fun failedRowWithoutParseableTimeStaysAtTheBottom() {
        val blank = undelivered("f_blank", at = "")
        val garbage = undelivered("f_garbage", at = "not-a-time")
        val placement = placeUndelivered(newestFirstLines, listOf(blank, garbage))

        assertTrue(placement.before.isEmpty())
        assertEquals(listOf("f_blank", "f_garbage"), placement.rest.map { it.id })
    }

    @Test fun receiptExpiredFailureIsPlacedLikeAnyTerminalFailure() {
        val expired = undelivered(
            "exp1",
            "2026-12-24T10:05:00Z",
            state = "failed",
            reason = "receipt_expired",
        )
        val placement = placeUndelivered(newestFirstLines, listOf(expired))

        assertEquals(listOf("exp1"), placement.before["L_mid"]?.map { it.id })
        assertTrue(placement.rest.isEmpty())
    }

    @Test fun everyRowAppearsExactlyOnceWithUniqueStableKeys() {
        val rows = listOf(
            undelivered("f1", "2026-12-24T10:05:00Z"),
            undelivered("w1", "2026-12-24T10:06:00Z", state = "waiting"),
            undelivered("f2", "2026-12-24T10:15:00Z"),
            undelivered("w2", "2026-12-24T10:25:00Z", state = "waiting"),
            undelivered("f3", "2026-12-24T10:30:00Z"),
        )
        val placement = placeUndelivered(newestFirstLines, rows)

        assertEquals(rows.size, placement.size)
        val ids = placement.before.values.flatten().map { it.id } + placement.rest.map { it.id }
        assertEquals(rows.map { it.id }.sorted(), ids.sorted())
        assertEquals(rows.size, ids.toSet().size)
        val keys = ids.map { "undelivered-$it" }
        assertEquals(keys.size, keys.toSet().size)
    }

    @Test fun reversedEmissionOrderPutsWaitingBelowInlineFailures() {
        // Mirrors the reader/listKeys emission: rest (bottom) first, then each newest-first line's bucket.
        val fOld = undelivered("f_old", "2026-12-24T10:05:00Z")
        val fNew = undelivered("f_new", "2026-12-24T10:15:00Z")
        val waiting = undelivered("w_now", "2026-12-24T10:25:00Z", state = "waiting")
        val placement = placeUndelivered(newestFirstLines, listOf(fOld, waiting, fNew))

        val emission = buildList {
            placement.rest.asReversed().forEach { add(it.id) }
            for (line in newestFirstLines) {
                placement.before[line.id].orEmpty().asReversed().forEach { add(it.id) }
            }
        }
        // Bottom-to-top: the waiting row is emitted first (bottom edge), then the failure near the newest line,
        // then the older failure.
        assertEquals(listOf("w_now", "f_new", "f_old"), emission)
    }
}
