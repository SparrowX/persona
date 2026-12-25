package persona.core.contracts.api

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AgentsChangedEvent
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.ServerEventSerializer
import persona.core.contracts.SessionKey

/** The bots of `GET /api/v1/agents/sessions` (#41188) as the app reads them: only rows with `bot`, each on its own. */
class AgentBotsContractTest {
    private val full = """{"id":"bot_orca-0a1b2c:endpoint","source":"bot_orca-0a1b2c","sessionKey":"endpoint","provider":"bot",
        "title":"Research bot","canSend":true,"unreadCount":2,"rankTimeMs":1761000000000,"previewText":"Three sources agree.",
        "bot":{"machineId":"studio","machineName":"Studio","sessionId":"6f1c","agent":"paseo","agentLabel":"Antigravity",
        "purpose":"Reads papers","status":"needs_you","needsYou":1,"openItems":3,"ask":"Merge the fix today?","later":{"a":1}}}"""

    @Test fun aBotRowIsReadWhole() {
        val bot = AgentBot.decodeList("""{"sessions":[$full]}""").single()
        assertEquals(AgentBot(id = "bot_orca-0a1b2c:endpoint", name = "Research bot", machineId = "studio", machineName = "Studio",
            sessionId = "6f1c", agent = "paseo", agentLabel = "Antigravity", purpose = "Reads papers", status = AgentBotStatus.NeedsYou,
            needsYou = 1, ask = "Merge the fix today?", preview = "Three sources agree.", activeAtMs = 1_761_000_000_000), bot)
        assertEquals(SessionKey("studio", "6f1c"), bot.chat)
    }

    @Test fun rowsOfOtherSourcesAreLeftOutAndTheOrderIsTheHubs() {
        val list = AgentBot.decodeList("""{"sessions":[
            {"id":"lark:agent:one","title":"Somebody's agent","rankTimeMs":9},
            {"id":"bot_b:endpoint","title":"Second by name","rankTimeMs":1,"bot":{"machineId":"studio","status":"idle"}},
            {"id":"bot_a:endpoint","title":"First by name","rankTimeMs":2,"bot":{"machineId":"studio","status":"working"}},
            {"id":"bot_b:endpoint","title":"The same row again","bot":{"machineId":"studio"}}]}""")
        assertEquals(listOf("Second by name", "First by name"), list.map { it.name })
    }

    /** An older hub sends the same rows without `bot`; a hub without personal Agents an empty or missing list. */
    @Test fun anOlderHubHasNoBots() {
        assertEquals(emptyList<AgentBot>(), AgentBot.decodeList("""{"sessions":[{"id":"bot_a:endpoint","provider":"bot","title":"Research bot"}]}"""))
        for (body in listOf("""{"sessions":[]}""", """{"sessions":null}""", "{}")) assertEquals(body, emptyList<AgentBot>(), AgentBot.decodeList(body))
    }

    @Test fun whatIsLeftOutHasQuietDefaults() {
        val bot = AgentBot.decodeList("""{"sessions":[{"id":"bot_a:endpoint","title":"mybot","bot":{"machineId":"studio","ask":"  ","sessionId":""}}]}""").single()
        assertEquals(AgentBot(id = "bot_a:endpoint", name = "mybot", machineId = "studio"), bot)
        assertNull(bot.chat)
    }

    @Test fun aRowThatCannotBeReadLeavesTheOthers() {
        val list = AgentBot.decodeList("""{"sessions":[7,{"id":"bot_x:endpoint","title":"No computer","bot":{}},
            {"id":"bot_y:endpoint","bot":{"machineId":"studio"}},{"title":"No id","bot":{"machineId":"studio"}},
            {"id":"bot_z:endpoint","title":"mybot","rankTimeMs":"soon","previewText":4,"bot":{"machineId":"studio","needsYou":-2,"status":7,"agent":null}}]}""")
        assertEquals(listOf(AgentBot(id = "bot_z:endpoint", name = "mybot", machineId = "studio")), list)
    }

    /** The codec is lenient: without this a proxy's sign-in page would read as a hub without bots and empty the section. */
    @Test fun whatIsNotTheHubsAnswerIsThrown() {
        for (body in listOf("<html>", "", "[]", "null")) assertThrows(body, Exception::class.java) { AgentBot.decodeList(body) }
    }

    @Test fun aStateOfANewerHubReadsAsIdle() {
        assertEquals(AgentBotStatus.entries.toList(), AgentBotStatus.entries.map { AgentBotStatus.fromWire(it.wire) })
        assertEquals(AgentBotStatus.Idle, AgentBotStatus.fromWire("dreaming"))
        assertEquals(AgentBotStatus.Idle, AgentBotStatus.fromWire(null))
    }

    /** The phone keeps the list as it is, for the next start ([AgentBots.bots]). */
    @Test fun theListSurvivesBeingKept() {
        val list = AgentBot.decodeList("""{"sessions":[$full]}""")
        assertEquals(list, JsonCodec.decodeFromString<List<AgentBot>>(JsonCodec.encodeToString(list)))
    }

    @Test fun theHubsAgentsEventIsKnown() {
        for (frame in listOf("""{"type":"agents","session_ids":["bot_a:endpoint"]}""", """{"type":"agents","session_ids":[]}""", """{"type":"agents"}"""))
            assertEquals(frame, AgentsChangedEvent, ServerEvent.decode(frame))
        assertTrue("agents" in JsonCodec.encodeToString(ServerEventSerializer, AgentsChangedEvent))
    }
}
