package persona.core.contracts.api

import kotlinx.coroutines.flow.Flow
import kotlinx.serialization.Serializable
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.longOrNull
import persona.core.contracts.JsonCodec
import persona.core.contracts.SessionKey

/** What a bot is doing: a closed set the hub decides. A word this app does not know yet reads as [Idle]. */
enum class AgentBotStatus(val wire: String) {
    NeedsYou("needs_you"), Working("working"), Paused("paused"), Idle("idle"), Unavailable("unavailable");

    companion object {
        fun fromWire(value: String?): AgentBotStatus = entries.firstOrNull { it.wire == value } ?: Idle
    }
}

/**
 * One of the user's bots: a row of `GET /api/v1/agents/sessions` that carries `bot` (docs/protocol/protocol.md "Personal
 * Agent source status"). Its state, words and counts are the hub's; the app derives none of them.
 */
@Serializable
data class AgentBot(
    /** The row's id, the same through restarts and the bot's new chats. Its color goes by it on every client. */
    val id: String,
    val name: String,
    /** The computer it runs on, and that computer's name when the hub knows one. */
    val machineId: String,
    val machineName: String? = null,
    /** The session of its open chat; null while no list has it. */
    val sessionId: String? = null,
    /** What it runs, as `Session.agent`, and that agent's own name when the app does not know it, as `Session.agent_label`. */
    val agent: String? = null,
    val agentLabel: String? = null,
    /** What it is for, one line. */
    val purpose: String? = null,
    val status: AgentBotStatus = AgentBotStatus.Idle,
    /** Its items waiting on the user. */
    val needsYou: Int = 0,
    /** One plain line of the newest question waiting. */
    val ask: String? = null,
    /** Its chat's newest words, one plain line. */
    val preview: String? = null,
    /** Its last activity in epoch milliseconds; 0 when the hub does not say. */
    val activeAtMs: Long = 0,
) {
    /** Its open chat, the computer's ordinary Agent chat; null while there is none to open from here. */
    val chat: SessionKey? get() = sessionId?.let { SessionKey(machineId, it) }

    companion object {
        /**
         * The bots in an answer of `GET /api/v1/agents/sessions`, in its order. Rows without `bot` are other personal Agents,
         * which this app does not list; a bot without a name or a computer is left out alone. Anything but a JSON object is
         * not the hub's answer (a proxy's sign-in page) and is thrown, so it never reads as a hub without bots.
         */
        fun decodeList(body: String): List<AgentBot> {
            val answer = JsonCodec.parseToJsonElement(body) as? JsonObject ?: throw SerializationException("Not a session list")
            return (answer["sessions"] as? JsonArray).orEmpty().mapNotNull(::of).distinctBy(AgentBot::id)
        }

        private fun of(element: JsonElement): AgentBot? {
            val row = element as? JsonObject ?: return null
            val bot = row["bot"] as? JsonObject ?: return null
            return AgentBot(
                id = row.text("id") ?: return null,
                name = row.text("title") ?: return null,
                machineId = bot.text("machineId") ?: return null,
                machineName = bot.text("machineName"),
                sessionId = bot.text("sessionId"),
                agent = bot.text("agent"),
                agentLabel = bot.text("agentLabel"),
                purpose = bot.text("purpose"),
                status = AgentBotStatus.fromWire(bot.text("status")),
                needsYou = (bot["needsYou"] as? JsonPrimitive)?.intOrNull?.coerceAtLeast(0) ?: 0,
                ask = bot.text("ask"),
                preview = row.text("previewText"),
                activeAtMs = (row["rankTimeMs"] as? JsonPrimitive)?.longOrNull?.coerceAtLeast(0) ?: 0,
            )
        }

        private fun JsonObject.text(key: String): String? =
            (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.takeIf(String::isNotEmpty)
    }
}

/** Reads the bots one hub lists; none from a hub that has no such list. */
fun interface AgentBotsApi {
    suspend fun read(): List<AgentBot>
}

/** The bots of the paired hubs. */
interface AgentBots {
    /** As last listed, kept on this phone, so a page draws them before any answer. */
    val bots: Flow<List<AgentBot>>

    /**
     * Keeps [bots] current for as long as it runs, while a page shows them: it reads the list now, after a reconnect and
     * whenever the hub says it changed. A read that fails keeps what is there.
     */
    suspend fun follow()
}
