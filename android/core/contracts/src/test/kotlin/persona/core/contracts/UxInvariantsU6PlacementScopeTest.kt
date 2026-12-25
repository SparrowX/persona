package persona.core.contracts

import java.io.File
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.generated.UIPlacementScope

/**
 * Wave 1 B4c (#40625) Android U6 coverage: "Core UI governance."
 *
 * Replays every accepted and rejected scope id in spec/fixtures/ui-placements/scope-ids.json through Android's real
 * scope-precedence helper (`uiPlacementScopeLayers`, UIPlacementPreset.kt:338-346), which also backs the Compact
 * Focus preset and the client-scope checks. Existing Android coverage for upgrades.json, entry-presentation.json and
 * wire.json stays in UIPlacementProjectionTest and UIPlacementEventsTest.
 */
class UxInvariantsU6PlacementScopeTest {
    private fun repoRoot(): File {
        val configured = System.getProperty("persona.repo.root")?.takeIf(String::isNotBlank)?.let(::File)
        if (configured != null && configured.isDirectory) return configured
        return generateSequence(File("").absoluteFile) { it.parentFile }
            .firstOrNull { File(it, ".git").exists() && File(it, "android").isDirectory }
            ?: error("Cannot locate the repository root; set persona.repo.root")
    }

    @Test fun everyScopeIdFixtureCaseMatchesAndroidScopePrecedence() {
        val file = File(repoRoot(), "spec/fixtures/ui-placements/scope-ids.json")
        assertTrue("the checked-in scope fixture is required", file.isFile)
        val cases = JsonCodec.parseToJsonElement(file.readText()).jsonObject.getValue("cases").jsonArray.map { it.jsonObject }
        assertTrue("the scope fixture has cases", cases.isNotEmpty())
        assertTrue(cases.any { it.getValue("valid").jsonPrimitive.boolean })
        assertTrue(cases.any { !it.getValue("valid").jsonPrimitive.boolean })

        for (case in cases) {
            val raw = case.getValue("input").jsonPrimitive.content
            val valid = case.getValue("valid").jsonPrimitive.boolean
            val scope = UIPlacementScope(raw)
            val layers = uiPlacementScopeLayers(scope)
            if (!valid) {
                assertTrue("$raw must be rejected by Android scope layering", layers.isEmpty())
                continue
            }
            assertTrue("$raw must be accepted", layers.isNotEmpty())
            assertEquals("$raw: global is the shared root", GlobalPlacementScope, layers.first())
            assertEquals("$raw: the client scope is the narrowest layer", scope, layers.last())
            when (raw) {
                "global" -> assertEquals(listOf(scope), layers)
                "compact", "regular" -> assertEquals(listOf(GlobalPlacementScope, scope), layers)
                else -> {
                    val form = raw.substringAfter(':')
                    assertEquals(listOf(GlobalPlacementScope, UIPlacementScope(form), scope), layers)
                    assertEquals("$raw: no unexpected middle layers", 3, layers.size)
                }
            }
        }
    }
}
