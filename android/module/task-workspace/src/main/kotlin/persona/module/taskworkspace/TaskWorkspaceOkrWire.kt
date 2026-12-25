package persona.module.taskworkspace

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.doubleOrNull
import kotlinx.serialization.json.longOrNull
import kotlin.math.floor

/**
 * Query parameters for read-only Direction OKR board reads (`GET /api/v1/modules/task-workspace/okr/directions/{id}`).
 * By default [presentation] is `false` so compact reads never request raw fact projections; [page] and
 * [observationId] are only forwarded when [presentation] is explicitly `true`.
 */
data class WorkspaceOkrBoardQuery(
    val tenureId: String? = null,
    val presentation: Boolean = false,
    val page: Int? = null,
    val observationId: String? = null,
)

enum class OkrCyclePhase(val wire: String) {
    Planning("planning"),
    Tracking("tracking"),
    Review("review"),
    Closed("closed"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrCyclePhase =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

enum class OkrCycleStatus(val wire: String) {
    Draft("draft"),
    Active("active"),
    Paused("paused"),
    Completed("completed"),
    Archived("archived"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrCycleStatus =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

enum class OkrMetricDirection(val wire: String) {
    LowerIsBetter("lower_is_better"),
    HigherIsBetter("higher_is_better"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrMetricDirection =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

enum class OkrSeriesRole(val wire: String) {
    Primary("primary"),
    Control("control"),
    History("history"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrSeriesRole =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

enum class OkrMeasurementTrust(val wire: String) {
    Missing("missing"),
    Trusted("trusted"),
    Provisional("provisional"),
    Untrusted("untrusted"),
    DefinitionChanged("definition_changed"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrMeasurementTrust =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

enum class OkrTargetStatus(val wire: String) {
    NotConfigured("not_configured"),
    NoBaseline("no_baseline"),
    NoMeasurement("no_measurement"),
    Achieved("achieved"),
    NotAchieved("not_achieved"),
    Incomparable("incomparable"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrTargetStatus =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

enum class OkrBudgetStatus(val wire: String) {
    NotConfigured("not_configured"),
    UnknownState("unknown"),
    Within("within"),
    Exceeded("exceeded"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrBudgetStatus =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

enum class OkrFreshnessState(val wire: String) {
    Fresh("fresh"),
    Stale("stale"),
    Missing("missing"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrFreshnessState =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

enum class OkrCollectionState(val wire: String) {
    Active("active"),
    Unauthorized("unauthorized"),
    Offline("offline"),
    Unconfigured("unconfigured"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrCollectionState =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

enum class OkrPresentationKind(val wire: String) {
    Table("table"),
    MatrixGrid("matrix_grid"),
    Chart("chart"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrPresentationKind =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

enum class OkrPresentationStatus(val wire: String) {
    Active("active"),
    Unconfigured("unconfigured"),
    ContractChanged("contract_changed"),
    CoherenceConflict("coherence_conflict"),
    NoFacts("no_facts"),
    ViewTooLarge("view_too_large"),
    Unknown("");

    companion object {
        fun parse(raw: String?): OkrPresentationStatus =
            entries.firstOrNull { it != Unknown && it.wire == raw } ?: Unknown
    }
}

@Serializable
data class OkrControlsWire(
    @SerialName("ui_visible") val uiVisible: Boolean = true,
    @SerialName("target_accepted") val targetAccepted: Boolean = false,
    @SerialName("collection_authorized") val collectionAuthorized: Boolean = false,
    @SerialName("alerts_subscribed") val alertsSubscribed: Boolean = false,
)

@Serializable
data class OkrCycleWire(
    val id: String = "",
    @SerialName("direction_id") val directionId: String = "",
    @SerialName("tenure_id") val tenureId: String = "",
    val title: String = "",
    val objective: String? = null,
    @SerialName("phase") val rawPhase: String = "",
    @SerialName("period_start") val periodStart: String = "",
    @SerialName("period_end") val periodEnd: String = "",
    @SerialName("status") val rawStatus: String = "",
    @SerialName("previous_cycle_id") val previousCycleId: String? = null,
    val revision: Long = 0L,
) {
    val phase: OkrCyclePhase get() = OkrCyclePhase.parse(rawPhase)
    val status: OkrCycleStatus get() = OkrCycleStatus.parse(rawStatus)
}

@Serializable
data class OkrMetricSpecWire(
    val id: String = "",
    @SerialName("direction_id") val directionId: String = "",
    val title: String = "",
    val unit: String? = null,
    val statistic: String? = null,
    @SerialName("direction") val rawDirection: String = "",
    val baseline: Double? = null,
    val target: Double? = null,
    @SerialName("budget_limit") val budgetLimit: Double? = null,
    @SerialName("definition_version") val definitionVersion: String = "",
    @SerialName("measurement_scope") val measurementScope: String? = null,
) {
    val direction: OkrMetricDirection get() = OkrMetricDirection.parse(rawDirection)
}

@Serializable
data class OkrMetricSeriesWire(
    val id: String = "",
    @SerialName("metric_id") val metricId: String = "",
    @SerialName("env_fingerprint") val envFingerprint: String = "",
    @SerialName("role") val rawRole: String = "",
    @SerialName("baseline_observation_id") val baselineObservationId: String? = null,
    @SerialName("expected_cadence") val expectedCadence: Long? = null,
    @SerialName("stale_after") val staleAfter: Long? = null,
) {
    val role: OkrSeriesRole get() = OkrSeriesRole.parse(rawRole)
}

@Serializable
data class OkrCycleSnapshotWire(
    val cycle: OkrCycleWire = OkrCycleWire(),
    val metrics: List<OkrMetricSpecWire> = emptyList(),
    val series: List<OkrMetricSeriesWire> = emptyList(),
    val revision: Long = 0L,
    @SerialName("updated_at") val updatedAt: String = "",
)

@Serializable
data class OkrSeriesStateWire(
    val series: OkrMetricSeriesWire = OkrMetricSeriesWire(),
    val baseline: Double = 0.0,
    val current: Double = 0.0,
    @SerialName("net_change") val netChange: Double = 0.0,
    @SerialName("verified_self") val verifiedSelf: Double = 0.0,
    @SerialName("verified_external") val verifiedExternal: Double = 0.0,
    val unverified: Double = 0.0,
    @SerialName("progress_ratio") val progressRatio: Double? = null,
    @SerialName("change_rate") val changeRate: Double? = null,
    @SerialName("measurement_trust") val rawMeasurementTrust: String = "",
    @SerialName("target_status") val rawTargetStatus: String = "",
    @SerialName("budget_status") val rawBudgetStatus: String = "",
    @SerialName("baseline_observation_id") val baselineObservationId: String? = null,
    @SerialName("current_observation_id") val currentObservationId: String? = null,
    @SerialName("last_measured_at") val lastMeasuredAt: String? = null,
    @SerialName("freshness_state") val rawFreshnessState: String? = null,
    @SerialName("collection_state") val rawCollectionState: String? = null,
    @SerialName("updated_at") val updatedAt: String = "",
) {
    val measurementTrust: OkrMeasurementTrust get() = OkrMeasurementTrust.parse(rawMeasurementTrust)
    val targetStatus: OkrTargetStatus get() = OkrTargetStatus.parse(rawTargetStatus)
    val budgetStatus: OkrBudgetStatus get() = OkrBudgetStatus.parse(rawBudgetStatus)
    val freshnessState: OkrFreshnessState get() = OkrFreshnessState.parse(rawFreshnessState)
    val collectionState: OkrCollectionState get() = OkrCollectionState.parse(rawCollectionState)
}

@Serializable
data class OkrMetricBoardWire(
    val metric: OkrMetricSpecWire = OkrMetricSpecWire(),
    @SerialName("primary_series_id") val primarySeriesId: String? = null,
    val series: List<OkrSeriesStateWire> = emptyList(),
)

/**
 * Normalized, defensively decoded read-only OKR presentation payload attached only on opt-in
 * `presentation=view` board reads.
 */
data class OkrPresentationViewWire(
    val status: OkrPresentationStatus,
    val reason: String? = null,
    val layoutRevision: Long? = null,
    val schemaVersion: String? = null,
    val contractFingerprint: String? = null,
    val observationId: String? = null,
    val factDigest: String? = null,
    val measuredAt: String? = null,
    val freshnessState: OkrFreshnessState? = null,
    val kind: OkrPresentationKind? = null,
    val page: Int? = null,
    val pageSize: Int? = null,
    val totalRows: Int? = null,
    val hasMore: Boolean = false,
    val view: JsonObject? = null,
)

@Serializable
internal data class RawOkrBoardEnvelope(
    @SerialName("direction_id") val directionId: String = "",
    @SerialName("tenure_id") val tenureId: String = "",
    val controls: OkrControlsWire = OkrControlsWire(),
    @SerialName("controls_revision") val controlsRevision: Long = 0L,
    val cycle: OkrCycleSnapshotWire? = null,
    val metrics: List<OkrMetricBoardWire> = emptyList(),
    val presentation: JsonElement? = null,
)

data class OkrBoardWire(
    val directionId: String = "",
    val tenureId: String = "",
    val controls: OkrControlsWire = OkrControlsWire(),
    val controlsRevision: Long = 0L,
    val cycle: OkrCycleSnapshotWire? = null,
    val metrics: List<OkrMetricBoardWire> = emptyList(),
    val presentation: OkrPresentationViewWire? = null,
)

/**
 * Defensively decodes a raw OKR board JSON payload from `GET /api/v1/modules/task-workspace/okr/directions/{id}`.
 * Preserves unknown enum values and ignores malformed presentation envelopes instead of crashing the board.
 */
fun decodeOkrBoard(body: String, fallbackDirectionId: String = ""): OkrBoardWire {
    val envelope = TaskWorkspaceJson.decodeFromString(RawOkrBoardEnvelope.serializer(), body)
    return OkrBoardWire(
        directionId = envelope.directionId.trim().ifEmpty { fallbackDirectionId.trim() },
        tenureId = envelope.tenureId.trim(),
        controls = envelope.controls,
        controlsRevision = envelope.controlsRevision.coerceAtLeast(0L),
        cycle = envelope.cycle,
        metrics = envelope.metrics,
        presentation = decodeOkrPresentation(envelope.presentation),
    )
}

/**
 * Defensively decodes the optional `presentation` object from an OKR board payload.
 * Mirrors Web's `decodeOkrPresentation`: rejects unknown statuses, parses JSON-stringified `view`
 * payloads into objects, rejects non-object `view` values, and normalizes numeric pagination bounds.
 */
fun decodeOkrPresentation(raw: JsonElement?): OkrPresentationViewWire? {
    val obj = raw as? JsonObject ?: return null
    val status = OkrPresentationStatus.parse(obj.stringField("status"))
    if (status == OkrPresentationStatus.Unknown) return null

    val parsedView: JsonObject? = when (val v = obj["view"]) {
        is JsonObject -> v
        is JsonPrimitive -> if (v.isString) {
            runCatching { TaskWorkspaceJson.parseToJsonElement(v.content) as? JsonObject }.getOrNull()
        } else {
            null
        }
        is JsonArray, is JsonNull, null -> null
    }

    val freshness = obj.stringField("freshness_state")?.let(OkrFreshnessState::parse)
        ?.takeIf { it != OkrFreshnessState.Unknown }
    val kind = obj.stringField("kind")?.let(OkrPresentationKind::parse)
        ?.takeIf { it != OkrPresentationKind.Unknown }

    return OkrPresentationViewWire(
        status = status,
        reason = obj.stringField("reason"),
        layoutRevision = obj.posLongField("layout_revision"),
        schemaVersion = obj.stringField("schema_version"),
        contractFingerprint = obj.stringField("contract_fingerprint"),
        observationId = obj.stringField("observation_id"),
        factDigest = obj.stringField("fact_digest"),
        measuredAt = obj.stringField("measured_at"),
        freshnessState = freshness,
        kind = kind,
        page = obj.posIntField("page"),
        pageSize = obj.posIntField("page_size"),
        totalRows = obj.nonNegIntField("total_rows"),
        hasMore = (obj["has_more"] as? JsonPrimitive)?.booleanOrNull ?: false,
        view = parsedView,
    )
}

private fun JsonObject.stringField(key: String): String? =
    (this[key] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.trim()?.takeIf { it.isNotEmpty() }

private fun JsonObject.posLongField(key: String): Long? {
    val p = this[key] as? JsonPrimitive ?: return null
    if (p.isString) return null
    val asLong = p.longOrNull
    if (asLong != null) return asLong.takeIf { it > 0L }
    val asDouble = p.doubleOrNull?.takeIf { it.isFinite() && it >= 1.0 && it <= Long.MAX_VALUE.toDouble() } ?: return null
    return floor(asDouble).toLong().takeIf { it > 0L }
}

private fun JsonObject.posIntField(key: String): Int? =
    nonNegIntField(key)?.takeIf { it >= 1 }

private fun JsonObject.nonNegIntField(key: String): Int? {
    val p = this[key] as? JsonPrimitive ?: return null
    if (p.isString) return null
    val asLong = p.longOrNull
    if (asLong != null) return asLong.takeIf { it in 0L..Int.MAX_VALUE.toLong() }?.toInt()
    val asDouble = p.doubleOrNull?.takeIf { it.isFinite() && it >= 0.0 && it <= Int.MAX_VALUE.toDouble() } ?: return null
    return floor(asDouble).toInt()
}
