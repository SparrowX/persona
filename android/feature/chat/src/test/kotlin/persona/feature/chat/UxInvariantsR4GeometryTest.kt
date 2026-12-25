package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.width
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.unit.DpRect
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.height
import androidx.compose.ui.unit.width
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.PlanTask
import persona.core.contracts.ServerEvent
import persona.core.contracts.TASK_PLAN_PERMISSION_PREVIEW_FEATURE
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TasksApi
import persona.core.contracts.generated.PlanPermissionReview
import persona.core.contracts.generated.TaskPermissionPreview
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import persona.core.domain.tasks.TasksStore

/**
 * Wave 1 B4c (#40625) Android R4 coverage: in-memory Robolectric Compose layout/geometry assertions for the plan
 * permission card. Strictly in memory: no screenshot, PNG or file is captured or written.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class UxInvariantsR4GeometryTest {
    @get:Rule val rule = createComposeRule()
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    @After fun close() {
        scope.cancel()
    }

    private val connection = object : HubConnection {
        override val state = MutableStateFlow<ConnectionState>(ConnectionState.Online)
        override val events = MutableSharedFlow<ServerEvent>()
        override fun reconnect() = Unit
        override fun send(message: JsonObject) = true
    }

    private val api = object : TasksApi {
        override val features = MutableStateFlow(setOf(TASK_PLAN_PERMISSION_PREVIEW_FEATURE))
        override suspend fun todos(): List<Todo> = emptyList()
        override suspend fun feed(conversation: String, since: String?): FeedResponse = FeedResponse()
        override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("legacy start unused")
        override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
        override suspend fun retryTask(todoId: String): Todo = error("unused")
        override suspend fun removeTask(todoId: String) = Unit
        override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
        override suspend fun today(conversation: String): FeedItem = error("unused")
        override suspend fun mainConversation(): String? = null
        override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        override suspend fun previewPlanPermissions(id: String, tasks: List<PlanTask>?): PlanPermissionReview =
            PlanPermissionReview(
                permissions = listOf(
                    TaskPermissionPreview(
                        requested = "auto",
                        effective = "auto",
                        source = "agent",
                        revision = "rev-r4",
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
    }

    private fun overlaps(a: DpRect, b: DpRect): Boolean =
        maxOf(a.left, b.left) < minOf(a.right, b.right) && maxOf(a.top, b.top) < minOf(a.bottom, b.bottom)

    private fun inside(inner: DpRect, outer: DpRect, eps: Float = 1f): Boolean =
        inner.left >= outer.left - eps.dp && inner.right <= outer.right + eps.dp &&
            inner.top >= outer.top - eps.dp && inner.bottom <= outer.bottom + eps.dp

    @Test fun planPermissionActionsHaveNonZeroBoundsStayInsideTheCardAndDoNotOverlap() {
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
        val plan = TaskPlan(
            id = "r4-plan",
            conversation = "conv-1",
            state = "open",
            tasks = listOf(PlanTask(title = "Update config", machine = "mac-studio", cwd = "/Users/me/server", permission = "auto")),
        )
        rule.setContent {
            PersonaTheme(style = AppStyle.Glass, darkTheme = false, reduceMotion = true) {
                Box(Modifier.width(360.dp).background(PersonaTheme.palette.background).testTag("r4-stage")) {
                    PlanCard(plan, host)
                }
            }
        }
        rule.waitForIdle()
        val card = rule.onNodeWithTag("plan-card-r4-plan").getBoundsInRoot()
        val start = rule.onNodeWithTag("plan-start-r4-plan").getBoundsInRoot()
        val edit = rule.onNodeWithTag("plan-edit-r4-plan").getBoundsInRoot()
        val dismiss = rule.onNodeWithTag("plan-dismiss-r4-plan").getBoundsInRoot()
        val actions = listOf("start" to start, "edit" to edit, "dismiss" to dismiss)

        assertTrue("card has non-zero width: ${card.width}", card.width > 0.dp)
        assertTrue("card has non-zero height: ${card.height}", card.height > 0.dp)
        for ((name, bounds) in actions) {
            assertTrue("$name has non-zero width: ${bounds.width}", bounds.width > 0.dp)
            assertTrue("$name has non-zero height: ${bounds.height}", bounds.height > 0.dp)
            assertTrue("$name stays inside the card bounds: $bounds vs $card", inside(bounds, card))
        }
        for (i in actions.indices) for (j in i + 1 until actions.size) {
            val (leftName, left) = actions[i]
            val (rightName, right) = actions[j]
            assertFalse("$leftName and $rightName must not overlap: $left vs $right", overlaps(left, right))
        }
    }
}
