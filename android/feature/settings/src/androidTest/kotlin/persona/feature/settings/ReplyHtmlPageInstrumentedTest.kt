package persona.feature.settings

import androidx.activity.ComponentActivity
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsNotFocused
import androidx.compose.ui.test.hasScrollAction
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeDown
import androidx.compose.ui.test.swipeUp
import androidx.compose.ui.unit.Dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import kotlin.math.abs
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import persona.core.designsystem.JCard
import persona.core.designsystem.PersonaTheme

/**
 * A reply's HTML page (#41216) in a real WebView, in a row of a list as a chat has it: its height, its colors in light and
 * dark, its full screen after a tap in it, the end of its process, and that nothing in it answers.
 */
@RunWith(AndroidJUnit4::class)
class ReplyHtmlPageInstrumentedTest {
    @get:Rule(order = 0) val touch = TouchMode()
    @get:Rule(order = 1) val rule = createAndroidComposeRule<ComponentActivity>()

    private var dark by mutableStateOf(false)
    private var html by mutableStateOf("")
    private var fullScreen by mutableStateOf(false)
    private var surface = 0

    /** As an agent's page asks for colors: by the names the app gives, on a body without a margin. A tap anywhere in it is noted. */
    private fun page(height: Int, more: String = "") = "<!doctype html><html><head><style>body{margin:0;background:var(--p-surface);color:var(--p-ink)}" +
        "#box{height:${height}px}</style></head><body onclick=\"document.body.dataset.tapped='yes'\"><div id=\"box\">page</div>$more</body></html>"

    private fun show(first: String) {
        html = first
        rule.setContent {
            PersonaTheme(darkTheme = dark) {
                val palette = PersonaTheme.palette
                surface = palette.surface.compositeOver(palette.background).toArgb()
                PageInAChat { JCard(Modifier.testTag("card"), padding = Dp(0f)) { ReplyHtmlPage("Latency", html, fullScreen) { fullScreen = it } } }
            }
        }
    }

    private fun cardHeightDp(): Float = rule.onNodeWithTag("card").fetchSemanticsNode().size.height / rule.density.density

    private fun drawn(height: Int) = rule.waitUntil(15_000) { rule.pages().isNotEmpty() && abs(cardHeightDp() - height) < 1.5f }

    /** A finger in the page: it has the focus, and it heard it. */
    private fun tapInThePage() {
        rule.tapPage("card")
        rule.waitUntil(10_000) { rule.inPage("document.body.dataset.tapped") == "yes" }
    }

    private fun hex(argb: Int) = String.format("#%06x", argb and 0xFFFFFF)

    @Test fun aPageIsAsTallAsWhatItDraws() {
        show(page(300))
        drawn(300)
        // What it draws grows, as after a tap in it: the card follows.
        rule.inPage("document.getElementById('box').style.height='420px'")
        rule.waitUntil(5_000) { abs(cardHeightDp() - 420) < 1.5f }
    }

    @Test fun aPageTallerThanACardIsCutAndOpensWhole() {
        show(page(2_000))
        rule.waitUntil(15_000) { cardHeightDp() > AssistantHtmlSandbox.MaxHeightDp }
        val cut = cardHeightDp()
        rule.onNodeWithText("See the whole page").performScrollTo().performClick()
        rule.waitUntil(5_000) { fullScreen }
        rule.waitUntil(5_000) { rule.pages().isEmpty() } // the card's own page rests while the other fills the screen
        assertEquals(cut, cardHeightDp(), 1.5f)
    }

    /** The page had the focus as its view went, and the chat's next frame failed. */
    @Test fun aPageThatWasTappedOpensWholeAndComesBack() {
        show(page(300))
        repeat(2) {
            drawn(300)
            tapInThePage()
            rule.runOnIdle { fullScreen = true }
            rule.onNodeWithContentDescription("Close full screen").assertExists()
            rule.waitUntil(5_000) { rule.pages().isEmpty() }
            assertEquals("the words around it stay where they are", 300f, cardHeightDp(), 1.5f)
            rule.onNodeWithContentDescription("Close full screen").performClick()
            rule.waitUntil(5_000) { !fullScreen }
            rule.onNodeWithTag("composer").assertIsNotFocused()
        }
        drawn(300)
        rule.onNode(hasScrollAction()).performTouchInput { swipeDown(); swipeUp() }
        rule.waitForIdle()
    }

    @Test fun aPageFollowsTheAppsTheme() {
        show(page(300, "<script>document.title=getComputedStyle(document.documentElement).getPropertyValue('--p-surface').trim()</script>"))
        rule.waitUntil(15_000) { rule.pages().isNotEmpty() && rule.inPage("document.title") == hex(surface) }
        tapInThePage()
        val light = surface
        dark = true
        rule.waitForIdle()
        assertNotEquals(light, surface)
        // Started again: its script reads the colors there are now.
        rule.waitUntil(15_000) { rule.pages().isNotEmpty() && rule.inPage("document.title") == hex(surface) }
        rule.onNodeWithTag("composer").assertIsNotFocused()
    }

    /** The system may end the page's process for its memory: the card says so, and starts the page again when asked. */
    @Test fun aPageWhoseProcessEndsSaysSoAndStartsAgain() {
        show(page(300))
        drawn(300)
        tapInThePage()
        InstrumentationRegistry.getInstrumentation().runOnMainSync { rule.pages().single().webViewRenderProcess?.terminate() }
        rule.waitUntil(10_000) { rule.onAllNodesWithText("Page stopped").fetchSemanticsNodes().isNotEmpty() }
        rule.waitUntil(5_000) { rule.pages().isEmpty() }
        assertEquals("the card keeps its room", 300f, cardHeightDp(), 1.5f)
        rule.onNodeWithText("Retry").performClick()
        rule.waitUntil(15_000) { rule.pages().isNotEmpty() && rule.inPage("document.getElementById('box').textContent") == "page" }
        rule.onNodeWithText("Page stopped").assertDoesNotExist()
    }

    /** persona.reply and persona.open belong to an assistant's cards: a page of a reply gets no answer and shows no question. */
    @Test fun nothingInThePageAnswers() {
        show(page(300, "<script>persona.reply('Do it');persona.open('https://example.com');document.title='asked'</script>"))
        rule.waitUntil(15_000) { rule.pages().isNotEmpty() && rule.inPage("document.title") == "asked" }
        rule.waitForIdle()
        rule.onNodeWithText("Do it", substring = true).assertDoesNotExist()
        rule.onNodeWithText("example.com", substring = true).assertDoesNotExist()
    }
}
