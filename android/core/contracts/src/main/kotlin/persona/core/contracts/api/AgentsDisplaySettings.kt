package persona.core.contracts.api

import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.serialization.KSerializer
import kotlinx.serialization.Serializable
import kotlinx.serialization.SerializationException
import kotlinx.serialization.descriptors.PrimitiveKind
import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor
import kotlinx.serialization.descriptors.SerialDescriptor
import kotlinx.serialization.descriptors.buildClassSerialDescriptor
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder
import kotlinx.serialization.json.JsonDecoder
import kotlinx.serialization.json.JsonEncoder
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put

/**
 * Closed wire enum for `GET/PUT /api/v1/agents/display-settings` `grouping` (#18750/#18770).
 * Unknown or empty (`""`) words from the hub normalize to `null` at the contract boundary.
 */
@Serializable(with = AgentsDisplayGroupingSerializer::class)
enum class AgentsDisplayGrouping(val wire: String) {
    Repo("repo"),
    Space("space"),
    Todo("todo"),
    State("state"),
    Machine("machine"),
    App("app"),
    Recent("recent"),
    Direction("direction");

    companion object {
        fun fromWire(value: String?): AgentsDisplayGrouping? = entries.firstOrNull { it.wire == value }
    }
}

object AgentsDisplayGroupingSerializer : KSerializer<AgentsDisplayGrouping> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.AgentsDisplayGrouping", PrimitiveKind.STRING)
    override fun deserialize(decoder: Decoder): AgentsDisplayGrouping {
        val raw = decoder.decodeString()
        return AgentsDisplayGrouping.fromWire(raw)
            ?: throw SerializationException("Unknown AgentsDisplayGrouping: $raw")
    }
    override fun serialize(encoder: Encoder, value: AgentsDisplayGrouping) = encoder.encodeString(value.wire)
}

/**
 * Closed wire enum for `GET/PUT /api/v1/agents/display-settings` `sort` (#18750/#18770).
 * Unknown or empty (`""`) words from the hub normalize to `null` at the contract boundary.
 */
@Serializable(with = AgentsDisplaySortSerializer::class)
enum class AgentsDisplaySort(val wire: String) {
    Priority("priority"),
    Updated("updated"),
    Structural("structural");

    companion object {
        fun fromWire(value: String?): AgentsDisplaySort? = entries.firstOrNull { it.wire == value }
    }
}

object AgentsDisplaySortSerializer : KSerializer<AgentsDisplaySort> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.AgentsDisplaySort", PrimitiveKind.STRING)
    override fun deserialize(decoder: Decoder): AgentsDisplaySort {
        val raw = decoder.decodeString()
        return AgentsDisplaySort.fromWire(raw)
            ?: throw SerializationException("Unknown AgentsDisplaySort: $raw")
    }
    override fun serialize(encoder: Encoder, value: AgentsDisplaySort) = encoder.encodeString(value.wire)
}

/**
 * Closed wire enum for `GET/PUT /api/v1/agents/display-settings` `row_style` (#18851/#18770).
 * Unknown or empty (`""`) words from the hub normalize to `null` at the contract boundary.
 */
@Serializable(with = AgentsDisplayRowStyleSerializer::class)
enum class AgentsDisplayRowStyle(val wire: String) {
    Avatar("avatar"),
    Compact("compact"),
    Cards("cards"),
    List("list");

    companion object {
        fun fromWire(value: String?): AgentsDisplayRowStyle? = entries.firstOrNull { it.wire == value }
    }
}

object AgentsDisplayRowStyleSerializer : KSerializer<AgentsDisplayRowStyle> {
    override val descriptor: SerialDescriptor =
        PrimitiveSerialDescriptor("persona.core.contracts.api.AgentsDisplayRowStyle", PrimitiveKind.STRING)
    override fun deserialize(decoder: Decoder): AgentsDisplayRowStyle {
        val raw = decoder.decodeString()
        return AgentsDisplayRowStyle.fromWire(raw)
            ?: throw SerializationException("Unknown AgentsDisplayRowStyle: $raw")
    }
    override fun serialize(encoder: Encoder, value: AgentsDisplayRowStyle) = encoder.encodeString(value.wire)
}

@Serializable(with = AgentsDisplaySettingsSerializer::class)
data class AgentsDisplaySettings(
    val showBotmux: Boolean,
    val configured: Boolean,
    val useHerdrTabName: Boolean? = null,
    val sortByActivity: Boolean? = null,
    val grouping: AgentsDisplayGrouping? = null,
    val sort: AgentsDisplaySort? = null,
    val rowStyle: AgentsDisplayRowStyle? = null,
    /** True when the hub response carried `grouping` (even `""` or an unknown future word); false on older hubs omitting it. */
    val groupingSupported: Boolean = grouping != null,
    /** True when the hub response carried `sort` (even `""` or an unknown future word); false on older hubs omitting it. */
    val sortSupported: Boolean = sort != null,
    /** True when the hub response carried `row_style` (even `""` or an unknown future word); false on older hubs omitting it. */
    val rowStyleSupported: Boolean = rowStyle != null,
    val hideAgentIntroducedUnread: Boolean? = null,
    val hideDispatchedAgents: Boolean? = null,
)

/**
 * Boundary serializer for [AgentsDisplaySettings]: normalizes empty (`""`), unknown, or non-string wire words to `null`
 * without throwing while preserving whether the hub advertised each field.
 */
object AgentsDisplaySettingsSerializer : KSerializer<AgentsDisplaySettings> {
    override val descriptor: SerialDescriptor =
        buildClassSerialDescriptor("persona.core.contracts.api.AgentsDisplaySettings")

    private fun JsonObject.optionalBoolean(key: String): Boolean? =
        (this[key] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull

    private fun <E> JsonObject.wireEnum(key: String, parse: (String) -> E?): Pair<E?, Boolean> {
        val raw = (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.content ?: return null to false
        return parse(raw) to true
    }

    override fun deserialize(decoder: Decoder): AgentsDisplaySettings {
        val json = decoder as? JsonDecoder ?: throw SerializationException("AgentsDisplaySettings requires JSON")
        val obj = json.decodeJsonElement().jsonObject
        val showBotmux = obj.optionalBoolean("show_botmux")
            ?: throw SerializationException("Missing or invalid show_botmux")
        val configured = obj.optionalBoolean("configured")
            ?: throw SerializationException("Missing or invalid configured")
        val (grouping, groupingSupported) = obj.wireEnum("grouping", AgentsDisplayGrouping::fromWire)
        val (sort, sortSupported) = obj.wireEnum("sort", AgentsDisplaySort::fromWire)
        val (rowStyle, rowStyleSupported) = obj.wireEnum("row_style", AgentsDisplayRowStyle::fromWire)
        return AgentsDisplaySettings(
            showBotmux = showBotmux,
            configured = configured,
            useHerdrTabName = obj.optionalBoolean("use_herdr_tab_name"),
            sortByActivity = obj.optionalBoolean("sort_by_activity"),
            grouping = grouping,
            sort = sort,
            rowStyle = rowStyle,
            groupingSupported = groupingSupported,
            sortSupported = sortSupported,
            rowStyleSupported = rowStyleSupported,
            hideAgentIntroducedUnread = obj.optionalBoolean("hide_agent_introduced_unread"),
            hideDispatchedAgents = obj.optionalBoolean("hide_dispatched_agents"),
        )
    }

    override fun serialize(encoder: Encoder, value: AgentsDisplaySettings) {
        val json = encoder as? JsonEncoder ?: throw SerializationException("AgentsDisplaySettings requires JSON")
        json.encodeJsonElement(
            buildJsonObject {
                put("show_botmux", value.showBotmux)
                put("configured", value.configured)
                value.useHerdrTabName?.let { put("use_herdr_tab_name", it) }
                value.sortByActivity?.let { put("sort_by_activity", it) }
                if (value.groupingSupported || value.grouping != null) put("grouping", value.grouping?.wire.orEmpty())
                if (value.sortSupported || value.sort != null) put("sort", value.sort?.wire.orEmpty())
                if (value.rowStyleSupported || value.rowStyle != null) put("row_style", value.rowStyle?.wire.orEmpty())
                value.hideAgentIntroducedUnread?.let { put("hide_agent_introduced_unread", it) }
                value.hideDispatchedAgents?.let { put("hide_dispatched_agents", it) }
            },
        )
    }
}

interface AgentDisplayApi {
    suspend fun read(): AgentsDisplaySettings
    /** The server returns the winning value even when another client configured it first. */
    suspend fun migrateHidden(): AgentsDisplaySettings
    /** Persists the hub-wide "Use the herdr tab name as the session name" preference (#13899). */
    suspend fun setUseHerdrTabName(enabled: Boolean): AgentsDisplaySettings =
        throw UnsupportedOperationException("Updating use_herdr_tab_name is unsupported")
    /** Persists the hub-wide Agents list grouping (`PUT {"grouping": ...}`, #18750/#18770). */
    suspend fun setGrouping(grouping: AgentsDisplayGrouping): AgentsDisplaySettings =
        throw UnsupportedOperationException("Updating grouping is unsupported")
    /** Persists the hub-wide Agents list sort (`PUT {"sort": ...}`, #18750/#18770). */
    suspend fun setSort(sort: AgentsDisplaySort): AgentsDisplaySettings =
        throw UnsupportedOperationException("Updating sort is unsupported")
    /** Persists the older hub activity-sort toggle (`PUT {"sort_by_activity": ...}`) when `sort` is omitted (#18750). */
    suspend fun setSortByActivity(enabled: Boolean): AgentsDisplaySettings =
        throw UnsupportedOperationException("Updating sort_by_activity is unsupported")
    /** Persists the hub-wide Agents list row style (`PUT {"row_style": ...}`, #18851/#18770). */
    suspend fun setRowStyle(rowStyle: AgentsDisplayRowStyle): AgentsDisplaySettings =
        throw UnsupportedOperationException("Updating row_style is unsupported")
    /** Persists the hub-wide "Quiet Agent-introduced sessions" preference. */
    suspend fun setHideAgentIntroducedUnread(enabled: Boolean): AgentsDisplaySettings =
        throw UnsupportedOperationException("Updating hide_agent_introduced_unread is unsupported")
    /** Persists the hub-wide "Show dispatched Agents only under their conversations" preference (#40686). */
    suspend fun setHideDispatchedAgents(enabled: Boolean): AgentsDisplaySettings =
        throw UnsupportedOperationException("Updating hide_dispatched_agents is unsupported")
}

/** Stable pairing identity for the cache; namespace is only the row's identifier in the merged list. */
data class AgentsDisplayHub(val scope: String, val namespace: String?, val selected: Boolean,
    val hello: StateFlow<SocketHello?>, val api: AgentDisplayApi)

fun interface AgentsDisplayHubs {
    fun paired(): Flow<List<AgentsDisplayHub>>
}
