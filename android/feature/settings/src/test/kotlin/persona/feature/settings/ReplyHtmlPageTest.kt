package persona.feature.settings

import androidx.compose.material3.Text
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.designsystem.PersonaTheme

/**
 * What of a reply's HTML page (#41216) needs no real WebView: Robolectric has none that runs one. The page itself, its
 * height, colors and full screen are [ReplyHtmlPageInstrumentedTest]'s, the sandbox [AssistantHtmlSecurityInstrumentedTest]'s.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class ReplyHtmlPageTest {
    @get:Rule val rule = createComposeRule()

    @After fun noPlaceIsKept() = assertEquals(0, AssistantHtmlSandbox.running.get())

    @Test fun aDeviceThatCannotRunPagesSaysSo() {
        rule.setContent { PersonaTheme { ReplyHtmlPage("Latency", "<h1>Latency</h1>", fullScreen = false) {} } }
        rule.onNodeWithText("This page can't run on this device.").assertExists()
    }

    /** Only so many pages run at once: one more waits, takes a place when one is free, and gives it back when it leaves. */
    @Test fun aPageTakesAPlaceWhenOneIsFree() {
        repeat(AssistantHtmlSandbox.MostRunning) { assertTrue(AssistantHtmlSandbox.claim()) }
        var wanted by mutableStateOf(true)
        val said = mutableListOf<String>()
        rule.setContent {
            val words = when (rememberRunningPlace(wanted)) { true -> "runs"; false -> "waits"; null -> "has not asked" }
            SideEffect { said += words }
            Text(words)
        }
        rule.onNodeWithText("waits").assertExists()

        AssistantHtmlSandbox.release()
        rule.mainClock.advanceTimeBy(1_100)
        rule.onNodeWithText("runs").assertExists()
        assertEquals(AssistantHtmlSandbox.MostRunning, AssistantHtmlSandbox.running.get())

        wanted = false
        rule.onNodeWithText("has not asked").assertExists()
        repeat(AssistantHtmlSandbox.MostRunning - 1) { AssistantHtmlSandbox.release() }
        // With a place free from the start nothing says that it waits, not even for a frame.
        rule.waitForIdle()
        said.clear()
        wanted = true
        rule.onNodeWithText("runs").assertExists()
        assertFalse("$said", "waits" in said)
        wanted = false
        rule.waitForIdle()
    }

    @Test fun aPageTakesTheColorOfWhatItLiesOn() {
        var plain: HtmlThemeTokens? = null
        rule.setContent { PersonaTheme { plain = HtmlThemeTokens.from(PersonaTheme.palette, PersonaTheme.shapes) } }
        val card = requireNotNull(plain)
        val laid = card.on(Color(0xFF123456))
        assertEquals("#123456", laid.variables["--p-surface"])
        assertEquals(card.variables - "--p-surface", laid.variables - "--p-surface")
        assertTrue(laid.toCssStyleBlock().contains("--p-surface:#123456;"))
    }
}
