package persona.core.domain.sort

import java.time.Instant
import persona.core.contracts.AgentState
import persona.core.contracts.Session
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotStatus

// The Agents list's Bots section (docs/android/android.md "Bots"): which of the user's bots it lists, and what their rows
// say. A bot's state, words and counts are the hub's (`AgentBot`); nothing here works them out again.

/** What a bot's row says under its name: words of its own, or its state in the list's words. */
sealed interface AgentBotLine {
    data class Words(val text: String) : AgentBotLine
    data class State(val status: AgentBotStatus) : AgentBotLine
}

/** What it asks while it needs you, else what it is doing, else its newest words, else what it is for; null for nothing. */
val AgentBot.line: AgentBotLine?
    get() = when (status) {
        AgentBotStatus.NeedsYou -> ask?.let(AgentBotLine::Words) ?: AgentBotLine.State(status)
        AgentBotStatus.Working, AgentBotStatus.Paused, AgentBotStatus.Unavailable -> AgentBotLine.State(status)
        AgentBotStatus.Idle -> (preview ?: purpose)?.let(AgentBotLine::Words)
    }

/** It waits for you: what the Needs you filter keeps, and what the section's heading counts. */
val AgentBot.waitsForYou: Boolean get() = status == AgentBotStatus.NeedsYou || needsYou > 0

/** Its last activity; null when the hub does not say. */
val AgentBot.activeAt: Instant? get() = activeAtMs.takeIf { it > 0 }?.let(Instant::ofEpochMilli)

/**
 * The bot as a session of its computer, for the rules that read one: a search's conditions ([AgentQuery.admits]) and the
 * agent's mark. Never listed, opened or counted as a session.
 */
val AgentBot.asSession: Session
    get() = Session(machineId = machineId, sessionId = sessionId ?: id, title = name, agent = agent, agentLabelHint = agentLabel,
        state = when (status) {
            AgentBotStatus.NeedsYou -> AgentState.NeedsYou
            AgentBotStatus.Working -> AgentState.Working
            AgentBotStatus.Paused, AgentBotStatus.Idle -> AgentState.Idle
            AgentBotStatus.Unavailable -> AgentState.Offline
        }.wire, updatedAt = activeAt?.toString())

/**
 * The bots the section lists under the list's [settings], in the hub's order: every one, under Needs you the ones that wait
 * for you, under any other quick filter none (it leaves the section out). The computer filter applies. A search looks for
 * its words in a bot's name and reads its conditions as for a session; [machineName] is what the list calls a computer.
 */
fun agentBotRows(bots: List<AgentBot>, settings: AgentListSettings, machineName: (String) -> String? = { null }): List<AgentBot> {
    if (settings.quick != AgentQuickFilter.All && settings.quick != AgentQuickFilter.NeedsYou) return emptyList()
    val query = AgentQuery.parse(settings.query)
    return bots.filter { bot ->
        (settings.quick == AgentQuickFilter.All || bot.waitsForYou) &&
            (settings.machineFilter.isEmpty() || settings.machineFilter == bot.machineId) &&
            query.terms.all { bot.name.contains(it, ignoreCase = true) } &&
            (query.conditions.isEmpty() || query.admits(bot.asSession, pinned = false, machineName(bot.machineId) ?: bot.machineName, settings.now, words = false))
    }
}
