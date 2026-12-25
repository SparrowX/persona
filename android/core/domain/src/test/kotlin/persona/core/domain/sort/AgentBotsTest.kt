package persona.core.domain.sort

import java.time.Instant
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus

/** The Bots section's rows and words (#41195), the same rules as the web's and iOS's. */
class AgentBotsTest {
    private val now = Instant.parse("2026-11-05T09:30:00Z")
    private fun bot(name: String, status: AgentBotStatus = AgentBotStatus.Idle, machine: String = "studio", needsYou: Int = 0, activeAt: Instant? = now) =
        AgentBot(id = "bot_$name:endpoint", name = name, machineId = machine, sessionId = "chat-$name", agent = "claude", status = status,
            needsYou = needsYou, activeAtMs = activeAt?.toEpochMilli() ?: 0)

    private val asking = bot("Research bot", AgentBotStatus.NeedsYou, needsYou = 2)
    private val working = bot("mybot", AgentBotStatus.Working)
    private val paused = bot("晨报机器人", AgentBotStatus.Paused, machine = "laptop", needsYou = 1) // i18n-ignore: a bot's own name
    private val idle = bot("Release bot", activeAt = now.minusSeconds(3 * 86_400))
    private val away = bot("Old bot", AgentBotStatus.Unavailable, machine = "laptop")
    private val all = listOf(idle, asking, away, working, paused)

    private fun rows(settings: AgentListSettings = AgentListSettings(now = now)) = agentBotRows(all, settings) { if (it == "studio") "Mac Studio" else null }

    @Test fun theSecondLineFollowsTheHubsState() {
        val words = idle.copy(ask = "Which one?", preview = "Done with the notes.", purpose = "Writes release notes")
        fun line(status: AgentBotStatus) = words.copy(status = status).line
        assertEquals(AgentBotLine.Words("Which one?"), line(AgentBotStatus.NeedsYou))
        assertEquals(AgentBotLine.State(AgentBotStatus.Working), line(AgentBotStatus.Working))
        assertEquals(AgentBotLine.State(AgentBotStatus.Paused), line(AgentBotStatus.Paused))
        assertEquals(AgentBotLine.State(AgentBotStatus.Unavailable), line(AgentBotStatus.Unavailable))
        assertEquals(AgentBotLine.Words("Done with the notes."), line(AgentBotStatus.Idle))
        // What is missing gives way: the question to the state's words, the newest words to what it is for, then to nothing.
        assertEquals(AgentBotLine.State(AgentBotStatus.NeedsYou), words.copy(status = AgentBotStatus.NeedsYou, ask = null).line)
        assertEquals(AgentBotLine.Words("Writes release notes"), words.copy(preview = null).line)
        assertNull(words.copy(preview = null, purpose = null).line)
    }

    @Test fun everyBotIsListedInTheHubsOrder() = assertEquals(all, rows())

    @Test fun needsYouKeepsTheOnesThatWaitAndEveryOtherFilterLeavesTheSectionOut() {
        assertEquals(listOf(asking, paused), rows(AgentListSettings(quick = AgentQuickFilter.NeedsYou, now = now)))
        for (filter in AgentQuickFilter.entries - AgentQuickFilter.All - AgentQuickFilter.NeedsYou)
            assertEquals(filter.name, emptyList<AgentBot>(), rows(AgentListSettings(quick = filter, now = now)))
        assertTrue(bot("Waits", AgentBotStatus.NeedsYou).waitsForYou)
        assertTrue(bot("Waits too", AgentBotStatus.Paused, needsYou = 1).waitsForYou)
        assertFalse(working.waitsForYou)
    }

    @Test fun theComputerFilterApplies() {
        assertEquals(listOf(away, paused), rows(AgentListSettings(machineFilter = "laptop", now = now)))
        assertEquals(emptyList<AgentBot>(), rows(AgentListSettings(machineFilter = "server", now = now)))
    }

    private fun search(query: String) = rows(AgentListSettings(query = query, now = now)).map { it.name }

    @Test fun aSearchFindsABotByItsNameAlone() {
        assertEquals(listOf("Release bot", "Research bot"), search("RE bot"))
        assertEquals(listOf("晨报机器人"), search("机器人")) // i18n-ignore: a bot's own name
        assertEquals("its agent, its words and its purpose are not searched", emptyList<String>(), search("claude"))
        assertEquals(all.map { it.name }, search("  "))
    }

    @Test fun aSearchsConditionsAreReadAsForASession() {
        assertEquals(listOf("Research bot"), search("state:needs_you"))
        assertEquals(listOf("Old bot"), search("state:offline"))
        assertEquals(listOf("Release bot", "Research bot", "mybot"), search("machine:studio"))
        assertEquals(listOf("mybot"), search("state:working my"))
        assertEquals(listOf("Research bot", "Old bot", "mybot", "晨报机器人"), search("since:24h")) // i18n-ignore: a bot's own name
        // What a bot does not have, it does not match: a pin, a project.
        for (query in listOf("is:pinned", "project:app", "model:opus")) assertEquals(query, emptyList<String>(), search(query))
    }

    @Test fun aTimeTheHubDoesNotSayIsNone() {
        assertNull(bot("New", activeAt = null).activeAt)
        assertEquals(now, working.activeAt)
    }

    @Test fun aBotReadsAsASessionOfItsComputerForItsMark() {
        val session = asking.copy(agent = "paseo", agentLabel = "My Grok").asSession
        assertEquals("studio/chat-Research bot", session.key.path)
        assertEquals("My Grok", session.agentLabel)
        assertEquals("bot_mybot:endpoint", working.copy(sessionId = null).asSession.sessionId)
    }
}
