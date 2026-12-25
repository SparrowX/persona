package persona.feature.settings

import android.view.View
import android.view.ViewGroup
import android.webkit.WebView
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.click
import androidx.compose.ui.test.junit4.AndroidComposeTestRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.dp
import androidx.test.platform.app.InstrumentationRegistry
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference
import org.junit.Assert.assertTrue
import org.junit.rules.ExternalResource

/**
 * As on a phone: a tap gives a page the focus, and nothing but a text field takes it over. Ordered before the rule that makes
 * the window, which learns the mode then.
 */
class TouchMode : ExternalResource() {
    override fun before() = InstrumentationRegistry.getInstrumentation().setInTouchMode(true)
}

/** A list as a chat's, newest first, with [card] in its newest row and a composer below: what a page's focus does shows only there. */
@Composable
internal fun PageInAChat(card: @Composable () -> Unit) {
    Column(Modifier.fillMaxSize()) {
        LazyColumn(Modifier.weight(1f), reverseLayout = true) {
            items(30) { row ->
                Column {
                    Text("Line $row")
                    if (row == 0) card()
                }
            }
        }
        BasicTextField("", {}, Modifier.fillMaxWidth().height(48.dp).testTag("composer"))
    }
}

/** The pages in the activity's window; one that fills the screen has a window of its own. */
internal fun AndroidComposeTestRule<*, out ComponentActivity>.pages(root: View? = activity.window.decorView): List<WebView> = when (root) {
    is WebView -> listOf(root)
    is ViewGroup -> (0 until root.childCount).flatMap { pages(root.getChildAt(it)) }
    else -> emptyList()
}

/** What [script] gives in the one page there is. */
internal fun AndroidComposeTestRule<*, out ComponentActivity>.inPage(script: String): String {
    val answer = AtomicReference("")
    val done = CountDownLatch(1)
    InstrumentationRegistry.getInstrumentation().runOnMainSync {
        pages().single().evaluateJavascript(script) { answer.set(it); done.countDown() }
    }
    assertTrue("the page answers", done.await(10, TimeUnit.SECONDS))
    return answer.get().trim('"')
}

/** A finger in the middle of the node with [tag], which is a page: the page has the focus after it. */
internal fun AndroidComposeTestRule<*, out ComponentActivity>.tapPage(tag: String) {
    onNodeWithTag(tag).performTouchInput { click(center) }
    waitUntil(10_000) { runOnIdle { pages().single().hasFocus() } }
}
