package persona.feature.chat

import persona.core.contracts.Item
import persona.core.contracts.MessageEcho
import persona.core.contracts.UndeliveredMessage
import persona.core.contracts.parseTime
import persona.core.domain.lines.ChatLine

/**
 * Where the hub's `Session.undelivered` rows belong in the reversed chat list (#38509, Android Phase 1).
 *
 * The reader renders [lines] newest-first in a `reverseLayout` column, so index zero is the bottom/newest edge.
 * Active waiting rows stay anchored at that edge in [rest]. A terminal row (`state == "failed"`, which also covers
 * `reason == receipt_expired`) is placed immediately above the first newer owner line whose timestamp is after its
 * own `at`, using the same clock-slack rule as [persona.core.domain.lines.placeFailed]. A terminal row with no
 * usable time or no newer line stays in [rest] as the newest thing in the conversation.
 *
 * Every input row appears in exactly one bucket, and [before] lists keep the input order for equal timestamps, so
 * the generated `undelivered-<id>` keys stay stable and unique when a row moves between the buckets.
 */
internal data class UndeliveredPlacement(
    val before: Map<String, List<UndeliveredMessage>>,
    val rest: List<UndeliveredMessage>,
) {
    val size: Int get() = before.values.sumOf { it.size } + rest.size
}

/**
 * Splits [rows] into inline placements keyed by the owner line id they sit above and the bottom-anchored [rest].
 *
 * [linesNewestFirst] is the same order `ChatPageReaderContent` iterates. The comparison walks them oldest-first so
 * `firstOrNull { it.time > at }` is the chronologically nearest later line.
 */
internal fun placeUndelivered(
    linesNewestFirst: List<ChatLine>,
    rows: List<UndeliveredMessage>,
): UndeliveredPlacement {
    val lineTimesOldestFirst = linesNewestFirst.asReversed().mapNotNull { line ->
        undeliveredLineTimeMillis(line)?.let { line.id to it }
    }
    val before = LinkedHashMap<String, MutableList<UndeliveredMessage>>()
    val placedIndexes = HashSet<Int>()
    // Sort terminal rows by (timestamp, original index): equal timestamps keep server/input order, and the index
    // tie-break is what makes several failures sharing one anchor deterministic.
    val terminal = rows.mapIndexedNotNull { index, row ->
        if (!row.gaveUp) return@mapIndexedNotNull null
        val at = row.at.takeIf { it.isNotEmpty() }?.let { parseTime(it)?.toEpochMilli() } ?: return@mapIndexedNotNull null
        TerminalRow(index, at, row)
    }.sortedWith(compareBy({ it.at }, { it.index }))
    for (terminalRow in terminal) {
        val anchor = lineTimesOldestFirst.firstOrNull { (_, lineTime) -> lineTime > terminalRow.at } ?: continue
        before.getOrPut(anchor.first) { mutableListOf() }.add(terminalRow.message)
        placedIndexes.add(terminalRow.index)
    }
    // Filtering in original order keeps the anchored waiting rows exactly where they were relative to one another.
    val rest = rows.filterIndexed { index, _ -> index !in placedIndexes }
    return UndeliveredPlacement(before, rest)
}

private data class TerminalRow(val index: Int, val at: Long, val message: UndeliveredMessage)

/**
 * Timestamp of an owner line for placement. This mirrors the cross-device fallback in
 * `persona.core.domain.lines.placeFailed`: a line written on another computer carries the computer clock, so the
 * hub time is read with the same slack subtracted. Local `writtenAt` overrides do not exist for server rows.
 */
private fun undeliveredLineTimeMillis(line: ChatLine): Long? {
    fun sent(item: Item): Long? {
        val at = item.ts?.let { parseTime(it)?.toEpochMilli() } ?: return null
        return at - MessageEcho.CLOCK_SLACK_MILLIS
    }
    return when (line) {
        is ChatLine.Row -> if (line.row.type == "user" ||
            (line.row.type == "image" && line.row.item?.item?.role == "user")
        ) {
            line.row.item?.item?.let(::sent)
        } else {
            null
        }
        is ChatLine.UserImages -> line.images.firstNotNullOfOrNull { sent(it.item) }
        else -> null
    }
}
