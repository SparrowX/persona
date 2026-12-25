package persona.android.di

import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBots

/**
 * One hub's bots with their computers in the merged lists' ids, so a tap reaches the right hub's chat. The bot's own id
 * stays: its color goes by it, the same as on the hub's other clients.
 */
internal fun AgentBots.inGroup(names: GroupNames): AgentBots {
    if (names.plain) return this
    val source = this
    return object : AgentBots {
        override val bots = source.bots.map { list -> list.map { it.copy(machineId = names.machineId(it.machineId)) } }
        override suspend fun follow() = source.follow()
    }
}

/** Every paired hub's bots, hub after hub, each in its hub's order. One that cannot be reached keeps what this phone has of it. */
internal fun mergedAgentBots(hubs: List<AgentBots>): AgentBots? = if (hubs.size < 2) hubs.singleOrNull() else object : AgentBots {
    override val bots: Flow<List<AgentBot>> = combine(hubs.map { it.bots }) { lists -> lists.asList().flatten() }
    override suspend fun follow(): Unit = coroutineScope { hubs.forEach { launch { it.follow() } } }
}
