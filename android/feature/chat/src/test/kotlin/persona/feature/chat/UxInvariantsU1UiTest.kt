package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.JsonCodec
import persona.core.contracts.PlanTask
import persona.core.contracts.ServerEvent
import persona.core.contracts.TASK_PLAN_PERMISSION_PREVIEW_FEATURE
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.PlanPermissionReview
import persona.core.contracts.generated.TaskPermissionPreview
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.CODE_PERMISSION_PREVIEW_CHANGED
import persona.core.domain.tasks.TasksStore

/**
 * Wave 1 B4c (#40625) Android U1 Robolectric Compose coverage, strictly in memory (no screenshots or files):
 *
 * 1. A server-side preview refresh between display and Start produces 409 permission_preview_changed, shows the
 *    changed notice, reloads the fresh preview exactly once and never auto-retries Start.
 * 2. PINNED PRE-EXISTING ANDROID DEFECT (U1/U3, P2): Android has no owner-confirmation affordance for a preview row
 *    with `owner_confirmable: true` and renders the raw internal reason code `unverified` through
 *    `AgentPermissionCopy.blockedReasonText` (AgentPermissionViews.kt:82-90 and 128-136 -> designsystem_perm_reason_generic),
 *    while PlanPermissionController.choiceFor (PlanPermissionReview.kt:86-104) passes `reason = preview.reason` and
 *    exposes no confirmation state; GlassPlanCard then disables Start as all-blocked. The row is therefore
 *    dead-ended and its internal code is owner-visible. Flip this pin when the follow-up production fix lands.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class UxInvariantsU1UiTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    @After fun close() {
        scope.cancel()
    }

    private class CodedError(override val message: String, override val status: Int?, override val code: String?) :
        Exception(message), HubCodedFailure

    private val connection = object : HubConnection {
        override val state = MutableStateFlow<ConnectionState>(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private class UiPlanApi(initial: PlanPermissionReview) : TasksApi {
        var fresh: PlanPermissionReview = initial
        val submitted = mutableListOf<List<TaskPermissionPreview>>()
        var previewCalls = 0
        var startCalls = 0
        var legacyStartCalls = 0

        override val features = MutableStateFlow(setOf(TASK_PLAN_PERMISSION_PREVIEW_FEATURE))

        override suspend fun todos(): List<Todo> = emptyList()
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan {
            legacyStartCalls++
            error("Legacy start must not be used")
        }
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit

        override suspend fun previewPlanPermissions(id: String, tasks: List<PlanTask>?): PlanPermissionReview {
            previewCalls++
            return fresh
        }

        override suspend fun startPlanWithPermissions(
            id: String,
            remember: Boolean,
            tasks: List<PlanTask>?,
            permissions: List<TaskPermissionPreview>,
            startReadyOnly: Boolean,
        ): TaskPlan {
            startCalls++
            submitted += permissions
            val current = fresh.permissions
            val same = permissions.size == current.size && permissions.zip(current).all { (sent, server) ->
                sent == server && sent.revision.isNotBlank()
            }
            if (!same) throw CodedError("Permissions changed", 409, CODE_PERMISSION_PREVIEW_CHANGED)
            return TaskPlan(id = id, conversation = "conv-1", state = "started", tasks = current.map { PlanTask(title = "Task", todoId = "t-1") })
        }
    }

    private fun readyReview(revision: String): PlanPermissionReview = PlanPermissionReview(
        permissions = listOf(
            TaskPermissionPreview(
                requested = "auto",
                effective = "auto",
                source = "agent",
                revision = revision,
                allowedModes = listOf("default", "auto"),
                machine = "mac-studio",
                workspace = "/Users/me/server",
                host = "herdr",
                agent = "Claude Code",
            ),
        ),
        readyCount = 1,
        blockedCount = 0,
    )

    private fun mount(api: UiPlanApi, plan: TaskPlan) {
        val store = TasksStore(api, connection, scope)
        val host = AssistantTaskHost(
            tasks = store,
            conversation = "conv-1",
            sessions = emptyList(),
            machineName = { if (it == "mac-studio") "Mac Studio" else it },
            onOpen = {},
            onError = { throw it },
            say = {},
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.fillMaxWidth().background(PersonaTheme.palette.background).padding(Tokens.Space.l).testTag("u1-stage")) {
                    PlanCard(plan, host)
                }
            }
        }
        rule.waitForIdle()
    }

    @Test fun staleStartShowsChangedNoticeReloadsFreshPreviewOnceAndNeverAutoRetries() {
        val initial = readyReview("rev-1")
        val refreshed = readyReview("rev-2")
        val api = UiPlanApi(initial)
        val plan = TaskPlan(
            id = "plan-u1-ui",
            conversation = "conv-1",
            state = "open",
            tasks = listOf(PlanTask(title = "Update config", machine = "mac-studio", cwd = "/Users/me/server", permission = "auto")),
        )
        mount(api, plan)
        assertEquals("initial preview loaded", 1, api.previewCalls)
        rule.onNodeWithTag("plan-start-plan-u1-ui").assertIsDisplayed()

        // The server's fresh preview moves before the owner presses Start while the card still shows rev-1.
        api.fresh = refreshed
        rule.onNodeWithTag("plan-start-plan-u1-ui").performClick()
        rule.waitUntil(5_000) { api.previewCalls >= 2 && api.startCalls == 1 }
        rule.waitForIdle()

        assertEquals("the displayed rev-1 snapshot was submitted once", listOf("rev-1"), api.submitted.single().map { it.revision })
        assertEquals("no automatic retry after the 409", 1, api.startCalls)
        assertEquals("legacy /start is never called", 0, api.legacyStartCalls)
        rule.onNodeWithTag("plan-perm-changed").assertExists()
        rule.onNodeWithText("Permissions changed since the last check. Review the updated settings and confirm again.").assertIsDisplayed()
        rule.onNodeWithTag("plan-start-plan-u1-ui").assertIsNotEnabled()

        // "Check again" clears the notice, reloads the fresh preview, and only a new owner press starts rev-2.
        rule.onNodeWithText("Check again").performClick()
        rule.waitUntil(5_000) { api.previewCalls >= 3 }
        rule.waitForIdle()
        rule.onNodeWithTag("plan-perm-changed").assertDoesNotExist()
        rule.onNodeWithTag("plan-start-plan-u1-ui").assertIsDisplayed()
        rule.onNodeWithTag("plan-start-plan-u1-ui").performClick()
        rule.waitUntil(5_000) { api.startCalls == 2 }
        rule.waitForIdle()
        assertEquals(listOf("rev-1", "rev-2"), api.submitted.map { it.single().revision })
    }

    @Test fun ownerConfirmableUnverifiedRowIsDeadEndedWithRawReasonCodePin() {
        val root = System.getProperty("persona.repo.root")?.let(::File)
            ?: generateSequence(File("").absoluteFile) { it.parentFile }.first { File(it, ".git").exists() }
        val fixture = File(root, "spec/fixtures/counterexamples/u1-plan-permission-stale-revision-confirm.json")
        val obj = JsonCodec.parseToJsonElement(fixture.readText()).jsonObject
        val step = (obj.getValue("minimized_steps") as kotlinx.serialization.json.JsonArray)
            .first { it.jsonObject.getValue("kind").jsonPrimitive.content == "preview" }.jsonObject
        val rowJson = (step.getValue("rows") as kotlinx.serialization.json.JsonArray).single().jsonObject
        val row = JsonCodec.decodeFromJsonElement(TaskPermissionPreview.serializer(), rowJson)
        assertEquals(true, row.ownerConfirmable)
        assertEquals("rev-1", row.revision)
        val review = PlanPermissionReview(permissions = listOf(row), readyCount = 0, blockedCount = 1)
        val api = UiPlanApi(review)
        val plan = TaskPlan(
            id = "plan-u1-pin",
            conversation = "conv-1",
            state = "open",
            tasks = listOf(PlanTask(title = "Run unverified task", machine = row.machine, cwd = row.workspace, permission = row.requested)),
        )
        mount(api, plan)

        // PIN: raw internal reason code is owner-visible; no owner confirmation control exists; Start is disabled.
        rule.onNodeWithText("Blocked by permission check: unverified", substring = true).assertExists()
        assertTrue(
            "PIN: Android must not offer an owner confirmation control until the follow-up fix lands",
            rule.onAllNodesWithText("Confirm", substring = true, ignoreCase = true).fetchSemanticsNodes().isEmpty(),
        )
        assertTrue(
            "PIN: no plan-task-perm-0 confirmation control is registered",
            rule.onAllNodesWithText("confirm_unverified", substring = true).fetchSemanticsNodes().isEmpty(),
        )
        rule.onNodeWithTag("plan-start-plan-u1-pin").assertIsNotEnabled()
        rule.onNodeWithTag("plan-perm-all-blocked").assertExists()
        assertEquals(0, api.startCalls)
    }
}
