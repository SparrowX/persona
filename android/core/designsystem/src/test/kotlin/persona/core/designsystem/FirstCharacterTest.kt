package persona.core.designsystem

import org.junit.Assert.assertEquals
import org.junit.Test

/** A letter avatar's character (#40541): the cases of the web's `first-character.test.ts`, and the ones the shortcut skips. */
class FirstCharacterTest {
    @Test fun takesTheNamesWholeFirstCharacterAsWritten() {
        assertEquals(
            listOf("🦊", "👩‍💻", "🇯🇵", "e\u0301", "s", "李", ""),
            listOf("🦊 Fox", "👩‍💻 dev", "🇯🇵 Tokyo", "e\u0301lan", " sam", "李雷", "  ").map(::firstCharacter),
        )
    }

    /** One UTF-16 unit of "🦊" is the replacement box the avatar used to draw. */
    @Test fun neverReturnsHalfASurrogatePair() {
        for (name in listOf("🦊", "🦊 Fox den", "𠮷野家", "1️⃣ first", "A\u030Angstrom", "é", "Z", "7 days", "李", "李🦊")) {
            val first = firstCharacter(name)
            assertEquals(name, false, first.last().isHighSurrogate() || first.first().isLowSurrogate())
        }
        assertEquals("𠮷", firstCharacter("𠮷野家"))
        assertEquals("1️⃣", firstCharacter("1️⃣ first"))
        assertEquals("A\u030A", firstCharacter("A\u030Angstrom"))
        assertEquals("李", firstCharacter("李🦊"))
        assertEquals("Z", firstCharacter("Z"))
    }

    @Test fun takesSeveralWholeCharactersForTwoLetterInitials() {
        assertEquals("AB", firstCharacters("ABC", 2))
        assertEquals("A", firstCharacters("A", 2))
        assertEquals("🇯🇵A", firstCharacters(" 🇯🇵AB", 2))
        assertEquals("👩‍💻🦊", firstCharacters("👩‍💻🦊x", 2))
        assertEquals("", firstCharacters("   ", 2))
        assertEquals("", firstCharacters("AB", 0))
    }
}
