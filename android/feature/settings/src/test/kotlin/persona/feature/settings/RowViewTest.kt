package persona.feature.settings

import android.widget.EditText
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.test.hasScrollAction
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.swipeDown
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.ExternalResource
import org.junit.runner.RunWith
import org.robolectric.annotation.Config

/**
 * A view with the focus leaves its row as any other does (#41216). With a plain `AndroidView` the first test ends in "LayoutNode
 * should be attached to an owner": the row is laid out as a chat's is, newest first and the view deeper in it than the row
 * itself, and the window is in touch mode, where nothing on screen but a text field takes the focus.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en")
class RowViewTest {
    // Before the window is made, which learns the mode then.
    @get:Rule(order = 0) val touch = object : ExternalResource() {
        override fun before() = InstrumentationRegistry.getInstrumentation().setInTouchMode(true)
    }
    @get:Rule(order = 1) val rule = createAndroidComposeRule<ComponentActivity>()

    private var of by mutableStateOf<String?>("first")
    private val made = mutableListOf<Pair<String, EditText>>()
    private val released = mutableListOf<EditText>()
    private var composerFocused = false

    @Before fun aChatWithTheViewInItsSecondRow() {
        rule.setContent {
            Column(Modifier.fillMaxSize()) {
                LazyColumn(Modifier.weight(1f), reverseLayout = true) {
                    items(40) { row ->
                        Column {
                            Text("row $row")
                            if (row == 1) {
                                Box(Modifier.fillMaxWidth().height(200.dp)) {
                                    RowView(of, make = { context, name -> EditText(context).also { made += name to it } }, release = { released += it }, Modifier.fillMaxSize())
                                }
                            }
                        }
                    }
                }
                BasicTextField("", {}, Modifier.fillMaxWidth().height(48.dp).onFocusChanged { composerFocused = it.isFocused })
            }
        }
        rule.runOnIdle { assertTrue(made.single().second.requestFocus()) }
    }

    private fun assertNothingElseHasTheFocus() {
        rule.runOnIdle { assertNull(rule.activity.currentFocus) }
        assertFalse(composerFocused)
        rule.onNode(hasScrollAction()).performTouchInput { swipeDown() }
        rule.waitForIdle()
    }

    @Test fun theViewWithTheFocusGoes() {
        of = null
        rule.waitForIdle()
        assertEquals(listOf(made.single().second), released)
        assertNothingElseHasTheFocus()
    }

    @Test fun theViewWithTheFocusMakesRoomForAnother() {
        of = "second"
        rule.waitForIdle()
        assertEquals(listOf("first", "second"), made.map { it.first })
        assertEquals(listOf(made.first().second), released)
        assertTrue(made.last().second.isAttachedToWindow)
        assertNothingElseHasTheFocus()
        rule.runOnIdle { assertTrue("the new view takes the focus from a tap", made.last().second.isFocusableInTouchMode) }
    }
}
