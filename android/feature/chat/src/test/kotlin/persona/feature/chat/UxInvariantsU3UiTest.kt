package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.designsystem.AppStyle
import persona.core.designsystem.ExecutionPermissionBox
import persona.core.designsystem.ExecutionPermissionChoice
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.SupervisionActivity

/**
 * Wave 1 B4c (#40625) Android U3 Robolectric Compose coverage, strictly in memory (no screenshots or files):
 *
 * - A failed supervision activity renders Stopped, never Handled; a quiet finished round renders Handled.
 * - PINNED PRE-EXISTING ANDROID DEFECT (U3, P2): ExecutionPermissionBox renders the raw internal reason code
 *   `unverified` through AgentPermissionCopy.blockedReasonText (AgentPermissionViews.kt:82-90 and 128-136 ->
 *   designsystem_perm_reason_generic "Blocked by permission check: %1$s"). The copy should be owner-facing localized
 *   cause text like the Web/Apple/HarmonyOS unverified explanations. Flip this pin when the follow-up fix lands.
 * - PINNED PRE-EXISTING ANDROID DEFECT (U3, P2): an older/malformed supervision frame falls back to
 *   messageModel(raw).plain (SupervisionActivity.kt:103-105, ContentPresentation.kt:69-75), whose copied/shared
 *   plain text still contains the literal `<persona-supervision ... />` marker line. Flip this pin when the
 *   follow-up fix strips marker lines from the fallback body.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class UxInvariantsU3UiTest {
    @get:Rule val rule = createComposeRule()

    private fun supervisionActivity(failed: Boolean, open: Boolean): SupervisionActivity {
        val raw = "Supervision from an older hub\n<persona-supervision level=\"triage\" />\nCheck the fictional task."
        return SupervisionActivity(
            input = Item(
                id = "s1#0", seq = 1, role = "user", kind = "text", text = raw,
                injected = Injected(kind = "system", state = "supervise", line = "Supervision", level = "triage"),
            ),
            source = MessageSource("supervision"),
            promoted = true,
            live = false,
            open = open,
            failed = failed,
            model = null,
        )
    }

    @Test fun failedSupervisionActivityShowsStoppedAndQuietFinishedRoundShowsHandled() {
        var failed by mutableStateOf(true)
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                    SupervisionActivityInput(supervisionActivity(failed = failed, open = false), onToggle = {}, images = null)
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithText("Stopped", substring = true).assertIsDisplayed()
        assertTrue(rule.onAllNodesWithText("Handled", substring = true).fetchSemanticsNodes().isEmpty())

        rule.runOnIdle { failed = false }
        rule.waitForIdle()
        rule.onNodeWithText("Handled", substring = true).assertIsDisplayed()
        assertTrue(rule.onAllNodesWithText("Stopped", substring = true).fetchSemanticsNodes().isEmpty())
    }

    @Test fun unverifiedPermissionRowShowsRawInternalReasonCodePin() {
        val choice = ExecutionPermissionChoice(
            effectiveMode = "",
            source = "launcher",
            roleLabel = null,
            runtimeLine = null,
            workspace = null,
            allowedModes = emptyList(),
            reason = "unverified",
            overrideMode = null,
            revision = "rev-1",
        )
        assertTrue("an unverified row is blocked", choice.isBlocked)
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Column(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                    ExecutionPermissionBox(choice = choice, enabled = true, onSelectMode = {}, testTagPrefix = "perm-u3-pin")
                }
            }
        }
        rule.waitForIdle()
        // PIN: raw internal reason code is shown to the owner.
        rule.onNodeWithText("Blocked by permission check: unverified", substring = true).assertIsDisplayed()
        rule.onNodeWithTag("perm-u3-pin-blocked").assertExists()
        assertTrue(
            "PIN: no owner-facing unverified explanation is rendered yet",
            rule.onAllNodesWithText("agent_unknown", substring = true).fetchSemanticsNodes().isEmpty(),
        )
    }

    @Test fun supervisionFallbackPlainTextKeepsRawMarkerPin() {
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).padding(Tokens.Space.l)) {
                    SupervisionActivityInput(supervisionActivity(failed = false, open = true), onToggle = {}, images = null)
                }
            }
        }
        rule.waitForIdle()
        // The owner-relevant fallback body is displayed.
        rule.onNodeWithText("Check the fictional task.", substring = true).assertIsDisplayed()
        // PIN: the fallback body is built from messageModel(raw).plain; the marker line remains in that plain text.
        val raw = "Supervision from an older hub\n<persona-supervision level=\"triage\" />\nCheck the fictional task."
        assertTrue(
            "PIN: raw supervision marker remains in the fallback plain text",
            "<persona-supervision" in messageModel(raw).plain,
        )
        assertTrue(
            "PIN: the raw supervision marker is currently rendered in the owner-visible fallback body",
            rule.onAllNodesWithText("<persona-supervision", substring = true).fetchSemanticsNodes().isNotEmpty(),
        )
    }
}
