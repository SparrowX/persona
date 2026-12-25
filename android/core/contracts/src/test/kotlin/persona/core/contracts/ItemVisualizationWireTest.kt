package persona.core.contracts

import kotlinx.serialization.encodeToString
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/** An HTML page a reply shows (#41216): the item keeps its kind and says what the page is called. */
class ItemVisualizationWireTest {
    private fun item(page: String) = JsonCodec.decodeFromString<Item>(
        """{"id":"a1#1","seq":2,"role":"assistant","kind":"visualization","visualization":$page}""")

    @Test fun aPageIsNamedByItsTitleElseItsFile() {
        val orca = item("""{"path":"latency-by-region.html","title":" Latency\n by region "}""")
        assertEquals("visualization", orca.kind)
        assertEquals("Latency by region", orca.visualization?.name)
        assertEquals("chart.html", item("""{"path":"/home/example/.codex/visualizations/2026/12/24/s1/chart.html","mode":"wide"}""").visualization?.name)
        assertEquals("errors.html", item("""{"path":"C:\\pages\\errors.html","title":""}""").visualization?.name)
        assertEquals(orca, JsonCodec.decodeFromString<Item>(JsonCodec.encodeToString(orca)))
    }

    /** The room a page was made for is one of a few; a value from a newer hub is none of them. */
    @Test fun aPagesModeIsKnownOrUnknown() {
        fun mode(field: String) = item("""{"path":"a.html"$field}""").visualization?.mode
        assertEquals(listOf("regular", "wide", "unknown", "regular"), listOf(mode(""), mode(""","mode":"wide""""), mode(""","mode":"tall""""), mode(""","mode":7""")))
    }

    @Test fun otherItemsHaveNone() {
        assertNull(JsonCodec.decodeFromString<Item>("""{"id":"a1#0","kind":"text","text":"Hi"}""").visualization)
    }
}
