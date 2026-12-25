package persona.core.designsystem

import java.text.BreakIterator
import java.util.Locale

/**
 * [name]'s first character as written, for a letter avatar: a whole emoji, flag, joined emoji or accented letter, never
 * half of one; "" for a blank name. The web's `firstCharacter()` (`web/src/lib/first-character.ts`).
 */
fun firstCharacter(name: String): String = firstCharacters(name, 1)

/** The first [count] whole characters of [text], trimmed: an avatar's one or two letters. */
fun firstCharacters(text: String, count: Int): String {
    val trimmed = text.trim()
    if (trimmed.isEmpty() || count <= 0) return ""
    // The usual name starts with a plain letter followed by another: no boundary can fall inside either, so the avatar
    // of every row of a list does not build a boundary iterator.
    if (count == 1 && trimmed[0].standsAlone() && (trimmed.length == 1 || trimmed[1].standsAlone())) return trimmed.substring(0, 1)
    val boundaries = BreakIterator.getCharacterInstance(Locale.ROOT).apply { setText(trimmed) }
    var end = 0
    repeat(count) {
        val next = boundaries.next()
        if (next == BreakIterator.DONE) return trimmed
        end = next
    }
    return trimmed.substring(0, end)
}

/**
 * Latin letters, digits and punctuation below the combining marks (U+0300), and the CJK unified ideographs: each is a
 * character of its own, and none joins the one before it.
 */
private fun Char.standsAlone(): Boolean = code < 0x300 || code in 0x4E00..0x9FFF
