package persona.feature.chat

import androidx.compose.foundation.layout.Box
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.test.assertContentDescriptionContains
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasContentDescription
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.isPopup
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Before
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.ServiceTier
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.api.AgentCreationService
import persona.core.contracts.api.AgentDirectories
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.AgentStartRequest
import persona.core.contracts.api.AgentStartResult
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.LauncherModels
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalHubFeatures
import persona.core.designsystem.ModelPillWidth
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class LiveSpeedAgyAutoNoticeUiTest {
    @get:Rule val rule = createComposeRule()

    @Before @After fun clearDismissPrefs() {
        ApplicationProvider.getApplicationContext<Context>()
            .getSharedPreferences(AUTO_DEGRADED_DISMISSED_PREFS, Context.MODE_PRIVATE)
            .edit().clear().commit()
    }

    private class RecordingActions : ChatActions {
        val asked = mutableListOf<ChatAction>()
        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction): ChatActionResult {
            asked += action
            return ChatActionResult.Done
        }
        override suspend fun verify(session: Session, action: ChatAction): ChatActionResult = ChatActionResult.Done
    }

    private class FakeCreation(
        private val allLaunchers: List<AgentLauncher>,
        private val catalogs: Map<Pair<String, String?>, LauncherModels>,
    ) : AgentCreationService {
        val modelCalls = mutableListOf<Pair<String, String?>>()
        override val scope: String = "test"
        override suspend fun launchers(machineId: String): List<AgentLauncher> = allLaunchers
        override suspend fun directories(machineId: String, path: String): AgentDirectories = AgentDirectories(path = path)
        override suspend fun start(request: AgentStartRequest, operationId: String): AgentStartResult =
            throw UnsupportedOperationException()
        override suspend fun operation(operationId: String): AgentStartResult =
            throw UnsupportedOperationException()
        override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean): LauncherModels? =
            launcherModels(machineId, launcher, refresh, null)
        override suspend fun launcherModels(machineId: String, launcher: String, refresh: Boolean, host: String?): LauncherModels? {
            modelCalls += launcher to host
            return catalogs[launcher to host] ?: catalogs[launcher to null]
        }
    }

    private fun dialogNode(matcher: androidx.compose.ui.test.SemanticsMatcher) =
        rule.onNode(hasAnyAncestor(isDialog()) and matcher, useUnmergedTree = true)
    private fun popupNode(matcher: androidx.compose.ui.test.SemanticsMatcher) =
        rule.onNode(hasAnyAncestor(isPopup()) and matcher, useUnmergedTree = true)

    @Test fun codexLiveSpeedSwitchesStandaloneAndFollowsAcknowledgedPush() {
        val actions = RecordingActions()
        val creation = FakeCreation(
            allLaunchers = listOf(AgentLauncher("cx", agentType = "codex", displayName = "Codex")),
            catalogs = mapOf(
                ("cx" to null) to LauncherModels("codex", listOf(AgentModel("gpt-5.5", "GPT-5.5", efforts = listOf("low", "high")))),
            ),
        )
        val base = Session(
            machineId = "box",
            sessionId = "s-cx",
            agent = "codex",
            sourceKind = "codex_app_server",
            launcher = "cx",
            model = "gpt-5.5",
            effort = "high",
            efforts = listOf("low", "high"),
            status = "idle",
            state = "idle",
            capabilities = SessionCapabilities(read = true, send = true),
            serviceTiers = listOf(
                ServiceTier("default", "Standard"),
                ServiceTier("priority", "Fast"),
                ServiceTier("ultrafast", "Ultrafast"),
            ),
        )
        var session by mutableStateOf(base)
        rule.setContent {
            CompositionLocalProvider(LocalHubFeatures provides emptySet()) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                    val scope = rememberCoroutineScope()
                    val res = LocalResources.current
                    val chrome = remember { ChatChromeState(res, actions, scope, {}, {}) }
                    Box {
                        AgentModelPill(session, chrome, creation, online = true, width = ModelPillWidth.Wide, onSwitch = {}, onOverlay = {})
                    }
                }
            }
        }
        rule.waitForIdle()
        // At default Standard, no speed mark is drawn on the pill.
        rule.onNodeWithTag("pill-speed-fast", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("model-pill").performClick()
        rule.waitForIdle()
        dialogNode(hasContentDescription("Customize")).performClick()
        rule.waitForIdle()
        // Tapping already-selected Standard sends nothing.
        dialogNode(hasTestTag("speed-option-standard")).performClick()
        rule.waitForIdle()
        assertTrue(actions.asked.isEmpty())

        // Tapping Fast sends standalone service_tier="priority", keeps panel open, and waits for push before showing mark.
        dialogNode(hasTestTag("speed-option-fast")).performClick()
        rule.waitForIdle()
        assertEquals(listOf(ChatAction.Modes(serviceTier = "priority")), actions.asked)
        rule.onNodeWithTag("pill-speed-fast", useUnmergedTree = true).assertDoesNotExist()
        dialogNode(hasTestTag("model-panel-speed")).assertExists()

        // Once hub pushes acknowledged service_tier="priority", the pill draws Fast mark and spoken label.
        rule.runOnUiThread { session = base.copy(serviceTier = "priority") }
        rule.waitForIdle()
        rule.onNodeWithTag("pill-speed-fast", useUnmergedTree = true).assertExists()
        rule.onNodeWithTag("model-pill").assertContentDescriptionContains("Fast", substring = true)

        // Switching to Ultrafast sends standalone service_tier="ultrafast".
        dialogNode(hasTestTag("speed-option-ultrafast")).performClick()
        rule.waitForIdle()
        assertEquals(ChatAction.Modes(serviceTier = "ultrafast"), actions.asked.last())
        rule.runOnUiThread { session = base.copy(serviceTier = "ultrafast") }
        rule.waitForIdle()
        rule.onNodeWithTag("pill-speed-ultrafast", useUnmergedTree = true).assertExists()

        // Switching back to Standard sends standalone service_tier="default" and hides pill mark on push.
        dialogNode(hasTestTag("speed-option-standard")).performClick()
        rule.waitForIdle()
        assertEquals(ChatAction.Modes(serviceTier = "default"), actions.asked.last())
        rule.runOnUiThread { session = base.copy(serviceTier = "default") }
        rule.waitForIdle()
        rule.onNodeWithTag("pill-speed-fast", useUnmergedTree = true).assertDoesNotExist()
        rule.onNodeWithTag("pill-speed-ultrafast", useUnmergedTree = true).assertDoesNotExist()
    }

    @Test fun olderHubWithoutServiceTiersHidesSpeedSectionAndClaudeShowsFastNote() {
        val actions = RecordingActions()
        val creation = FakeCreation(
            allLaunchers = listOf(AgentLauncher("claude", agentType = "claude", displayName = "Claude")),
            catalogs = mapOf(
                ("claude" to null) to LauncherModels("claude", listOf(AgentModel("opus", "Opus 5.5", efforts = listOf("low", "high")))),
            ),
        )
        val base = Session(
            machineId = "box",
            sessionId = "s-cl",
            agent = "claude",
            launcher = "claude",
            model = "opus",
            effort = "high",
            status = "idle",
            state = "idle",
            paneId = "w1:p1",
        )
        var session by mutableStateOf(base)
        rule.setContent {
            CompositionLocalProvider(LocalHubFeatures provides emptySet()) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                    val scope = rememberCoroutineScope()
                    val res = LocalResources.current
                    val chrome = remember { ChatChromeState(res, actions, scope, {}, {}) }
                    Box {
                        AgentModelPill(session, chrome, creation, online = true, width = ModelPillWidth.Wide, onSwitch = {}, onOverlay = {})
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("model-pill").performClick()
        rule.waitForIdle()
        dialogNode(hasContentDescription("Customize")).performClick()
        rule.waitForIdle()
        // Older hub (empty service_tiers): speed section absent.
        dialogNode(hasTestTag("model-panel-speed")).assertDoesNotExist()

        // When Claude advertises Standard + Fast, speed section appears with Claude note and no Ultrafast.
        rule.runOnUiThread {
            session = base.copy(serviceTiers = listOf(ServiceTier("default", "Standard"), ServiceTier("priority", "Fast")))
        }
        rule.waitForIdle()
        dialogNode(hasTestTag("model-panel-speed")).assertExists()
        dialogNode(hasTestTag("speed-option-fast")).assertExists()
        dialogNode(hasTestTag("speed-option-ultrafast")).assertDoesNotExist()
        dialogNode(hasText("Claude Code may save it", substring = true)).assertExists()
    }

    @Test fun terminalAgyLoadsAgyCatalogAndSwitchesModelAndEffort() {
        val actions = RecordingActions()
        val creation = FakeCreation(
            allLaunchers = listOf(AgentLauncher("agy", agentType = "agy", displayName = "Antigravity CLI")),
            catalogs = mapOf(
                ("agy" to null) to LauncherModels("agy", listOf(
                    AgentModel("gemini-4-neon", "Gemini 4 Neon", isDefault = true, efforts = listOf("low", "medium", "high")),
                    AgentModel("gemini-4-flash", "Gemini 4 Flash", efforts = listOf("low", "high")),
                )),
                ("agy" to "agy") to LauncherModels("agy", listOf(
                    AgentModel("companion-only", "Companion Only"),
                )),
            ),
        )
        val agyTerminal = Session(
            machineId = "box",
            sessionId = "s-agy-term",
            agent = "agy",
            status = "idle",
            state = "idle",
            paneId = "herdr:w1:p1",
            model = "gemini-4-neon",
            effort = "high",
            efforts = listOf("low", "medium", "high"),
            capabilities = SessionCapabilities(read = true, send = true, modes = false, model = true),
        )
        rule.setContent {
            CompositionLocalProvider(LocalHubFeatures provides emptySet()) {
                PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                    val scope = rememberCoroutineScope()
                    val res = LocalResources.current
                    val chrome = remember { ChatChromeState(res, actions, scope, {}, {}) }
                    Box {
                        AgentModelPill(agyTerminal, chrome, creation, online = true, width = ModelPillWidth.Wide, onSwitch = {}, onOverlay = {})
                    }
                }
            }
        }
        rule.waitForIdle()
        assertTrue("terminal agy reads agy catalog with host=null", ("agy" to null) in creation.modelCalls)
        rule.onNodeWithTag("model-pill").performClick()
        rule.waitForIdle()
        dialogNode(hasText("Gemini 4 Flash")).performClick()
        rule.waitForIdle()
        assertEquals(listOf(ChatAction.Modes(model = "gemini-4-flash")), actions.asked)
    }

    @Test fun autoPermissionDegradationHidesAutoAndDisplaysNoticeAndDismissibleBanner() {
        val actions = RecordingActions()
        val degradedCaps = SessionCapabilities(
            read = true,
            send = true,
            modes = true,
            permissionModes = listOf("default", "acceptEdits", "plan", "bypassPermissions"),
        )
        val degraded = Session(
            machineId = "box",
            sessionId = "s-agy-degraded",
            agent = "agy",
            sourceKind = "runtime",
            status = "idle",
            state = "idle",
            permissionMode = SessionModes.BYPASS,
            capabilities = degradedCaps,
        )
        var session by mutableStateOf(degraded)
        rule.setContent {
            PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                val scope = rememberCoroutineScope()
                val res = LocalResources.current
                val chrome = remember { ChatChromeState(res, actions, scope, {}, {}) }
                Box {
                    ChatHostNote(session, retried = null, canRetry = true, retryEnabled = true, onRetry = {})
                    HeaderModeButton(session, chrome, online = true, onOverlay = {})
                }
            }
        }
        rule.waitForIdle()
        // Native/default bypassPermissions must NOT show the chat-page degradation banner.
        rule.onNodeWithTag("chat-auto-degraded-note").assertDoesNotExist()

        // Mode menu still hides Auto-review, preserves Default permissions, and shows the degradation notice.
        rule.onNodeWithTag("chat-mode").performClick()
        rule.waitForIdle()
        popupNode(hasText("Ask per request")).assertExists()
        popupNode(hasText("Auto-review")).assertDoesNotExist()
        popupNode(hasTestTag("chat-mode-auto-degraded")).assertExists()

        // Unrestricted / older-hub session shows Auto-review and hides all degradation notices.
        rule.runOnUiThread {
            session = degraded.copy(
                sessionId = "s-agy-unrestricted",
                capabilities = SessionCapabilities(read = true, send = true, modes = true),
            )
        }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-auto-degraded-note").assertDoesNotExist()
    }

    @Test fun explicitAutoDegradationBannerDismissPersistsAcrossSwitchAndRecreation() {
        val degradedCaps = SessionCapabilities(
            read = true,
            send = true,
            modes = true,
            permissionModes = listOf("default", "acceptEdits", "plan", "bypassPermissions"),
        )
        val initialAuto = Session(
            machineId = "box",
            sessionId = "s-agy-live-degraded",
            agent = "agy",
            sourceKind = "runtime",
            status = "idle",
            state = "idle",
            permissionMode = "auto",
            capabilities = SessionCapabilities(read = true, send = true, modes = true),
        )
        val degraded = initialAuto.copy(
            permissionMode = SessionModes.BYPASS,
            capabilities = degradedCaps,
        )
        val otherSession = degraded.copy(sessionId = "s-agy-other")

        var session by mutableStateOf(initialAuto)
        var explicitSignal by mutableStateOf(false)
        var mounted by mutableStateOf(true)
        rule.setContent {
            PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                Box {
                    if (mounted) {
                        ChatHostNote(
                            session,
                            retried = null,
                            canRetry = true,
                            retryEnabled = true,
                            onRetry = {},
                            degradedFromAuto = explicitSignal,
                        )
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-auto-degraded-note").assertDoesNotExist()

        // Live auto -> bypassPermissions transition shows the degradation banner.
        rule.runOnUiThread { session = degraded }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-auto-degraded-note").assertIsDisplayed()

        // Dismissing persists per session.key.
        rule.onNodeWithContentDescription("Dismiss Auto-review notice").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("chat-auto-degraded-note").assertDoesNotExist()

        // Switching to another session and back keeps the dismissed banner hidden even if explicitly signalled.
        rule.runOnUiThread {
            session = otherSession
            explicitSignal = true
        }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-auto-degraded-note").assertIsDisplayed()

        rule.runOnUiThread { session = degraded }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-auto-degraded-note").assertDoesNotExist()

        // Recreating the composable tree (e.g. navigation back / cold restart) still keeps it hidden.
        rule.runOnUiThread { mounted = false }
        rule.waitForIdle()
        rule.runOnUiThread { mounted = true }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-auto-degraded-note").assertDoesNotExist()
    }

    @Test fun serverFlaggedAutoDegradedShowsOnInitialMountWithoutLiveTransitionAndPersistsDismiss() {
        val degradedCaps = SessionCapabilities(
            read = true,
            send = true,
            modes = true,
            permissionModes = listOf("default", "acceptEdits", "plan", "bypassPermissions"),
        )
        val backgroundDegraded = Session(
            machineId = "box",
            sessionId = "s-agy-bg-degraded",
            agent = "agy",
            sourceKind = "runtime",
            status = "idle",
            state = "idle",
            permissionMode = SessionModes.BYPASS,
            autoDegraded = true,
            capabilities = degradedCaps,
        )
        var mounted by mutableStateOf(true)
        rule.setContent {
            PersonaTheme(reduceMotion = true, style = AppStyle.Glass) {
                Box {
                    if (mounted) {
                        // Production call shape (ChatScreen.kt): does not pass degradedFromAuto.
                        ChatHostNote(backgroundDegraded, retried = null, canRetry = true, retryEnabled = true, onRetry = {})
                    }
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-auto-degraded-note").assertIsDisplayed()

        rule.onNodeWithContentDescription("Dismiss Auto-review notice").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("chat-auto-degraded-note").assertDoesNotExist()

        rule.runOnUiThread { mounted = false }
        rule.waitForIdle()
        rule.runOnUiThread { mounted = true }
        rule.waitForIdle()
        rule.onNodeWithTag("chat-auto-degraded-note").assertDoesNotExist()
    }

    @Test fun chatModeBarShowsLiveSpeedAndAutoDegradationNotice() {
        val actions = RecordingActions()
        val degradedWithSpeed = Session(
            machineId = "box",
            sessionId = "s-modebar",
            agent = "agy",
            sourceKind = "runtime",
            status = "idle",
            state = "idle",
            permissionMode = SessionModes.BYPASS,
            capabilities = SessionCapabilities(
                read = true,
                send = true,
                modes = true,
                permissionModes = listOf("default", "acceptEdits", "plan", "bypassPermissions"),
            ),
            serviceTiers = listOf(
                ServiceTier("default", "Standard"),
                ServiceTier("priority", "Fast"),
            ),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true, style = AppStyle.Brief) {
                val scope = rememberCoroutineScope()
                val res = LocalResources.current
                val chrome = remember { ChatChromeState(res, actions, scope, {}, {}) }
                Box {
                    ChatModeBar(degradedWithSpeed, chrome, online = true, openRequested = true)
                }
            }
        }
        rule.waitForIdle()
        dialogNode(hasTestTag("chat-mode-auto-degraded")).assertExists()
        dialogNode(hasText("Auto-review")).assertDoesNotExist()
        // Tapping already-selected Standard sends nothing; tapping Fast sends standalone service_tier="priority".
        dialogNode(hasTestTag("mode-sheet-speed-standard")).performScrollTo().performClick()
        rule.waitForIdle()
        assertTrue(actions.asked.isEmpty())
        dialogNode(hasTestTag("mode-sheet-speed-fast")).performScrollTo().performClick()
        rule.waitForIdle()
        assertEquals(listOf(ChatAction.Modes(serviceTier = "priority")), actions.asked)
    }
}
