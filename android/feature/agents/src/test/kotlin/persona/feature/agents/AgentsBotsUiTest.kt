package persona.feature.agents

import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.assertHasClickAction
import androidx.compose.ui.test.assertHeightIsAtLeast
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.getBoundsInRoot
import androidx.compose.ui.test.hasContentDescription
import androidx.compose.ui.test.isSelected
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.dp
import androidx.navigation3.runtime.NavKey
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.time.Clock
import java.time.Duration
import java.time.Instant
import java.time.ZoneOffset
import java.time.temporal.ChronoUnit
import kotlinx.coroutines.flow.MutableStateFlow
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.navigation.ConversationKind
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalHomeChrome
import persona.core.designsystem.PersonaTheme
import persona.core.domain.sort.AgentQuickFilter
import persona.core.moduleapi.LocalUIPlacementState
import persona.core.moduleapi.SecondaryAction
import persona.core.navigation.AppTab
import persona.core.navigation.ChatRoute
import persona.core.navigation.LocalDetailKey
import persona.core.navigation.Navigator

/** The Bots section on the screen (#41195): hidden until it is turned on, read as one row each, opening the bot's own chat. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1000dp-xhdpi")
class AgentsBotsUiTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private val now = Instant.now().truncatedTo(ChronoUnit.MINUTES)
    private val service = FakeBots(botsInEveryState(now))
    private val placement = MutableStateFlow(agentPlacement(SecondaryAction.DirectoryBots))
    private val opened = mutableListOf<NavKey>()
    private val detail = mutableStateOf<NavKey?>(null)
    private val navigator = object : Navigator {
        override fun navigate(key: NavKey) { opened += key; detail.value = key }
        override fun back() = Unit
        override fun selectTab(tab: AppTab) = Unit
    }
    private lateinit var model: AgentsViewModel

    private fun show(style: AppStyle = AppStyle.Glass, sidebar: AgentsSidebarLayout? = null, twoPanes: Boolean = false) {
        // The bot's chat is a session of its computer like any other, so the list below has it too.
        model = agentsModel(listOf(Session("laptop", "chat-Research bot", title = "Compare the sources", state = "needs_you"),
            Session("laptop", "login", title = "Fix the login form", state = "working")), listOf(Machine("laptop", "Laptop", online = true)), bots = service)
        rule.setContent {
            PersonaTheme(style = style, reduceMotion = true) {
                CompositionLocalProvider(LocalHomeChrome provides agentsHomeChrome, LocalUIPlacementState provides placement,
                    LocalDetailKey provides detail.value.takeIf { twoPanes }) {
                    Box(Modifier.width(400.dp)) { AgentsScreen(model, navigator, AgentsMetadata(), clock = Clock.fixed(now, ZoneOffset.UTC), sidebar = sidebar) }
                }
            }
        }
        rule.waitUntil(5_000) { model.page.value.loaded }
        rule.waitForIdle()
    }

    private fun row(name: String) = rule.onNode(SemanticsMatcher("reads $name first") { node ->
        node.config.getOrNull(SemanticsProperties.ContentDescription).orEmpty().any { it.startsWith("$name, ") }
    })

    @Test fun itShipsHiddenAndAsksTheHubOnlyWhileItIsShown() {
        placement.value = agentPlacement(SecondaryAction.DirectoryBots, UIPlacementVisibility.Hidden)
        show()
        rule.onNodeWithText("Bots").assertDoesNotExist()
        assertEquals("a phone that does not show them asks for nothing", 0, service.reads.get())
        rule.runOnIdle { placement.value = agentPlacement(SecondaryAction.DirectoryBots) }
        rule.waitUntil(5_000) { service.following.get() == 1 }
        rule.onNodeWithText("Bots").assertIsDisplayed()
        rule.runOnIdle { placement.value = agentPlacement(SecondaryAction.DirectoryBots, UIPlacementVisibility.Hidden) }
        rule.waitUntil(5_000) { service.following.get() == 0 }
        rule.onNodeWithText("Bots").assertDoesNotExist()
    }

    @Test fun talkBackReadsARowAsOneSentence() {
        show()
        for (sentence in listOf(
            "Research bot, Needs you, 2, Two sources disagree. Which one should the summary follow?",
            "mybot, Working, Just now",
            "晨报机器人, Idle, 今天的晨报已经写好，共 6 条, 42 min ago", // i18n-ignore: a bot's own name and words
            "Release notes and changelog helper for every repository, Idle, Drafts the release notes from merged work, 3 hr ago",
            "レビュー当番, Paused, 1 day ago", // i18n-ignore: a bot's own name
            "Garden, Offline, 6 days ago",
        )) rule.onNodeWithContentDescription(sentence).assertIsDisplayed().assertHasClickAction().assertHeightIsAtLeast(48.dp)
        rule.onNodeWithContentDescription("6 bots", useUnmergedTree = true).assertExists()
        // Above the list's own count and sections.
        assert(row("Garden").getBoundsInRoot().bottom <= rule.onNodeWithTag("agents-session-count").getBoundsInRoot().top)
    }

    @Test fun aTapOpensTheComputersOrdinaryChatAndWithoutOneSaysSo() {
        service.bots.value = listOf(bot("mybot"), bot("Garden", machine = "laptop", session = null))
        show()
        row("mybot").performClick()
        assertEquals(listOf<NavKey>(ChatRoute("laptop", "chat-mybot", kind = ConversationKind.Agent)), opened)
        row("Garden").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("The chat with Garden isn't open on Laptop").assertIsDisplayed()
        assertEquals(1, opened.size)
    }

    @Test fun aSearchThatOnlyABotAnswersIsNoEmptyList() {
        show()
        rule.runOnIdle { model.query("garden") }
        rule.waitForIdle()
        row("Garden").assertIsDisplayed()
        row("mybot").assertDoesNotExist()
        rule.onNodeWithText("Nothing found for", substring = true).assertDoesNotExist()
        rule.runOnIdle { model.query("nothing like it") }
        rule.waitForIdle()
        rule.onNodeWithText("Bots").assertDoesNotExist()
        rule.onNodeWithText("Nothing found for", substring = true).assertIsDisplayed()
        rule.runOnIdle { model.query(""); model.filter(AgentQuickFilter.Working) }
        rule.waitForIdle()
        rule.onNodeWithText("Bots").assertDoesNotExist()
    }

    @Test fun theHeadingFoldsTheRowsAndKeepsWhatWaits() {
        show()
        rule.onNodeWithText("Bots").performClick()
        rule.waitForIdle()
        row("Garden").assertDoesNotExist()
        rule.onNodeWithContentDescription("1 Needs you", useUnmergedTree = true).assertExists()
        rule.onNodeWithText("Bots").performClick()
        rule.waitForIdle()
        row("Garden").assertIsDisplayed()
    }

    /** The list holds the hub's pushes back while it settles after a scroll (AgentsFeedHold.kt), but not the user's own fold. */
    @Test fun aFoldDoesNotWaitForTheListToSettle() {
        service.bots.value = List(14) { bot("Bot $it", activeAt = now) }
        show()
        rule.mainClock.autoAdvance = false
        rule.onRoot().performTouchInput { down(center); moveBy(Offset(0f, -viewConfiguration.touchSlop - 40f)); up() }
        rule.mainClock.advanceTimeBy(64)
        rule.runOnIdle { service.bots.value = service.bots.value.map { it.copy(preview = "Pushed meanwhile") } }
        rule.mainClock.advanceTimeBy(64)
        rule.onNodeWithContentDescription("Pushed meanwhile", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Bots").performClick()
        rule.mainClock.advanceTimeBy(64)
        row("Bot 3").assertDoesNotExist()
        rule.mainClock.autoAdvance = true
    }

    @Test fun glassRowsKeepTheirPlace() = rowsKeepTheirPlace(AppStyle.Glass)
    @Test fun briefRowsKeepTheirPlace() = rowsKeepTheirPlace(AppStyle.Brief)
    @Test fun boardRowsKeepTheirPlace() = rowsKeepTheirPlace(AppStyle.Board)

    /** The hub's answer changes what rows say, in whatever script, and none of what is under them moves. */
    private fun rowsKeepTheirPlace(style: AppStyle) {
        val ago = now.minus(Duration.ofMinutes(5))
        val quiet = listOf(bot("Research bot", activeAt = ago), bot("mybot", preview = "All green", activeAt = ago), bot("Garden", activeAt = ago))
        service.bots.value = quiet
        show(style)
        fun place() = rule.onNodeWithTag("agents-session-count").getBoundsInRoot().top
        val before = place()
        val changes = mapOf(
            "a question" to quiet.map { it.copy(status = AgentBotStatus.NeedsYou, ask = "Which one?") },
            "a count" to quiet.map { it.copy(needsYou = 128) },
            "a question in Chinese" to quiet.map { it.copy(status = AgentBotStatus.NeedsYou, ask = "先合并还是先发布？") }, // i18n-ignore: a bot's own words
            "a state" to quiet.map { it.copy(status = AgentBotStatus.Working) },
            "words in Japanese, no time" to quiet.map { it.copy(preview = "まとめました", activeAtMs = 0) }, // i18n-ignore: a bot's own words
            "nothing to say" to quiet.map { it.copy(preview = null) },
            "out of reach, its agent unknown" to quiet.map { it.copy(status = AgentBotStatus.Unavailable, agent = null) },
        )
        assertEquals(changes.mapValues { before }, changes.mapValues { (_, change) ->
            rule.runOnIdle { service.bots.value = change }
            rule.waitForIdle()
            place()
        })
    }

    /** The rows of the open chat that are lit, the bot's and its own in the list (the chosen filter is selected too). */
    private fun litRows() = rule.onAllNodes(isSelected() and SemanticsMatcher("is a row of the open chat") { node ->
        node.config.getOrNull(SemanticsProperties.ContentDescription).orEmpty().any { it.startsWith("Research bot, ") } ||
            node.config.getOrNull(SemanticsProperties.Text).orEmpty().any { it.text == "Compare the sources" }
    }).fetchSemanticsNodes().size

    private val sidebar = AgentsSidebarLayout(prefix = {}, footer = {}, waiting = emptyList(), onSearch = {}, searchPick = null, onSearchPicked = {})

    @Test fun inTheMergedSidebarOneRowIsLitTheOneItWasOpenedFrom() {
        show(sidebar = sidebar, twoPanes = true)
        fun lit() = rule.onNode(isSelected() and (hasContentDescription("Research bot, ", substring = true) or hasContentDescription("Garden, ", substring = true)))
        row("Research bot").performClick()
        rule.waitForIdle()
        lit().assertExists()
        assertEquals("the chat's own row is not lit too", 1, litRows())
        rule.onNodeWithText("Compare the sources").performClick()
        rule.waitForIdle()
        lit().assertDoesNotExist()
        assertEquals(1, litRows())
        // A chat the list has no row for is lit as its bot's, however it was opened.
        rule.runOnIdle { detail.value = ChatRoute("box", "chat-Garden") }
        rule.waitForIdle()
        lit().assertExists()
    }

    @Test fun besideTheListOneRowIsLitToo() {
        show(twoPanes = true)
        row("Research bot").performClick()
        rule.waitForIdle()
        assertEquals(1, litRows())
        rule.onNodeWithText("Compare the sources").performClick()
        rule.waitForIdle()
        assertEquals(1, litRows())
    }
}
