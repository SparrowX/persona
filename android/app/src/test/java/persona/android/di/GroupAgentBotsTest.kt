package persona.android.di

import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.coroutines.yield
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Test
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBots
import persona.feature.agents.AgentsWiringState

/** The bots of several paired hubs in one list (#41195): the wiring's own merge, with the hubs' computers told apart. */
class GroupAgentBotsTest {
    private class Hub(vararg names: String) : AgentBots {
        val following = AtomicInteger()
        override val bots = MutableStateFlow(names.map { AgentBot(id = "bot_$it:endpoint", name = it, machineId = "desktop", sessionId = "chat") })
        override suspend fun follow() {
            following.incrementAndGet()
            try { awaitCancellation() } finally { following.decrementAndGet() }
        }
    }

    private val home = GroupNames(null)
    private val work = GroupNames("g0a1b2c3d")
    private fun merged(first: AgentBots?, second: AgentBots?) = mergedAgentsState(listOf(home, work), listOf(
        AgentsWiringState(bots = first?.inGroup(home)), AgentsWiringState(bots = second?.inGroup(work)),
    ), 0).bots

    @Test fun everyHubsBotsAreListedAndOpenOnTheirOwnComputer() = runBlocking {
        val mine = Hub("mybot", "Research bot")
        val theirs = Hub("Release bot")
        val bots = requireNotNull(merged(mine, theirs))
        val list = bots.bots.first()
        assertEquals(listOf("mybot", "Research bot", "Release bot"), list.map { it.name })
        assertEquals(listOf(SessionKey("desktop", "chat"), SessionKey("desktop~g0a1b2c3d", "chat")), listOf(list.first().chat, list.last().chat))
        assertEquals("its id, which its color goes by, is the hub's own", "bot_Release bot:endpoint", list.last().id)
        // One hub's change arrives alone.
        theirs.bots.value = emptyList()
        assertEquals(listOf("mybot", "Research bot"), withTimeout(5_000) { bots.bots.first { it.size == 2 } }.map { it.name })
    }

    @Test fun aPageThatShowsThemKeepsEveryHubCurrent() = runBlocking {
        val hubs = listOf(Hub("mybot"), Hub("Release bot"))
        val page = launch { requireNotNull(merged(hubs[0], hubs[1])).follow() }
        withTimeout(5_000) { while (hubs.any { it.following.get() == 0 }) yield() }
        page.cancelAndJoin()
        assertEquals(listOf(0, 0), hubs.map { it.following.get() })
    }

    @Test fun oneHubIsLeftAsItIs() = runBlocking {
        val mine = Hub("mybot")
        assertSame(mine, merged(mine, null))
        assertNull(merged(null, null))
        assertEquals("desktop~g0a1b2c3d", requireNotNull(merged(null, mine)).bots.first().single().machineId)
    }
}
