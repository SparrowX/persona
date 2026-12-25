package persona.feature.agents

import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import java.time.Duration
import java.time.Instant
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus
import persona.core.contracts.api.AgentBots
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.CurrentAssistant
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.designsystem.ListTapMotion
import persona.core.designsystem.ListTapMotionKind
import persona.core.domain.sort.AgentGrouping
import persona.core.domain.sort.AgentListSettings
import persona.core.domain.sort.AgentQuickFilter
import persona.core.navigation.ChatRoute

/** The Bots section on the Agents page (#41195): which bots it has, its fold, and that the list pays nothing for it. */
@OptIn(ExperimentalCoroutinesApi::class)
class AgentsBotsTest {
    private val research = bot("Research bot", AgentBotStatus.NeedsYou, needsYou = 2, ask = "Which one?")
    private val mine = bot("mybot", AgentBotStatus.Working)
    private val garden = bot("Garden", machine = "box", preview = "Watered")
    private val service = FakeBots(listOf(garden, research, mine))
    private val dependencies = agentsDependencies(
        listOf(Session("laptop", "login", title = "Fix the login form", state = "working"), Session("box", "importer", title = "Profile the importer", state = "working")),
        listOf(Machine("laptop", "Laptop", online = true), Machine("box", "Build server", online = true, manager = "work"),
            Machine("laptop~g0a1b2c3d", "Laptop", online = true)))
    private val models = mutableListOf<AgentsViewModel>()

    @Before fun setMain() { Dispatchers.setMain(StandardTestDispatcher()) }
    @After fun tearDown() {
        models.forEach { it.viewModelScope.cancel() }
        Dispatchers.resetMain()
    }

    private fun TestScope.start(bots: AgentBots? = service): AgentsViewModel {
        val model = dependencies.let { AgentsViewModel(it.sessions(), it.interactions(), it.connection(), it.sender(), it.preferences(), botService = bots) }
        models += model
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { model.page.collect {} }
        runCurrent()
        return model
    }
    private val AgentsViewModel.names: List<String>? get() = page.value.bots?.rows?.map { it.name }

    @Test fun theSectionFollowsTheListsOwnSearchAndFilters() = runTest {
        val model = start()
        fun after(change: () -> Unit): List<String>? { change(); runCurrent(); return model.names }
        assertEquals("the hub's order", listOf("Garden", "Research bot", "mybot"), model.names)
        assertEquals(listOf("Research bot"), after { model.filter(AgentQuickFilter.NeedsYou) })
        assertNull("another quick filter leaves the section out", after { model.filter(AgentQuickFilter.Working) })
        assertEquals(listOf("Garden"), after { model.filter(AgentQuickFilter.All); model.machine("box") })
        assertEquals(listOf("mybot"), after { model.machine(""); model.query("MY") })
        assertTrue("a search it answers is not a search without results", model.page.value.botsAnswer)
        assertNull(after { model.query("nothing like it") })
        assertFalse(model.page.value.botsAnswer)
        assertNull("History lists what has ended", after { model.query(""); model.range(AgentRange.History) })
        assertEquals(3, after { model.range(AgentRange.Running) }?.size)
        assertNull("the console's running agents have no bots among them", after { model.setConsoleMode(AgentConsoleAgentsMode.Running) })
        assertEquals(3, after { model.setConsoleMode(AgentConsoleAgentsMode.External) }?.size)
    }

    @Test fun aSearchByTimeReadsTheClockOfToday() {
        val now = Instant.parse("2026-11-05T09:30:00Z")
        // The page keeps the settings of the day it was opened.
        val page = AgentsPageState(settings = AgentListSettings(query = "since:24h", now = now.minus(Duration.ofDays(9))))
        val bots = listOf(mine.copy(activeAtMs = now.minus(Duration.ofHours(2)).toEpochMilli()), garden.copy(activeAtMs = now.minus(Duration.ofDays(3)).toEpochMilli()))
        assertEquals(listOf("mybot"), page.withBots(bots, now = now).bots?.rows?.map { it.name })
    }

    @Test fun anotherAssistantsAndAnotherHubsBotsAreLeftOut() = runTest {
        val elsewhere = research.copy(machineId = "laptop~g0a1b2c3d")
        service.bots.value = listOf(garden, research, elsewhere)
        val model = start()
        val roster = ManagerRoster(listOf(HubManager("assistant", "Assistant", online = true, isDefault = true, builtin = true),
            HubManager("work", "Work", online = true)), "assistant")
        model.show(CurrentAssistant(roster))
        runCurrent()
        // The build server is the other assistant's; another hub's computers are no assistant's of this one.
        assertEquals(listOf("laptop", "laptop~g0a1b2c3d"), model.page.value.bots?.rows?.map { it.machineId })
        model.show(CurrentAssistant(roster, AssistantManagerChoice.Choice(manager = "work", defaultId = "assistant")))
        runCurrent()
        assertEquals(listOf("box", "laptop~g0a1b2c3d"), model.page.value.bots?.rows?.map { it.machineId })
        model.group(GroupFilter("g0a1b2c3d"))
        runCurrent()
        assertEquals(listOf("laptop~g0a1b2c3d"), model.page.value.bots?.rows?.map { it.machineId })
    }

    @Test fun aBotsChangeBuildsNoListAndAHubWithoutBotsChangesNothing() = runTest {
        val model = start()
        val before = model.page.value
        service.bots.value = listOf(mine.copy(status = AgentBotStatus.Paused))
        runCurrent()
        assertEquals(AgentBotStatus.Paused, model.page.value.bots?.rows?.single()?.status)
        assertSame(before.list, model.page.value.list)
        assertSame(before.sessions, model.page.value.sessions)
        service.bots.value = emptyList()
        runCurrent()
        assertNull(model.page.value.bots)
        assertEquals(start(bots = null).page.value.list.groups, model.page.value.list.groups)
    }

    @Test fun theListNeverWaitsForTheBots() = runTest {
        val model = start(object : AgentBots {
            override val bots: Flow<List<AgentBot>> = flow { awaitCancellation() }
            override suspend fun follow() = awaitCancellation()
        })
        assertTrue(model.page.value.loaded)
        assertEquals(2, model.page.value.allCount)
        assertNull(model.page.value.bots)
    }

    @Test fun theFoldIsKeptOnThisPhoneInEveryGroupingAndAfterARelaunch() = runTest {
        val model = start()
        assertFalse(model.page.value.bots!!.folded)
        model.foldBots()
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        model.grouping(AgentGrouping.State)
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        val next = start()
        assertTrue(next.page.value.bots!!.folded)
        next.foldBots()
        runCurrent()
        assertFalse(next.page.value.bots!!.folded)
        assertFalse(dependencies.preferences().botsFolded.first())
    }

    @Test fun aSearchOpensTheSectionAndForgetsWhatIsFoldedInIt() = runTest {
        val model = start()
        model.foldBots()
        model.query("bot")
        runCurrent()
        assertFalse(model.page.value.bots!!.folded)
        model.foldBots()
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        model.query("mybot")
        runCurrent()
        assertFalse("another search shows what it finds", model.page.value.bots!!.folded)
        model.query("")
        runCurrent()
        assertTrue("the kept fold is back", model.page.value.bots!!.folded)
        assertTrue(dependencies.preferences().botsFolded.first())
    }

    @Test fun collapseAllAndExpandAllTakeTheSectionAlong() = runTest {
        val model = start()
        model.foldAll(true)
        runCurrent()
        assertTrue(model.page.value.bots!!.folded)
        model.foldAll(false)
        runCurrent()
        assertFalse(model.page.value.bots!!.folded)
    }

    @Test fun aFoldMovesTheListAsItsOwnFoldsDo() = runTest {
        val model = start()
        val motion = ListTapMotion()
        model.attachListTap(motion)
        val before = model.page.value.tapEpoch
        model.foldBots()
        assertEquals(ListTapMotionKind.State, motion.kind)
        runCurrent()
        assertEquals("the page of the tap says so, so the motion waits for it alone", before + 1, model.page.value.tapEpoch)
    }

    @Test fun theBotsAreFollowedWhileAskedAndReadAgainOnRefresh() = runTest {
        val model = start()
        assertEquals("the page alone asks the hub for nothing", 0, service.reads.get())
        val watching = launch { model.watchBots() }
        runCurrent()
        assertEquals(1 to 1, service.following.get() to service.reads.get())
        model.refresh()
        runCurrent()
        assertEquals(1 to 2, service.following.get() to service.reads.get())
        watching.cancelAndJoin()
        assertEquals(0, service.following.get())
    }

    @Test fun aTapOpensTheBotsChatOrSaysThatItHasNone() = runTest {
        val model = start()
        assertEquals(SessionKey("laptop", "chat-mybot"), model.openBot(mine, "Laptop"))
        assertNull(model.notice.value)
        val away = garden.copy(sessionId = null, machineName = "Build server")
        assertNull(model.openBot(away, null))
        assertEquals(AgentText(R.string.agents_bot_no_chat, "Garden", "Build server"), model.notice.value)
    }

    @Test fun theRowAChatWasOpenedFromIsTheOneLit() = runTest {
        val model = start()
        val chat = ChatRoute("laptop", "chat-mybot")
        assertFalse("opened elsewhere, its own row in the list is", model.page.value.bots!!.lights(chat))
        model.openBot(mine, "Laptop")
        runCurrent()
        assertTrue(model.page.value.bots!!.lights(chat))
        assertFalse(model.page.value.bots!!.lights(ChatRoute("laptop", "login")))
        assertFalse("a folded section has no row to light", model.page.value.bots!!.copy(folded = true).lights(chat))
        model.opened(model.page.value.list.groups.flatMap { it.rows }.first())
        runCurrent()
        assertFalse(model.page.value.bots!!.lights(chat))
    }

    /** While the list holds still under a scroll (AgentsFeed.kt), what needs the user lands and the rest waits in its place. */
    @Test fun whatNeedsTheUserLandsInAHeldSection() {
        val held = feedPage(feedSession("a")).withBots(listOf(garden, mine, research))
        val latest = feedPage(feedSession("a")).withBots(listOf(
            mine.copy(status = AgentBotStatus.NeedsYou, needsYou = 1), research.copy(status = AgentBotStatus.Idle, needsYou = 0), garden.copy(preview = "Watered again")))
        val landed = landCritical(held, latest).bots!!
        assertEquals(listOf("Garden", "mybot", "Research bot"), landed.rows.map { it.name })
        assertEquals(listOf(AgentBotStatus.Idle, AgentBotStatus.NeedsYou, AgentBotStatus.Idle), landed.rows.map { it.status })
        assertEquals("Watered", landed.rows.first().preview)
        val words = feedPage(feedSession("a")).withBots(listOf(garden.copy(preview = "Watered again"), mine, research))
        assertSame("nothing of the kind changed: the page itself", held, landCritical(held, words))
    }
}
