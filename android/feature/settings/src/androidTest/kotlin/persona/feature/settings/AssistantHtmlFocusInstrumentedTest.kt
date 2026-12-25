package persona.feature.settings

import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsNotFocused
import androidx.compose.ui.test.click
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import persona.core.contracts.api.ExtensionView
import persona.core.contracts.api.ExtensionViewItem
import persona.core.contracts.api.ExtensionViewSection
import persona.core.designsystem.PersonaTheme
import persona.core.domain.views.AssistantCard

/** A tap gives an assistant's HTML card the focus, and its page goes and comes back without the chat failing (#41468). */
@RunWith(AndroidJUnit4::class)
class AssistantHtmlFocusInstrumentedTest {
    @get:Rule(order = 0) val touch = TouchMode()
    @get:Rule(order = 1) val rule = createAndroidComposeRule<ComponentActivity>()

    /** A page that asks for the full screen itself, the way MCP Apps do, once its button is tapped. */
    private val html = "<button id=\"more\" style=\"width:100%;height:240px\">More</button><script>document.getElementById('more').onclick=function(){" +
        "document.title='tapped';if(window.wantsAll)window.postMessage({jsonrpc:'2.0',id:1,method:'ui/request-display-mode',params:{mode:'fullscreen'}},'*')}</script>"

    private fun show() {
        val item = ExtensionViewItem("html", key = "guide", title = "Guide", html = html)
        val card = AssistantCard(root = ExtensionView(sections = listOf(ExtensionViewSection(items = listOf(item)))), pages = emptyMap(),
            fallback = "fallback text", actions = emptyMap(), html = emptyList())
        val bridge = HtmlBridgeHost(reply = null, open = { _, _ -> })
        rule.setContent { PersonaTheme { PageInAChat { Box(Modifier.testTag("card")) { AssistantHtmlItem(item, card, Modifier, bridge) } } } }
        drawn()
    }

    private fun drawn() = rule.waitUntil(15_000) { rule.pages().isNotEmpty() && rule.inPage("typeof document.getElementById('more')?.onclick") == "function" }

    private fun gone() = rule.waitUntil(5_000) { rule.pages().isEmpty() }

    private fun closeFullScreen() {
        rule.onNodeWithContentDescription("Close full screen").performClick()
        rule.onNodeWithTag("composer").assertIsNotFocused()
        drawn()
    }

    @Test fun aCardThatWasTappedOpensFullScreenAndComesBack() {
        show()
        repeat(2) {
            rule.tapPage("card")
            rule.onNodeWithContentDescription("Full screen").performClick()
            gone()
            closeFullScreen()
        }
    }

    @Test fun aPageThatAsksForTheFullScreenGetsIt() {
        show()
        rule.inPage("window.wantsAll=true")
        rule.onNodeWithTag("card").performTouchInput { click(center) } // the card's own page goes with the tap
        gone()
        closeFullScreen()
    }

    @Test fun aCardThatWasTappedStopsAndStartsAgain() {
        show()
        repeat(2) {
            rule.tapPage("card")
            rule.onNodeWithText("Retry").performClick()
            rule.waitUntil(15_000) { rule.pages().isNotEmpty() && rule.inPage("document.title") != "tapped" }
            drawn()
        }
        rule.tapPage("card")
        rule.onNodeWithText("Stop").performClick()
        gone()
        rule.onNodeWithTag("composer").assertIsNotFocused()
    }
}
