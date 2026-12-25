package persona.module.taskworkspace

import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.doubleOrNull
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.ExtensionView
import persona.core.contracts.api.ExtensionViewItem
import java.text.NumberFormat
import java.util.Locale
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.floor

private const val MAX_FALLBACK_CODE_POINTS = 2_000
private const val MAX_JSON_DEPTH = 32

/** Immutable snapshot/layout anchor pinning same-snapshot pagination across requests. */
data class OkrPresentationAnchor(
    val observationId: String = "",
    val factDigest: String = "",
    val layoutRevision: Long = 0L,
    val contractFingerprint: String = "",
)

/** 1-indexed pagination bounds and completeness metadata for an active OKR presentation page. */
data class OkrPresentationPageRange(
    val page: Int,
    val pageSize: Int,
    val totalRows: Int,
    val totalPages: Int,
    val startRow: Int,
    val endRow: Int,
    val isCompleteScope: Boolean,
    val hasPrev: Boolean,
    val hasNext: Boolean,
)

enum class OkrPresentationDriftKind {
    SnapshotChanged,
    LayoutChanged,
}

enum class OkrPresentationDegradeReason {
    MissingPayload,
    UnsupportedComponent,
    RendererUnavailable,
    ParseFailed,
}

/**
 * Result of atomically validating a server-projected `presentation.view` payload.
 * [view] is non-null ONLY when every section and every visible component is display-only, supported,
 * and decodes without loss; otherwise the entire view degrades atomically to [fallback].
 */
data class OkrValidatedPresentationView(
    val view: ExtensionView? = null,
    val sanitizedJson: String? = null,
    val fallback: String? = null,
    val degradeReason: OkrPresentationDegradeReason? = null,
)

/** Read-only Direction OKR UI state scoped to a single `(accountScope, manager, directionId)`. */
data class DirectionOkrUiState(
    val directionId: String? = null,
    val loading: Boolean = false,
    val refreshing: Boolean = false,
    val boardOutcome: TaskWorkspaceOutcome<OkrBoardWire>? = null,
    val lastBoard: OkrBoardWire? = null,
    val selectedMetricId: String? = null,
    val presentationExpanded: Boolean = false,
    val presentationLoaded: Boolean = false,
    val presentationLoading: Boolean = false,
    val presentation: OkrPresentationViewWire? = null,
    val presentationAnchor: OkrPresentationAnchor? = null,
    val presentationErrorOutcome: TaskWorkspaceOutcome<Nothing>? = null,
    val presentationDrift: OkrPresentationDriftKind? = null,
) {
    val effectiveBoard: OkrBoardWire?
        get() = (boardOutcome as? TaskWorkspaceOutcome.Loaded)?.value ?: lastBoard

    val activeMetricBoard: OkrMetricBoardWire?
        get() {
            val metrics = effectiveBoard?.metrics.orEmpty()
            if (metrics.isEmpty()) return null
            val targetId = selectedMetricId?.trim().orEmpty()
            if (targetId.isNotEmpty()) {
                metrics.firstOrNull { it.metric.id == targetId }?.let { return it }
            }
            return metrics.first()
        }

    val activeSeries: OkrSeriesStateWire?
        get() = activeMetricBoard?.let(TaskWorkspaceOkrProjection::selectPrimarySeries)
}

/**
 * Pure projection, formatting, drift-detection, pagination, and atomic read-only view validation
 * helpers for Direction OKR (`okr-android-host`, Refs #41219).
 *
 * Never computes business completion rates on the client: every numeric progress/status value comes
 * directly from authoritative server fields.
 */
object TaskWorkspaceOkrProjection {
    const val UNAVAILABLE_VALUE: String = "—"

    private val supportedDisplayTypes = setOf(
        "text", "metric", "progress", "row", "chart", "stat_grid", "markdown", "table",
        "empty", "loading", "header", "breadcrumb", "code", "image", "grid", "carousel",
        "graph", "cell_strip", "matrix_grid", "diagram", "formula",
    )

    private val forbiddenActiveKeys = setOf(
        "__proto__", "constructor", "prototype", "\$expr", "action", "actions", "model",
        "pages", "push", "pop", "set", "button", "buttons", "control", "expand", "load",
        "comment", "reply", "context", "mark_viewed", "draft", "navigate", "line_url",
    )

    private val mediaKeys = setOf("avatar", "thumbnail", "image", "src")

    fun selectPrimarySeries(metricBoard: OkrMetricBoardWire): OkrSeriesStateWire? {
        if (metricBoard.series.isEmpty()) return null
        val primaryId = metricBoard.primarySeriesId?.trim().orEmpty()
        if (primaryId.isNotEmpty()) {
            metricBoard.series.firstOrNull { it.series.id == primaryId }?.let { return it }
        }
        return metricBoard.series.firstOrNull { it.series.role == OkrSeriesRole.Primary }
            ?: metricBoard.series.first()
    }

    fun extractAnchor(pv: OkrPresentationViewWire?): OkrPresentationAnchor? {
        if (pv == null || pv.status != OkrPresentationStatus.Active) return null
        val obs = pv.observationId.orEmpty()
        val digest = pv.factDigest.orEmpty()
        val rev = pv.layoutRevision ?: 0L
        val fp = pv.contractFingerprint.orEmpty()
        if (obs.isEmpty() && digest.isEmpty() && rev <= 0L && fp.isEmpty()) return null
        return OkrPresentationAnchor(
            observationId = obs,
            factDigest = digest,
            layoutRevision = rev,
            contractFingerprint = fp,
        )
    }

    fun detectDrift(
        anchor: OkrPresentationAnchor?,
        incoming: OkrPresentationViewWire?,
    ): OkrPresentationDriftKind? {
        if (anchor == null || incoming == null) return null
        if (incoming.status == OkrPresentationStatus.ContractChanged) {
            return OkrPresentationDriftKind.LayoutChanged
        }
        if (incoming.status == OkrPresentationStatus.CoherenceConflict) {
            return OkrPresentationDriftKind.SnapshotChanged
        }
        if (incoming.status != OkrPresentationStatus.Active) return null

        val incomingRev = incoming.layoutRevision
        if ((anchor.layoutRevision > 0L && incomingRev != null && incomingRev != anchor.layoutRevision) ||
            (anchor.contractFingerprint.isNotEmpty() &&
                !incoming.contractFingerprint.isNullOrEmpty() &&
                incoming.contractFingerprint != anchor.contractFingerprint)
        ) {
            return OkrPresentationDriftKind.LayoutChanged
        }

        if ((anchor.observationId.isNotEmpty() &&
                !incoming.observationId.isNullOrEmpty() &&
                incoming.observationId != anchor.observationId) ||
            (anchor.factDigest.isNotEmpty() &&
                !incoming.factDigest.isNullOrEmpty() &&
                incoming.factDigest != anchor.factDigest)
        ) {
            return OkrPresentationDriftKind.SnapshotChanged
        }
        return null
    }

    fun computePageRange(pv: OkrPresentationViewWire): OkrPresentationPageRange {
        val page = (pv.page ?: 1).coerceAtLeast(1)
        val pageSize = (pv.pageSize ?: 1).coerceAtLeast(1)
        val totalRows = (pv.totalRows ?: 0).coerceAtLeast(0)
        val totalPages = if (totalRows > 0) {
            ceil(totalRows.toDouble() / pageSize.toDouble()).toInt().coerceAtLeast(1)
        } else {
            1
        }
        val startRow = if (totalRows > 0) minOf(totalRows, (page - 1) * pageSize + 1) else 0
        val endRow = if (totalRows > 0) minOf(totalRows, startRow + pageSize - 1) else 0
        val hasPrev = page > 1
        val hasNext = pv.hasMore || (totalRows > 0 && endRow < totalRows)
        val isCompleteScope = totalRows > 0 && startRow == 1 && endRow == totalRows && !hasNext
        return OkrPresentationPageRange(
            page = page,
            pageSize = pageSize,
            totalRows = totalRows,
            totalPages = totalPages,
            startRow = startRow,
            endRow = endRow,
            isCompleteScope = isCompleteScope,
            hasPrev = hasPrev,
            hasNext = hasNext,
        )
    }

    fun extractFallback(rawView: JsonObject?): String? {
        val raw = (rawView?.get("fallback") as? JsonPrimitive)
            ?.takeIf { it.isString }
            ?.contentOrNull
            ?.trim()
            ?.takeIf { it.isNotEmpty() }
            ?: return null
        return truncateCodePoints(raw, MAX_FALLBACK_CODE_POINTS)
    }

    /**
     * Atomically validates [rawView] as a static read-only `ExtensionView`.
     * Fail-closed: any malformed section (even hidden), unsupported component type, active key,
     * expression payload, or silently dropped item triggers whole-view degradation to [fallback].
     */
    fun validatePresentationView(rawView: JsonObject?): OkrValidatedPresentationView {
        if (rawView == null) {
            return OkrValidatedPresentationView(degradeReason = OkrPresentationDegradeReason.MissingPayload)
        }
        val fallback = extractFallback(rawView)
        if (!isDisplayOnlyData(rawView, depth = 0)) {
            return OkrValidatedPresentationView(
                fallback = fallback,
                degradeReason = OkrPresentationDegradeReason.UnsupportedComponent,
            )
        }
        val rawSections = rawView["sections"] as? JsonArray ?: return OkrValidatedPresentationView(
            fallback = fallback,
            degradeReason = OkrPresentationDegradeReason.UnsupportedComponent,
        )
        var expectedVisibleItems = 0
        val sanitizedSections = mutableListOf<JsonObject>()
        for (secElement in rawSections) {
            val secObj = secElement as? JsonObject ?: return OkrValidatedPresentationView(
                fallback = fallback,
                degradeReason = OkrPresentationDegradeReason.UnsupportedComponent,
            )
            val itemsArray = secObj["items"] as? JsonArray ?: return OkrValidatedPresentationView(
                fallback = fallback,
                degradeReason = OkrPresentationDegradeReason.UnsupportedComponent,
            )
            val secVisible = (secObj["visible"] as? JsonPrimitive)?.booleanOrNull
            if (secVisible == false) continue

            val keptItems = mutableListOf<JsonObject>()
            for (itemElement in itemsArray) {
                val itemObj = itemElement as? JsonObject ?: return OkrValidatedPresentationView(
                    fallback = fallback,
                    degradeReason = OkrPresentationDegradeReason.UnsupportedComponent,
                )
                val itemVisible = (itemObj["visible"] as? JsonPrimitive)?.booleanOrNull
                if (itemVisible == false) continue
                val type = (itemObj["type"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
                if (type == null || type !in supportedDisplayTypes) {
                    return OkrValidatedPresentationView(
                        fallback = fallback,
                        degradeReason = OkrPresentationDegradeReason.UnsupportedComponent,
                    )
                }
                keptItems += sanitizeDisplayItem(itemObj, type)
                expectedVisibleItems += 1
            }

            val sanitizedSec = buildMap<String, JsonElement> {
                secObj["key"]?.let { put("key", it) }
                secObj["title"]?.let { put("title", it) }
                secObj["footer"]?.let { put("footer", it) }
                put("items", JsonArray(keptItems))
            }
            sanitizedSections += JsonObject(sanitizedSec)
        }

        if (expectedVisibleItems == 0) {
            return OkrValidatedPresentationView(
                fallback = fallback,
                degradeReason = OkrPresentationDegradeReason.UnsupportedComponent,
            )
        }

        val viewTitle = (rawView["title"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
        val dedupedSections = if (viewTitle != null && sanitizedSections.size == 1) {
            val only = sanitizedSections.single()
            val secTitle = (only["title"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
            if (secTitle == viewTitle) {
                listOf(JsonObject(only - "title"))
            } else {
                sanitizedSections
            }
        } else {
            sanitizedSections
        }

        val sanitizedRoot = JsonObject(
            buildMap {
                if (viewTitle != null) put("title", JsonPrimitive(viewTitle))
                put("sections", JsonArray(dedupedSections))
            },
        )

        val decoded = runCatching {
            JsonCodec.decodeFromJsonElement(ExtensionView.serializer(), sanitizedRoot)
        }.getOrNull() ?: return OkrValidatedPresentationView(
            fallback = fallback,
            degradeReason = OkrPresentationDegradeReason.ParseFailed,
        )

        val decodedItems = decoded.sections.flatMap { it.items }
        if (decodedItems.size != expectedVisibleItems || decodedItems.any { !isRenderableItem(it) }) {
            return OkrValidatedPresentationView(
                fallback = fallback,
                degradeReason = OkrPresentationDegradeReason.UnsupportedComponent,
            )
        }

        val sanitizedJson = runCatching {
            TaskWorkspaceJson.encodeToString(JsonObject.serializer(), sanitizedRoot)
        }.getOrNull()

        return OkrValidatedPresentationView(
            view = decoded,
            sanitizedJson = sanitizedJson,
            fallback = fallback,
            degradeReason = null,
        )
    }

    private fun isDisplayOnlyData(element: JsonElement, depth: Int): Boolean {
        if (depth > MAX_JSON_DEPTH) return false
        return when (element) {
            is JsonNull -> true
            is JsonPrimitive -> {
                if (element.isString || element.booleanOrNull != null) {
                    true
                } else {
                    element.doubleOrNull?.isFinite() == true
                }
            }
            is JsonArray -> element.all { isDisplayOnlyData(it, depth + 1) }
            is JsonObject -> element.entries.all { (key, value) ->
                key.lowercase(Locale.ROOT) !in forbiddenActiveKeys && isDisplayOnlyData(value, depth + 1)
            }
        }
    }

    private fun sanitizeDisplayItem(item: JsonObject, type: String): JsonObject {
        if (type == "image") {
            val desc = listOfNotNull(
                (item["alt"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.takeIf { it.isNotBlank() },
                (item["caption"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.takeIf { it.isNotBlank() },
            ).joinToString("\n")
            return JsonObject(mapOf("type" to JsonPrimitive("text"), "text" to JsonPrimitive(desc)))
        }
        val filtered = LinkedHashMap<String, JsonElement>(item.size)
        for ((k, v) in item) {
            if (k in mediaKeys) continue
            if (type == "table" && k == "sortable") continue
            if (type == "graph" && (k == "key" || k == "steps")) continue
            filtered[k] = v
        }
        if (type == "carousel") {
            filtered["type"] = JsonPrimitive("grid")
        }
        val tiles = filtered["tiles"] as? JsonArray
        if (tiles != null) {
            filtered["tiles"] = JsonArray(
                tiles.mapNotNull { entry ->
                    (entry as? JsonObject)?.let { obj ->
                        JsonObject(obj.filterKeys { it !in mediaKeys })
                    }
                },
            )
        }
        if (type == "graph") {
            val nodes = filtered["nodes"] as? JsonArray
            if (nodes != null) {
                filtered["nodes"] = JsonArray(
                    nodes.mapNotNull { entry ->
                        (entry as? JsonObject)?.let { obj ->
                            JsonObject(obj - "links")
                        }
                    },
                )
            }
        }
        return JsonObject(filtered)
    }

    private fun isRenderableItem(item: ExtensionViewItem): Boolean = when (item.type) {
        "text", "metric", "progress", "row", "loading" -> true
        "markdown" -> !item.text.isNullOrBlank()
        "table" -> !item.columns.isNullOrEmpty()
        "empty" -> !item.title.isNullOrBlank()
        "chart" -> item.series.orEmpty().any { s -> s.points.isNotEmpty() }
        "stat_grid" -> !item.stats.isNullOrEmpty()
        "header" -> !item.title.isNullOrBlank()
        "breadcrumb" -> !item.crumbs.isNullOrEmpty()
        "code" -> item.text != null
        "grid", "carousel" -> item.tiles.orEmpty().any { it.title.isNotBlank() }
        "graph" -> !item.nodes.isNullOrEmpty()
        "cell_strip" -> !item.cellStrip?.cells.isNullOrEmpty()
        "matrix_grid" -> {
            val mg = item.matrixGrid
            mg != null && mg.columns in 1..16 && mg.cells.isNotEmpty() && mg.cells.size <= 256
        }
        "diagram" -> !item.diagram?.nodes.isNullOrEmpty()
        "formula" -> !item.formula?.terms.isNullOrEmpty()
        else -> false
    }

    /**
     * Returns true only when [series] carries a real current measurement rather than the server's
     * baseline or zero fallback when no current observation exists.
     */
    fun hasCurrentMeasurement(series: OkrSeriesStateWire): Boolean {
        if (series.measurementTrust == OkrMeasurementTrust.Missing) return false
        if (series.targetStatus == OkrTargetStatus.NoMeasurement ||
            series.targetStatus == OkrTargetStatus.NoBaseline
        ) {
            return false
        }
        if (series.measurementTrust == OkrMeasurementTrust.Untrusted &&
            series.currentObservationId.isNullOrBlank() &&
            series.freshnessState == OkrFreshnessState.Missing
        ) {
            return false
        }
        if (series.measurementTrust == OkrMeasurementTrust.Unknown &&
            series.currentObservationId.isNullOrBlank() &&
            series.lastMeasuredAt.isNullOrBlank() &&
            series.freshnessState == OkrFreshnessState.Missing
        ) {
            return false
        }
        return true
    }

    /**
     * Returns true when [series] has a configured baseline, a recorded baseline observation, or a
     * settled current measurement (otherwise `series.baseline` is an uninitialized zero fallback).
     */
    fun hasBaselineValue(metric: OkrMetricSpecWire, series: OkrSeriesStateWire): Boolean {
        if (series.targetStatus == OkrTargetStatus.NoBaseline) return false
        if (metric.baseline != null) return true
        if (!series.baselineObservationId.isNullOrBlank()) return true
        return hasCurrentMeasurement(series)
    }

    fun formatCurrentValue(
        series: OkrSeriesStateWire,
        unit: String?,
        locale: Locale = Locale.getDefault(),
    ): String = if (hasCurrentMeasurement(series)) {
        formatValue(series.current, unit, locale)
    } else {
        UNAVAILABLE_VALUE
    }

    fun formatBaselineValue(
        metric: OkrMetricSpecWire,
        series: OkrSeriesStateWire,
        unit: String?,
        locale: Locale = Locale.getDefault(),
    ): String = if (hasBaselineValue(metric, series)) {
        formatValue(series.baseline, unit, locale)
    } else {
        UNAVAILABLE_VALUE
    }

    fun formatNetChange(
        metric: OkrMetricSpecWire,
        series: OkrSeriesStateWire,
        unit: String?,
        locale: Locale = Locale.getDefault(),
    ): String = if (hasCurrentMeasurement(series) && hasBaselineValue(metric, series)) {
        formatDelta(series.netChange, unit, locale)
    } else {
        UNAVAILABLE_VALUE
    }

    fun formatValue(value: Double, unit: String?, locale: Locale = Locale.getDefault()): String {
        if (!value.isFinite()) return UNAVAILABLE_VALUE
        val formatted = formatNumericScalar(value, locale)
        val cleanUnit = unit?.trim().orEmpty()
        return when {
            cleanUnit.isEmpty() -> formatted
            cleanUnit == "%" -> "$formatted%"
            else -> "$formatted $cleanUnit"
        }
    }

    fun formatDelta(delta: Double, unit: String?, locale: Locale = Locale.getDefault()): String {
        if (!delta.isFinite()) return UNAVAILABLE_VALUE
        val cleanUnit = unit?.trim().orEmpty()
        if (abs(delta) < 1e-9) {
            return when {
                cleanUnit.isEmpty() -> "0"
                cleanUnit == "%" -> "0%"
                else -> "0 $cleanUnit"
            }
        }
        val sign = if (delta > 0) "+" else "−"
        val formatted = formatNumericScalar(abs(delta), locale)
        return when {
            cleanUnit.isEmpty() -> "$sign$formatted"
            cleanUnit == "%" -> "$sign$formatted%"
            else -> "$sign$formatted $cleanUnit"
        }
    }

    /** Formats server-provided `progress_ratio` only; never computes completion rate on the client. */
    fun formatServerProgressPercent(progressRatio: Double?): String? {
        if (progressRatio == null || !progressRatio.isFinite()) return null
        val pct = Math.round(progressRatio * 100.0)
        return "$pct%"
    }

    fun formatPeriodRange(periodStart: String, periodEnd: String): String? {
        val start = shortIsoDate(periodStart)
        val end = shortIsoDate(periodEnd)
        return when {
            start != null && end != null -> "$start – $end"
            start != null -> start
            end != null -> end
            else -> null
        }
    }

    fun shortIsoTimestamp(raw: String?): String? {
        val clean = raw?.trim().orEmpty()
        if (clean.length < 10) return null
        val date = clean.substring(0, 10)
        if (clean.length >= 16 && (clean[10] == 'T' || clean[10] == ' ')) {
            val time = clean.substring(11, 16)
            return "$date $time"
        }
        return date
    }

    private fun shortIsoDate(raw: String): String? {
        val clean = raw.trim()
        if (clean.length < 10) return null
        val prefix = clean.substring(0, 10)
        return prefix.takeIf { it[4] == '-' && it[7] == '-' }
    }

    private fun formatNumericScalar(value: Double, locale: Locale): String {
        val absVal = abs(value)
        val isWhole = abs(value - floor(value)) < 1e-9
        val maxFrac = when {
            absVal >= 100.0 || isWhole -> 0
            absVal >= 10.0 -> 1
            else -> 2
        }
        val nf = NumberFormat.getNumberInstance(locale).apply {
            maximumFractionDigits = maxFrac
            minimumFractionDigits = 0
        }
        return nf.format(value)
    }

    private fun truncateCodePoints(text: String, maxCodePoints: Int): String {
        if (text.length <= maxCodePoints) return text
        var cpCount = 0
        var idx = 0
        while (idx < text.length && cpCount < maxCodePoints) {
            idx = text.offsetByCodePoints(idx, 1)
            cpCount++
        }
        return text.substring(0, idx)
    }
}
