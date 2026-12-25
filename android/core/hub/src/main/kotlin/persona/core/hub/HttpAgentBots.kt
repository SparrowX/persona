package persona.core.hub

import kotlinx.coroutines.CancellationException
import persona.core.contracts.api.AgentBot
import persona.core.contracts.api.AgentBotsApi

/**
 * Reads the user's bots from `GET /api/v1/agents/sessions` over the live connection. A hub without the route has none; any
 * other failure is thrown, so the caller keeps what it had.
 */
class HttpAgentBots(
    private val connection: OkHttpHubConnection,
    private val isCurrent: () -> Boolean = { true },
) : AgentBotsApi {
    override suspend fun read(): List<AgentBot> {
        if (!isCurrent()) throw CancellationException("Pairing changed")
        val body = try {
            connection.request(PATH).use { it.body?.string().orEmpty() }
        } catch (failure: HubFailure) {
            if (failure.status == 404 || failure.status == 405) return emptyList()
            throw failure
        }
        if (!isCurrent()) throw CancellationException("Pairing changed")
        return AgentBot.decodeList(body)
    }

    private companion object { const val PATH = "/api/v1/agents/sessions" }
}
