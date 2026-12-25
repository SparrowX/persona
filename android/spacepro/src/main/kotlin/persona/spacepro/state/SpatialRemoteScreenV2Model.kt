package persona.spacepro.state

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import persona.spacepro.pairing.PairingInputParser
import persona.spacepro.remote.ScreenPageScripts
import persona.spacepro.remote.ScreenPhase
import kotlin.math.roundToInt

/** Pure spatial viewport, display-selection, clipboard, and diagnostics rules for Remote Screen v2. */
object RemoteScreenViewportPolicy {
    const val MIN_ZOOM = 1.0f
    const val MAX_ZOOM = 3.0f
    const val ZOOM_STEP = 0.25f
    const val MAX_CLIPBOARD_SEND_CHARS = 4096
    const val MAX_CLIPBOARD_ACQUIRE_CHARS = 16_384
    const val DEFAULT_PRIMARY_DISPLAY_ID = "primary"
    const val DEMO_SECONDARY_DISPLAY_ID = "demo-secondary"

    /** Ergonomic 1-pinch zoom presets covering 100%–300% for 1.75 m micro-OLED inspection. */
    val ZOOM_PRESETS_V2: List<Float> = listOf(1.0f, 1.25f, 1.5f, 2.0f, 3.0f)

    val DEFAULT_PRIMARY_DISPLAY = RemoteScreenDisplayInfo(
        id = DEFAULT_PRIMARY_DISPLAY_ID,
        label = "Primary",
        widthPx = 0,
        heightPx = 0,
        isPrimary = true,
    )

    fun clampZoom(value: Float): Float =
        if (value.isFinite()) value.coerceIn(MIN_ZOOM, MAX_ZOOM) else MIN_ZOOM

    fun zoomIn(current: Float): Float = clampZoom(clampZoom(current) + ZOOM_STEP)

    fun zoomOut(current: Float): Float = clampZoom(clampZoom(current) - ZOOM_STEP)

    /** Maximum absolute pan translation along one axis keeping the scaled viewport free of edge gaps. */
    fun maxPanOffset(zoom: Float, extentPx: Float): Float {
        if (!zoom.isFinite() || !extentPx.isFinite()) return 0f
        val z = clampZoom(zoom)
        if (z <= MIN_ZOOM || extentPx <= 0f) return 0f
        return ((z - MIN_ZOOM) * extentPx) / 2f
    }

    /** Clamps [pan] strictly inside `[-maxPanOffset, +maxPanOffset]`, returning `0f` for non-finite values. */
    fun clampPan(pan: Float, zoom: Float, extentPx: Float): Float {
        if (!pan.isFinite()) return 0f
        val max = maxPanOffset(zoom, extentPx)
        if (max <= 0f) return 0f
        val clamped = pan.coerceIn(-max, max)
        return if (clamped == 0f) 0f else clamped
    }

    /**
     * Normalizes a host display list, deduplicating IDs, guaranteeing at least one entry, and
     * promoting the first retained entry to primary when none is marked [RemoteScreenDisplayInfo.isPrimary].
     */
    fun normalizeDisplays(raw: List<RemoteScreenDisplayInfo>): List<RemoteScreenDisplayInfo> {
        val seen = HashSet<String>(raw.size)
        val cleaned = ArrayList<RemoteScreenDisplayInfo>(raw.size)
        for (item in raw) {
            val id = item.id.trim()
            if (id.isEmpty() || !seen.add(id)) continue
            val label = item.label.trim().ifEmpty { id }
            cleaned += item.copy(
                id = id,
                label = label,
                widthPx = item.widthPx.coerceAtLeast(0),
                heightPx = item.heightPx.coerceAtLeast(0),
            )
        }
        if (cleaned.isEmpty()) return listOf(DEFAULT_PRIMARY_DISPLAY)
        if (cleaned.none { it.isPrimary }) {
            cleaned[0] = cleaned[0].copy(isPrimary = true)
        }
        return cleaned
    }

    /**
     * Clearly scoped virtual display roster for offline Demo mode only so the spatial multi-display
     * switcher can be exercised without ever fabricating extra displays on live single-display hubs.
     */
    fun demoDisplaysFor(machineName: String): List<RemoteScreenDisplayInfo> {
        val base = machineName.trim().ifEmpty { "Demo" }
        return listOf(
            RemoteScreenDisplayInfo(
                id = DEFAULT_PRIMARY_DISPLAY_ID,
                label = "$base · 1",
                widthPx = 2560,
                heightPx = 1440,
                isPrimary = true,
            ),
            RemoteScreenDisplayInfo(
                id = DEMO_SECONDARY_DISPLAY_ID,
                label = "$base · 2",
                widthPx = 1920,
                heightPx = 1080,
                isPrimary = false,
            ),
        )
    }

    fun displaysForTarget(demoMode: Boolean, machineName: String): List<RemoteScreenDisplayInfo> =
        if (demoMode) demoDisplaysFor(machineName) else listOf(DEFAULT_PRIMARY_DISPLAY)
}

/** Describes one remote display entry shown in the Remote Screen display switcher. */
data class RemoteScreenDisplayInfo(
    val id: String,
    val label: String,
    val widthPx: Int = 0,
    val heightPx: Int = 0,
    val isPrimary: Boolean = false,
) {
    val resolutionLabel: String?
        get() = if (widthPx > 0 && heightPx > 0) "${widthPx}×${heightPx}" else null
}

/** Honest transport security state derived from scheme + live [PinnedHubTlsGate] verification. */
enum class RemoteScreenTransportSecurity {
    LoopbackHttp,
    Verifying,
    VerifiedSystemCa,
    VerifiedPin,
    Failed,
    Unknown,
}

/** Maps actual hub URL scheme + verification lifecycle into an honest diagnostics security state. */
object RemoteScreenTransportSecurityResolver {
    fun resolve(
        hubUrl: String?,
        hubFingerprint: String?,
        systemTrusted: Boolean,
        verificationPhase: String?,
        httpsLoadSucceeded: Boolean = false,
        mainFrameError: Boolean = false,
        sslFailed: Boolean = false,
        sslPinOverride: Boolean = false,
    ): RemoteScreenTransportSecurity {
        val normalized = hubUrl?.trim()?.takeIf(String::isNotEmpty) ?: return RemoteScreenTransportSecurity.Unknown
        val isLoopbackHttp = normalized.startsWith("http://", ignoreCase = true) &&
            PairingInputParser.isLoopbackUrl(normalized)
        if (isLoopbackHttp) return RemoteScreenTransportSecurity.LoopbackHttp
        if (sslFailed || verificationPhase == "Failed") return RemoteScreenTransportSecurity.Failed
        return when (verificationPhase) {
            "Checking" -> RemoteScreenTransportSecurity.Verifying
            "Verified" -> when {
                sslPinOverride && !hubFingerprint.isNullOrBlank() -> RemoteScreenTransportSecurity.VerifiedPin
                !systemTrusted && !hubFingerprint.isNullOrBlank() -> RemoteScreenTransportSecurity.VerifiedPin
                systemTrusted && httpsLoadSucceeded && !mainFrameError && !sslPinOverride ->
                    RemoteScreenTransportSecurity.VerifiedSystemCa
                else -> RemoteScreenTransportSecurity.Unknown
            }
            else -> RemoteScreenTransportSecurity.Unknown
        }
    }
}

/** Honest user-facing feedback for the Remote Screen credential-redacted clipboard handoff action. */
enum class RemoteScreenClipboardNote {
    HandedOff,
    HandedOffRedacted,
    HandedOffTruncated,
    HandedOffRedactedAndTruncated,
    Empty,
    ContainsControlChars,
    UnsupportedType,
    TooLarge,
    BlockedNotLive,
    HubTooOld,
    NotReady,
    ReadFailed,
}

/** Sealed outcome of preparing local clipboard text strictly as single-line credential-redacted text. */
sealed interface ClipboardPrepareResult {
    data class Ready(val payload: SanitizedRemoteClipboard) : ClipboardPrepareResult
    data class Rejected(val reason: RemoteScreenClipboardNote) : ClipboardPrepareResult
}

/** Sanitized single-line clipboard payload ready for [persona.spacepro.remote.ScreenKeysyms.ofText]. */
data class SanitizedRemoteClipboard(
    val text: String,
    val truncated: Boolean,
    val redacted: Boolean,
)

/**
 * Prepares local clipboard text for typing into a live remote desktop:
 * - Rejects empty/blank strings as [RemoteScreenClipboardNote.Empty].
 * - Rejects payloads exceeding [RemoteScreenViewportPolicy.MAX_CLIPBOARD_ACQUIRE_CHARS] before running
 *   regex redaction so secrets spanning a truncation boundary can never be split and leaked.
 * - Rejects any payload containing CR, LF, TAB, NUL, C0 (`< 0x20`), or DEL (`0x7f`) so clipboard text
 *   can never unexpectedly emit Return or Tab commands inside a remote terminal.
 * - Redacts URL credentials, `Bearer`/`Basic` headers, standalone Persona pairing tokens (`jp_...`),
 *   and structured JSON / key-value credential fields (`token`, `pair_token`, `device_token`,
 *   `access_token`, `refresh_token`, `auth_token`, `api_key`, `secret`, `password`, `authorization`,
 *   `cookie`, etc.).
 * - Truncates to [RemoteScreenViewportPolicy.MAX_CLIPBOARD_SEND_CHARS] on a UTF-16 code-point boundary.
 */
object RemoteScreenClipboardSanitizer {
    private const val REDACTED_VALUE = "[redacted]"
    private const val MAX_JSON_DEPTH = 8
    private val JSON_PARSER = Json { ignoreUnknownKeys = true }
    private val SENSITIVE_KEYS: Set<String> = setOf(
        "pair_token",
        "device_token",
        "session_token",
        "access_token",
        "refresh_token",
        "auth_token",
        "token",
        "api_key",
        "apikey",
        "client_secret",
        "secret",
        "password",
        "passwd",
        "authorization",
        "set-cookie",
        "cookie",
        "x-api-key",
    )
    private val CREDENTIAL_KEY_GROUP =
        "(?:pair_token|device_token|session_token|access_token|refresh_token|auth_token|token|api_key|apikey|client_secret|secret|password|passwd|authorization|set-cookie|cookie|x-api-key)"
    private val JSON_CREDENTIAL_REGEX = Regex(
        "(?i)(\"$CREDENTIAL_KEY_GROUP\"\\s*:\\s*)(?:\"(?:[^\"\\\\]|\\\\.)*\"|\\{[^}]*\\}|\\[[^]]*\\]|-?\\d+(?:\\.\\d+)?(?:[eE][+-]?\\d+)?|true|false|null)",
    )
    private val COOKIE_HEADER_REGEX = Regex(
        "(?i)(\\b(?:set-cookie|cookie)\\s*[:=]\\s*)([^\\r\\n]+)",
    )
    private val AUTH_HEADER_REGEX = Regex(
        "(?i)(\\b(?:authorization|x-api-key)\\s*[:=]\\s*)([^\\r\\n]+)",
    )
    private val KV_CREDENTIAL_REGEX = Regex(
        "(?i)(\\b$CREDENTIAL_KEY_GROUP\\b\\s*[:=]\\s*)(?:\"([^\"]*)\"|'([^']*)'|([^\\s,;\"'&}]+))",
    )
    private val AUTH_SCHEME_REGEX = Regex(
        "(?i)\\b(bearer|basic)\\s+\\S+",
    )
    private val PAIRING_TOKEN_REGEX = Regex(
        "\\bjp_[0-9a-fA-F]{16,}\\b",
    )

    fun prepare(
        raw: CharSequence?,
        maxSendChars: Int = RemoteScreenViewportPolicy.MAX_CLIPBOARD_SEND_CHARS,
        maxAcquireChars: Int = RemoteScreenViewportPolicy.MAX_CLIPBOARD_ACQUIRE_CHARS,
    ): ClipboardPrepareResult {
        if (raw == null || raw.isEmpty()) {
            return ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.Empty)
        }
        val safeAcquire = maxAcquireChars.coerceAtLeast(1)
        if (raw.length > safeAcquire) {
            return ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.TooLarge)
        }
        var hasPrintable = false
        for (i in 0 until raw.length) {
            val ch = raw[i]
            if (Character.isISOControl(ch) || ch == '\u2028' || ch == '\u2029') {
                return ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.ContainsControlChars)
            }
            if (!Character.isWhitespace(ch)) {
                hasPrintable = true
            }
        }
        if (!hasPrintable) {
            return ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.Empty)
        }

        val input = raw.toString()
        val jsonSanitized = sanitizeJsonIfPossible(input, depth = 0)
        val finalRedacted = if (jsonSanitized != null) {
            jsonSanitized
        } else {
            sanitizePlainText(input)
        }
        val redacted = finalRedacted != input

        val safeMax = maxSendChars.coerceAtLeast(1)
        val (bounded, truncated) = truncateAtCodePointBoundary(finalRedacted, safeMax)
        if (bounded.isEmpty()) {
            return ClipboardPrepareResult.Rejected(RemoteScreenClipboardNote.Empty)
        }
        return ClipboardPrepareResult.Ready(
            SanitizedRemoteClipboard(
                text = bounded,
                truncated = truncated,
                redacted = redacted,
            ),
        )
    }

    private fun sanitizePlainText(input: String): String {
        val urlAndBearerRedacted = SpatialTranscriptActionsModel.redactForClipboard(input)
        val cookieRedacted = COOKIE_HEADER_REGEX.replace(urlAndBearerRedacted) { match ->
            if (match.groupValues[2].trim() == REDACTED_VALUE) match.value
            else "${match.groupValues[1]}$REDACTED_VALUE"
        }
        val headerRedacted = AUTH_HEADER_REGEX.replace(cookieRedacted) { match ->
            if (match.groupValues[2].trim() == REDACTED_VALUE) match.value
            else "${match.groupValues[1]}$REDACTED_VALUE"
        }
        val authRedacted = AUTH_SCHEME_REGEX.replace(headerRedacted) { match ->
            "${match.groupValues[1]} $REDACTED_VALUE"
        }
        val jsonRegexRedacted = JSON_CREDENTIAL_REGEX.replace(authRedacted) { match ->
            "${match.groupValues[1]}\"$REDACTED_VALUE\""
        }
        val kvRedacted = KV_CREDENTIAL_REGEX.replace(jsonRegexRedacted) { match ->
            when {
                match.groupValues[2].isNotEmpty() -> {
                    if (match.groupValues[2] == REDACTED_VALUE) match.value
                    else "${match.groupValues[1]}\"$REDACTED_VALUE\""
                }
                match.groupValues[3].isNotEmpty() -> {
                    if (match.groupValues[3] == REDACTED_VALUE) match.value
                    else "${match.groupValues[1]}'$REDACTED_VALUE'"
                }
                else -> {
                    if (match.groupValues[4] == REDACTED_VALUE) match.value
                    else "${match.groupValues[1]}$REDACTED_VALUE"
                }
            }
        }
        return PAIRING_TOKEN_REGEX.replace(kvRedacted, REDACTED_VALUE)
    }

    private fun sanitizeJsonIfPossible(text: String, depth: Int): String? {
        if (depth > MAX_JSON_DEPTH) return null
        val trimmed = text.trim()
        if (trimmed.isEmpty() || (trimmed[0] != '{' && trimmed[0] != '[' && trimmed[0] != '"')) return null
        val parsed = runCatching { JSON_PARSER.parseToJsonElement(trimmed) }.getOrNull() ?: return null
        val (cleaned, changed) = sanitizeJsonElement(parsed, depth)
        return if (changed) cleaned.toString() else null
    }

    private fun sanitizeJsonElement(element: JsonElement, depth: Int): Pair<JsonElement, Boolean> {
        if (depth > MAX_JSON_DEPTH) return JsonPrimitive(REDACTED_VALUE) to true
        return when (element) {
            is JsonObject -> {
                var changed = false
                val out = LinkedHashMap<String, JsonElement>(element.size)
                for ((key, value) in element) {
                    if (key.lowercase() in SENSITIVE_KEYS) {
                        val alreadyRedacted = value is JsonPrimitive && value.isString && value.content == REDACTED_VALUE
                        if (!alreadyRedacted) changed = true
                        out[key] = JsonPrimitive(REDACTED_VALUE)
                    } else {
                        val (nextVal, valChanged) = sanitizeJsonElement(value, depth + 1)
                        if (valChanged) changed = true
                        out[key] = nextVal
                    }
                }
                JsonObject(out) to changed
            }
            is JsonArray -> {
                var changed = false
                val out = element.map { item ->
                    val (nextItem, itemChanged) = sanitizeJsonElement(item, depth + 1)
                    if (itemChanged) changed = true
                    nextItem
                }
                JsonArray(out) to changed
            }
            is JsonPrimitive -> {
                if (element.isString) {
                    val nested = sanitizeJsonIfPossible(element.content, depth + 1)
                    if (nested != null) {
                        JsonPrimitive(nested) to true
                    } else {
                        val scrubbed = sanitizePlainText(element.content)
                        if (scrubbed != element.content) JsonPrimitive(scrubbed) to true
                        else element to false
                    }
                } else {
                    element to false
                }
            }
        }
    }

    fun noteFor(
        prepared: SanitizedRemoteClipboard,
        outcome: ScreenPageScripts.KeysResult,
    ): RemoteScreenClipboardNote = when (outcome) {
        ScreenPageScripts.KeysResult.Sent -> when {
            prepared.redacted && prepared.truncated -> RemoteScreenClipboardNote.HandedOffRedactedAndTruncated
            prepared.redacted -> RemoteScreenClipboardNote.HandedOffRedacted
            prepared.truncated -> RemoteScreenClipboardNote.HandedOffTruncated
            else -> RemoteScreenClipboardNote.HandedOff
        }
        ScreenPageScripts.KeysResult.Missing -> RemoteScreenClipboardNote.HubTooOld
        ScreenPageScripts.KeysResult.NotReady -> RemoteScreenClipboardNote.NotReady
    }

    private fun truncateAtCodePointBoundary(text: String, maxChars: Int): Pair<String, Boolean> {
        if (text.length <= maxChars) return text to false
        var cut = maxChars
        if (cut > 0 && cut < text.length &&
            Character.isHighSurrogate(text[cut - 1]) &&
            Character.isLowSurrogate(text[cut])
        ) {
            cut--
        }
        if (cut <= 0) return "" to true
        return text.substring(0, cut) to true
    }
}

/** Exact identity tuple fencing every asynchronous Remote Screen WebView evaluation callback. */
data class RemoteScreenEvalIdentity(
    val hubGeneration: Long?,
    val machineId: String?,
    val routeEpoch: Long,
    val reloadNonce: Int,
    val attachedWindowId: Long?,
    val webViewToken: Long,
) {
    fun matches(other: RemoteScreenEvalIdentity?): Boolean =
        other != null &&
            webViewToken > 0L &&
            this == other
}

/** Pure lifecycle snapshot for testing and executing Remote Screen evaluation callbacks atomically. */
data class RemoteScreenEvalSnapshot(
    val identity: RemoteScreenEvalIdentity,
    val phase: ScreenPhase,
    val viewOnly: Boolean,
    val demoMode: Boolean,
    val draftText: String = "",
    val draftEditNonce: Int = 0,
    val keysNote: ScreenPageScripts.KeysNote? = null,
    val viewport: RemoteScreenViewportState = RemoteScreenViewportState(),
    val optionalToolsEnabled: Boolean = true,
    val clipboardEpoch: Long = 0L,
) {
    val canSendKeys: Boolean get() = !demoMode && !viewOnly && phase.takesKeys
    val canSendClipboard: Boolean get() = optionalToolsEnabled && !demoMode && !viewOnly && phase == ScreenPhase.Live
    val isLiveTelemetryAllowed: Boolean get() = !demoMode && phase == ScreenPhase.Live
}

/** In-flight WebView JS evaluation descriptors for pure reducer & seeded property verification. */
sealed interface RemoteScreenEvalOutcome {
    data class Typed(
        val capturedIdentity: RemoteScreenEvalIdentity,
        val capturedDraftNonce: Int,
        val sentText: String,
        val rawResult: String?,
        val rttMs: Long,
    ) : RemoteScreenEvalOutcome

    data class Chord(
        val capturedIdentity: RemoteScreenEvalIdentity,
        val rawResult: String?,
        val rttMs: Long,
    ) : RemoteScreenEvalOutcome

    data class Clipboard(
        val capturedIdentity: RemoteScreenEvalIdentity,
        val prepared: SanitizedRemoteClipboard,
        val rawResult: String?,
        val rttMs: Long,
        val capturedClipboardEpoch: Long = 0L,
    ) : RemoteScreenEvalOutcome

    data class BridgeProbe(
        val capturedIdentity: RemoteScreenEvalIdentity,
        val rawResult: String?,
        val rttMs: Long,
    ) : RemoteScreenEvalOutcome
}

/**
 * Pure reducer enforcing that stale WebView evaluations (mismatched session, route, reload,
 * attachment, or WebView instance, or revoked control/phase eligibility) never mutate drafts,
 * user-facing notes, or bridge telemetry.
 */
object RemoteScreenEvalReducer {
    fun apply(
        current: RemoteScreenEvalSnapshot,
        outcome: RemoteScreenEvalOutcome,
    ): RemoteScreenEvalSnapshot = when (outcome) {
        is RemoteScreenEvalOutcome.Typed -> {
            if (!outcome.capturedIdentity.matches(current.identity) || !current.canSendKeys) {
                return current
            }
            val parsed = ScreenPageScripts.keysResult(outcome.rawResult)
            val exactOk = ScreenPageScripts.isExactJsonOk(outcome.rawResult)
            val nextViewport = if (exactOk) {
                current.viewport.recordBridgeRtt(outcome.rttMs, live = current.isLiveTelemetryAllowed)
            } else {
                current.viewport
            }
            val nextDraft = if (
                parsed == ScreenPageScripts.KeysResult.Sent &&
                current.draftEditNonce == outcome.capturedDraftNonce &&
                current.draftText == outcome.sentText
            ) {
                ""
            } else {
                current.draftText
            }
            current.copy(
                draftText = nextDraft,
                keysNote = ScreenPageScripts.keysNote(parsed, typedText = true),
                viewport = nextViewport,
            )
        }
        is RemoteScreenEvalOutcome.Chord -> {
            if (!outcome.capturedIdentity.matches(current.identity) || !current.canSendKeys) {
                return current
            }
            val parsed = ScreenPageScripts.keysResult(outcome.rawResult)
            val exactOk = ScreenPageScripts.isExactJsonOk(outcome.rawResult)
            val nextViewport = if (exactOk) {
                current.viewport.recordBridgeRtt(outcome.rttMs, live = current.isLiveTelemetryAllowed)
            } else {
                current.viewport
            }
            current.copy(
                keysNote = ScreenPageScripts.keysNote(parsed, typedText = false),
                viewport = nextViewport,
            )
        }
        is RemoteScreenEvalOutcome.Clipboard -> {
            if (!outcome.capturedIdentity.matches(current.identity) ||
                !current.canSendClipboard ||
                outcome.capturedClipboardEpoch != current.clipboardEpoch
            ) {
                return current
            }
            val parsed = ScreenPageScripts.keysResult(outcome.rawResult)
            val exactOk = ScreenPageScripts.isExactJsonOk(outcome.rawResult)
            val nextViewport = if (exactOk) {
                current.viewport.recordBridgeRtt(outcome.rttMs, live = current.isLiveTelemetryAllowed)
            } else {
                current.viewport
            }.withClipboardNote(RemoteScreenClipboardSanitizer.noteFor(outcome.prepared, parsed))
            current.copy(viewport = nextViewport)
        }
        is RemoteScreenEvalOutcome.BridgeProbe -> {
            if (!outcome.capturedIdentity.matches(current.identity) || !current.isLiveTelemetryAllowed) {
                return current
            }
            if (!ScreenPageScripts.isExactJsonOk(outcome.rawResult)) return current
            current.copy(
                viewport = current.viewport.recordBridgeRtt(outcome.rttMs, live = true),
            )
        }
    }
}

/** Pure formatting helpers for the optional Remote Screen diagnostics HUD (no fabricated telemetry). */
object RemoteScreenDiagnosticsFormat {
    fun zoomPercent(zoom: Float): String =
        "${(RemoteScreenViewportPolicy.clampZoom(zoom) * 100f).roundToInt()}%"

    fun panOffset(panX: Float, panY: Float): String {
        val x = safeInt(panX)
        val y = safeInt(panY)
        return "($x, $y)"
    }

    fun viewportSize(widthPx: Float, heightPx: Float): String? {
        if (!widthPx.isFinite() || !heightPx.isFinite()) return null
        val w = widthPx.roundToInt()
        val h = heightPx.roundToInt()
        return if (w > 0 && h > 0) "${w}×${h}" else null
    }

    fun bridgeRttMs(rttMs: Long?): String? {
        if (rttMs == null || rttMs < 0L) return null
        return "${rttMs} ms"
    }

    private fun safeInt(value: Float): Int {
        if (!value.isFinite()) return 0
        val rounded = value.roundToInt()
        return if (rounded == 0) 0 else rounded
    }
}

/**
 * Pure, immutable state machine for Remote Screen v2 viewport zoom, bounded pan, display selection,
 * clipboard feedback, and optional diagnostics HUD.
 *
 * Invariants preserved across every transition and [normalize]:
 * 1. `zoom` is finite and within `[MIN_ZOOM, MAX_ZOOM]`.
 * 2. `viewportWidthPx` and `viewportHeightPx` are finite and `>= 0f`.
 * 3. `panX` and `panY` are finite and strictly bounded by `maxPanOffset(zoom, extent)`.
 * 4. Whenever `zoom <= MIN_ZOOM`, `panX == 0f`, `panY == 0f`, and `panModeEnabled == false`.
 * 5. `displays` is non-empty with unique non-blank IDs, at least one primary entry, and
 *    `selectedDisplayId` always exists in `displays`.
 * 6. `lastBridgeRttMs` is either `null` or `>= 0L`.
 */
data class RemoteScreenViewportState(
    val zoom: Float = RemoteScreenViewportPolicy.MIN_ZOOM,
    val panX: Float = 0f,
    val panY: Float = 0f,
    val viewportWidthPx: Float = 0f,
    val viewportHeightPx: Float = 0f,
    val panModeEnabled: Boolean = false,
    val displays: List<RemoteScreenDisplayInfo> = listOf(RemoteScreenViewportPolicy.DEFAULT_PRIMARY_DISPLAY),
    val selectedDisplayId: String = RemoteScreenViewportPolicy.DEFAULT_PRIMARY_DISPLAY_ID,
    val diagnosticsVisible: Boolean = false,
    val lastBridgeRttMs: Long? = null,
    val clipboardNote: RemoteScreenClipboardNote? = null,
) {
    val activeDisplay: RemoteScreenDisplayInfo
        get() = displays.firstOrNull { it.id == selectedDisplayId } ?: displays.first()

    val isZoomed: Boolean
        get() = zoom > RemoteScreenViewportPolicy.MIN_ZOOM

    val hasPanOffset: Boolean
        get() = panX != 0f || panY != 0f

    fun normalize(): RemoteScreenViewportState {
        val safeZoom = RemoteScreenViewportPolicy.clampZoom(zoom)
        val safeW = if (viewportWidthPx.isFinite() && viewportWidthPx > 0f) viewportWidthPx else 0f
        val safeH = if (viewportHeightPx.isFinite() && viewportHeightPx > 0f) viewportHeightPx else 0f
        val safePanX = RemoteScreenViewportPolicy.clampPan(panX, safeZoom, safeW)
        val safePanY = RemoteScreenViewportPolicy.clampPan(panY, safeZoom, safeH)
        val safePanMode = panModeEnabled && safeZoom > RemoteScreenViewportPolicy.MIN_ZOOM
        val safeDisplays = RemoteScreenViewportPolicy.normalizeDisplays(displays)
        val validSelection = if (safeDisplays.any { it.id == selectedDisplayId }) {
            selectedDisplayId
        } else {
            (safeDisplays.firstOrNull { it.isPrimary } ?: safeDisplays.first()).id
        }
        val safeRtt = lastBridgeRttMs?.takeIf { it >= 0L }
        return copy(
            zoom = safeZoom,
            panX = safePanX,
            panY = safePanY,
            viewportWidthPx = safeW,
            viewportHeightPx = safeH,
            panModeEnabled = safePanMode,
            displays = safeDisplays,
            selectedDisplayId = validSelection,
            lastBridgeRttMs = safeRtt,
        )
    }

    fun setZoom(targetZoom: Float): RemoteScreenViewportState {
        val nextZoom = RemoteScreenViewportPolicy.clampZoom(targetZoom)
        return copy(
            zoom = nextZoom,
            panX = RemoteScreenViewportPolicy.clampPan(panX, nextZoom, viewportWidthPx),
            panY = RemoteScreenViewportPolicy.clampPan(panY, nextZoom, viewportHeightPx),
            panModeEnabled = panModeEnabled && nextZoom > RemoteScreenViewportPolicy.MIN_ZOOM,
        ).normalize()
    }

    fun zoomIn(): RemoteScreenViewportState = setZoom(RemoteScreenViewportPolicy.zoomIn(zoom))

    fun zoomOut(): RemoteScreenViewportState = setZoom(RemoteScreenViewportPolicy.zoomOut(zoom))

    fun resetView(): RemoteScreenViewportState = copy(
        zoom = RemoteScreenViewportPolicy.MIN_ZOOM,
        panX = 0f,
        panY = 0f,
        panModeEnabled = false,
    ).normalize()

    fun setViewportSize(widthPx: Float, heightPx: Float): RemoteScreenViewportState {
        val nextW = if (widthPx.isFinite() && widthPx > 0f) widthPx else 0f
        val nextH = if (heightPx.isFinite() && heightPx > 0f) heightPx else 0f
        return copy(
            viewportWidthPx = nextW,
            viewportHeightPx = nextH,
            panX = RemoteScreenViewportPolicy.clampPan(panX, zoom, nextW),
            panY = RemoteScreenViewportPolicy.clampPan(panY, zoom, nextH),
        ).normalize()
    }

    fun applyPanDelta(dx: Float, dy: Float): RemoteScreenViewportState {
        if (zoom <= RemoteScreenViewportPolicy.MIN_ZOOM) return this
        val safeDx = if (dx.isFinite()) dx else 0f
        val safeDy = if (dy.isFinite()) dy else 0f
        return copy(
            panX = RemoteScreenViewportPolicy.clampPan(panX + safeDx, zoom, viewportWidthPx),
            panY = RemoteScreenViewportPolicy.clampPan(panY + safeDy, zoom, viewportHeightPx),
        ).normalize()
    }

    /** Applies a two-finger pinch gesture safely, ignoring non-positive or non-finite scale factors. */
    fun applyPinch(zoomChange: Float, panDeltaX: Float, panDeltaY: Float): RemoteScreenViewportState {
        val nextZoom = if (zoomChange.isFinite() && zoomChange > 0f) {
            RemoteScreenViewportPolicy.clampZoom(zoom * zoomChange)
        } else {
            zoom
        }
        val safeDx = if (panDeltaX.isFinite()) panDeltaX else 0f
        val safeDy = if (panDeltaY.isFinite()) panDeltaY else 0f
        val nextPanX = RemoteScreenViewportPolicy.clampPan(panX + safeDx, nextZoom, viewportWidthPx)
        val nextPanY = RemoteScreenViewportPolicy.clampPan(panY + safeDy, nextZoom, viewportHeightPx)
        return copy(
            zoom = nextZoom,
            panX = nextPanX,
            panY = nextPanY,
            panModeEnabled = panModeEnabled && nextZoom > RemoteScreenViewportPolicy.MIN_ZOOM,
        ).normalize()
    }

    fun setPanMode(enabled: Boolean): RemoteScreenViewportState =
        copy(panModeEnabled = enabled && zoom > RemoteScreenViewportPolicy.MIN_ZOOM).normalize()

    fun selectDisplay(displayId: String): RemoteScreenViewportState {
        if (displays.none { it.id == displayId } || displayId == selectedDisplayId) return this
        return copy(
            selectedDisplayId = displayId,
            panX = 0f,
            panY = 0f,
            clipboardNote = null,
        ).normalize()
    }

    fun withDisplays(nextDisplays: List<RemoteScreenDisplayInfo>): RemoteScreenViewportState {
        val normalized = RemoteScreenViewportPolicy.normalizeDisplays(nextDisplays)
        val stillPresent = normalized.any { it.id == selectedDisplayId }
        val nextSelected = if (stillPresent) {
            selectedDisplayId
        } else {
            (normalized.firstOrNull { it.isPrimary } ?: normalized.first()).id
        }
        if (stillPresent && normalized == displays) return this
        return copy(
            displays = normalized,
            selectedDisplayId = nextSelected,
            panX = if (stillPresent) panX else 0f,
            panY = if (stillPresent) panY else 0f,
            clipboardNote = if (stillPresent) clipboardNote else null,
        ).normalize()
    }

    fun toggleDiagnostics(): RemoteScreenViewportState =
        copy(diagnosticsVisible = !diagnosticsVisible).normalize()

    fun recordBridgeRtt(rttMs: Long?, live: Boolean): RemoteScreenViewportState {
        if (!live) return copy(lastBridgeRttMs = null).normalize()
        val safeRtt = rttMs?.takeIf { it >= 0L } ?: return this
        return copy(lastBridgeRttMs = safeRtt).normalize()
    }

    fun clearTelemetryAndFeedbackForPhase(
        phase: ScreenPhase,
        viewOnly: Boolean,
        demoMode: Boolean,
        optionalToolsEnabled: Boolean = true,
    ): RemoteScreenViewportState {
        val liveControl = optionalToolsEnabled && !demoMode && !viewOnly && phase == ScreenPhase.Live
        val nextRtt = if (!demoMode && phase == ScreenPhase.Live) lastBridgeRttMs else null
        val nextNote = if (liveControl) clipboardNote else null
        if (nextRtt == lastBridgeRttMs && nextNote == clipboardNote) return this
        return copy(lastBridgeRttMs = nextRtt, clipboardNote = nextNote).normalize()
    }

    fun withClipboardNote(note: RemoteScreenClipboardNote?): RemoteScreenViewportState =
        copy(clipboardNote = note).normalize()

    fun clearForSessionChange(): RemoteScreenViewportState = copy(
        zoom = RemoteScreenViewportPolicy.MIN_ZOOM,
        panX = 0f,
        panY = 0f,
        panModeEnabled = false,
        lastBridgeRttMs = null,
        clipboardNote = null,
    ).normalize()
}
