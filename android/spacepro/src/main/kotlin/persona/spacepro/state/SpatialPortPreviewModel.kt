package persona.spacepro.state

import persona.core.contracts.ListeningPort
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.PortGone
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import java.net.URI
import java.util.Locale

enum class SpatialPortPreviewErrorKind {
    PortGone,
    MachineOffline,
    HubOffline,
    Forbidden,
    InvalidPort,
    InvalidPath,
    Unsupported,
    Failed,
}

data class SpatialPortPresenceEntry(
    val listening: Boolean,
    val title: String? = null,
    val checkedAtMs: Long = 0L,
    /** True when confirmed stopped via an explicit 404 (`PortGone`) open/recheck after a potentially stale listing. */
    val confirmedGone: Boolean = false,
) {
    /** Redacts discovered page titles from diagnostic dumps (`P2-05(R20)`). */
    override fun toString(): String =
        "SpatialPortPresenceEntry(listening=$listening, checkedAtMs=$checkedAtMs, confirmedGone=$confirmedGone, title=<redacted>)"
}

sealed interface SpatialPortUiStatus {
    data class Live(val title: String?) : SpatialPortUiStatus {
        override fun toString(): String = "SpatialPortUiStatus.Live(title=<redacted>)"
    }
    data object Gone : SpatialPortUiStatus
    data object Unknown : SpatialPortUiStatus
}

data class SpatialPortProbeFeedback(
    val port: Int,
    val listening: Boolean,
    val title: String? = null,
    val errorKind: SpatialPortPreviewErrorKind? = null,
    val errorDetail: String? = null,
) {
    override fun toString(): String =
        "SpatialPortProbeFeedback(port=$port, listening=$listening, errorKind=$errorKind, title=<redacted>, errorDetail=<redacted>)"
}

data class SpatialDemoPreviewStrings(
    val badge: String,
    val descriptionFmt: String,
    val statusOk: String,
    val hmrReady: String,
    val defaultTitleFmt: String,
)

data class SpatialActivePortPreview(
    val previewToken: Long,
    val machineId: String,
    val machineName: String,
    val remotePort: Int,
    val path: String = "/",
    val secure: Boolean = false,
    val listed: Boolean = false,
    val title: String? = null,
    val localUrl: String? = null,
    val localPort: Int? = null,
    val isDemoPreview: Boolean = false,
    val demoHtml: String? = null,
    val loading: Boolean = false,
    val errorKind: SpatialPortPreviewErrorKind? = null,
    val errorDetail: String? = null,
    val reloadNonce: Int = 0,
    val forcedRecheckAttempted: Boolean = false,
    /** Process-independent random identifier isolating this preview's Chromium WebView profile (`P1-04(R20)`). */
    val isolationProfileId: String = java.util.UUID.randomUUID().toString().replace("-", ""),
) {
    /** Display/copy URL using the computer's own port (never leaking the ephemeral headset loopback port). */
    val displayUrl: String
        get() = "${if (secure) "https" else "http"}://localhost:$remotePort$path"

    /** Redacts preview paths, local URLs, titles, HTML, profile IDs, and errors from diagnostic dumps (`P2-06(R19)`). */
    override fun toString(): String =
        "SpatialActivePortPreview(previewToken=$previewToken, remotePort=$remotePort, " +
            "secure=$secure, listed=$listed, isDemoPreview=$isDemoPreview, loading=$loading, " +
            "errorKind=$errorKind, reloadNonce=$reloadNonce, forcedRecheckAttempted=$forcedRecheckAttempted, " +
            "machineId=<redacted>, path=<redacted>, localUrl=<redacted>, demoHtml=<redacted>, title=<redacted>, errorDetail=<redacted>)"
}

data class SpatialPortPreviewState(
    val hubGeneration: Long = 0L,
    /** Explicit navigation signal bumped ONLY when opening a preview (never on offline transitions). */
    val focusRequestSeq: Long = 0L,
    val activePreview: SpatialActivePortPreview? = null,
    val presenceByKey: Map<String, SpatialPortPresenceEntry> = emptyMap(),
    val probingKeys: Set<String> = emptySet(),
    val customPortDraftByMachine: Map<String, String> = emptyMap(),
    val customPathDraftByMachine: Map<String, String> = emptyMap(),
    val customSecureByMachine: Map<String, Boolean> = emptyMap(),
    val customErrorByMachine: Map<String, SpatialPortPreviewErrorKind> = emptyMap(),
    val probeFeedbackByMachine: Map<String, SpatialPortProbeFeedback> = emptyMap(),
    /**
     * Precomputed ascending future `confirmedGone` expiry epochs per machine (`P2-06(R22)`),
     * bounded globally by [SpatialPortPreviewModel.PRESENCE_CACHE_MAX_ENTRIES] (`<= 64`) so
     * Compose schedules wake-ups for every stopped port in O(1) with zero presence-map scans.
     */
    val confirmedGoneExpiriesByMachine: Map<String, List<Long>> = emptyMap(),
    /**
     * Monotonic baseline and per-machine trust epochs for custom preview drafts (`P1-04(R37)`).
     * Bumped whenever a confirmed machine becomes pending or disappears so stale retained UI
     * callbacks cannot repopulate configuration onto a replacement sharing the same ID.
     */
    val customConfigEpochFloor: Long = 0L,
    val customConfigEpochByMachine: Map<String, Long> = emptyMap(),
) {
    fun customConfigEpochFor(machineId: String): Long =
        maxOf(customConfigEpochByMachine[machineId] ?: customConfigEpochFloor, customConfigEpochFloor)

    /** Redacts custom drafts, paths, and active preview details from diagnostic dumps (`P2-06(R19)`). */
    override fun toString(): String =
        "SpatialPortPreviewState(hubGeneration=$hubGeneration, focusRequestSeq=$focusRequestSeq, " +
            "activePreview=$activePreview, presenceCount=${presenceByKey.size}, probingCount=${probingKeys.size}, " +
            "customDrafts=${customPortDraftByMachine.size}/${customPathDraftByMachine.size}/${customSecureByMachine.size}, " +
            "customErrors=${customErrorByMachine.size}, probeFeedbackCount=${probeFeedbackByMachine.size}, " +
            "customConfigEpochFloor=$customConfigEpochFloor)"
}

/**
 * Pure domain helpers for Wave 46 Native Dev-Server Port Forwarding Preview (`HubPortOpener` + `PortForwarder`).
 */
object SpatialPortPreviewModel {
    const val ACTIVE_PREVIEW_DECK_LIST_KEY = "spacepro_active_port_preview_deck"
    const val PRESENCE_LIVE_TTL_MS = 60_000L
    const val PRESENCE_GONE_TTL_MS = 30_000L
    /** Strict 64-element synchronous UI/lock scan budget (`P2-06(R21)`). */
    const val PRESENCE_CACHE_MAX_ENTRIES = 64
    const val CUSTOM_DRAFT_MAX_ENTRIES = 16
    const val MAX_PORT_DIGITS = 5
    const val MAX_PATH_LENGTH = 512

    private val BOUND_IPV4_LOOPBACK_HOST = "127.0.0.1"
    private val LOOPBACK_HOSTS = setOf("localhost", "127.0.0.1", "::1", "[::1]")
    private val NON_EXTERNAL_LOCAL_HOSTS = setOf("localhost", "127.0.0.1", "0.0.0.0", "::1", "::")
    private val LEADING_SCHEME_PATTERN = Regex("^[A-Za-z][A-Za-z0-9+.-]*:")
    // P2-12(R24): Shared escape-normalized absolute URI stripping covers full RFC 3986 scheme grammar
    // (`scheme://...`), `file:/...`, and common non-authority absolute URI schemes (`mailto:`, `data:`, etc.).

    fun portKey(machineId: String, port: Int): String = "$machineId:$port"

    fun isPreviewAvailable(workspaceMode: WorkspaceMode): Boolean =
        workspaceMode == WorkspaceMode.Demo ||
            (workspaceMode is WorkspaceMode.Live && workspaceMode.connectionState == ConnectionState.Online)

    /** Canonical trust + connectivity gate for dev-server port forwarding and probing (`P1-01`). */
    fun isMachineEligibleForPreview(machine: Machine?): Boolean =
        machine != null && machine.online && !machine.pending

    fun parsePort(raw: String): Int? {
        val trimmed = raw.trim()
        if (trimmed.isEmpty() || trimmed.length > MAX_PORT_DIGITS || !trimmed.all(Char::isDigit)) return null
        val port = trimmed.toIntOrNull() ?: return null
        return port.takeIf { it in 1..65535 }
    }

    /**
     * Filters non-digit characters while retaining up to `MAX_PORT_DIGITS + 1` digits (`P2-07(R23)`)
     * so pasting an overflowing 6+-digit port is rejected by [parsePort] instead of silently truncating
     * into a different valid 5-digit port!
     */
    fun sanitizePortDigits(raw: String): String {
        val cap = MAX_PORT_DIGITS + 1
        val sb = StringBuilder(cap)
        for (i in raw.indices) {
            val ch = raw[i]
            if (ch in '0'..'9') {
                sb.append(ch)
                if (sb.length >= cap) break
            }
        }
        return sb.toString()
    }

    /**
     * Normalizes a user- or link-supplied dev-server path to a safe relative path starting with `/`.
     * Rejects leading schemes (`http:`, `javascript:`, `file:`), protocol-relative (`//evil.com`),
     * backslashes, whitespace, or ISO control chars, while allowing valid query strings containing URLs
     * (e.g. `/callback?next=https://example.com`).
     */
    fun normalizePreviewPath(raw: String?): String? {
        // P2-06(R24): Enforce MAX_PATH_LENGTH BEFORE trimming whitespace so an overlong draft
        // (e.g. 512 valid chars + trailing space + truncated query) is rejected instead of trimmed to 512!
        if (raw != null && raw.length > MAX_PATH_LENGTH) return null
        val trimmed = raw?.trim().orEmpty()
        if (trimmed.isEmpty()) return "/"
        if (trimmed.any { it.isISOControl() || it.isWhitespace() }) return null
        if (trimmed.startsWith("//") || trimmed.startsWith("\\")) return null
        if (LEADING_SCHEME_PATTERN.containsMatchIn(trimmed)) return null
        val pathPart = trimmed.substringBefore('?').substringBefore('#')
        if (pathPart.contains("://") || pathPart.contains('\\')) return null
        val prefixed = if (trimmed.startsWith("/")) trimmed else "/$trimmed"
        // P2-07: Enforce MAX_PATH_LENGTH AFTER prepending leading `/` so normalization is strictly idempotent!
        if (prefixed.length > MAX_PATH_LENGTH) return null
        if (prefixed.startsWith("//")) return null
        // P2-04(R21): Reject malformed percent-escapes and unparseable URI components BEFORE allocating a forwarder!
        for (i in prefixed.indices) {
            if (prefixed[i] == '%') {
                if (i + 2 >= prefixed.length || !isHexDigit(prefixed[i + 1]) || !isHexDigit(prefixed[i + 2])) {
                    return null
                }
            }
        }
        val uriValid = runCatching {
            URI(normalizeUrlForUri("http://127.0.0.1:80$prefixed"))
            true
        }.getOrDefault(false)
        if (!uriValid) return null
        return prefixed
    }

    private fun isHexDigit(ch: Char): Boolean =
        ch in '0'..'9' || ch in 'a'..'f' || ch in 'A'..'F'

    /**
     * Reusable machine-and-port projection (`P1-03`, `P1-05`, `R4`) built on background workers
     * before publishing session snapshots so UI and preview callbacks stay O(1) bounded.
     */
    const val SYNC_INDEX_FALLBACK_SESSION_LIMIT = 64
    const val SYNC_INDEX_FALLBACK_PORT_LIMIT = 64

    /**
     * Strictly O(1)-bounded check (`<= 64` sessions AND `<= 64` total ports, `P1-04(R15)`, `R4`):
     * guarantees synchronous cache-miss indexing NEVER processes an unbounded port list on the UI thread!
     */
    fun isWithinSyncIndexBudget(sessions: List<Session>): Boolean {
        if (sessions.size > SYNC_INDEX_FALLBACK_SESSION_LIMIT) return false
        var totalPorts = 0
        for (session in sessions) {
            totalPorts += session.ports?.size ?: 0
            if (totalPorts > SYNC_INDEX_FALLBACK_PORT_LIMIT) return false
        }
        return true
    }

    data class DiscoveredPortsProjection(
        val byMachine: Map<String, List<ListeningPort>>,
        val listedPortMapByMachine: Map<String, Map<Int, String?>>,
    ) {
        /** Redacts discovered port titles and metadata from diagnostic dumps (`P2-05(R20)`). */
        override fun toString(): String =
            "DiscoveredPortsProjection(machines=${byMachine.size}, listedMachines=${listedPortMapByMachine.size})"

        companion object {
            val EMPTY = DiscoveredPortsProjection(emptyMap(), emptyMap())
        }
    }

    /**
     * Precomputes sorted distinct future `confirmedGone` TTL expiry epochs per machine across the
     * strictly bounded [presenceByKey] cache (`<= PRESENCE_CACHE_MAX_ENTRIES = 64`) so Compose
     * schedules wake-ups for EVERY stopped port in O(1) without scanning [presenceByKey] (`P2-06(R22)`).
     */
    fun buildConfirmedGoneExpiriesByMachine(
        presenceByKey: Map<String, SpatialPortPresenceEntry>,
        nowMs: Long,
    ): Map<String, List<Long>> {
        if (presenceByKey.isEmpty()) return emptyMap()
        val grouped = HashMap<String, MutableList<Long>>()
        for ((key, entry) in presenceByKey) {
            if (!entry.confirmedGone) continue
            val sep = key.lastIndexOf(':')
            if (sep <= 0) continue
            val expiry = entry.checkedAtMs + PRESENCE_GONE_TTL_MS
            if (expiry <= nowMs) continue
            val mid = key.substring(0, sep)
            grouped.getOrPut(mid) { ArrayList(2) }.add(expiry)
        }
        if (grouped.isEmpty()) return emptyMap()
        val out = HashMap<String, List<Long>>(grouped.size)
        for ((mid, list) in grouped) {
            if (list.size > 1) list.sort()
            val deduped = ArrayList<Long>(list.size)
            var prev = Long.MIN_VALUE
            for (ts in list) {
                if (ts != prev) {
                    deduped.add(ts)
                    prev = ts
                }
            }
            out[mid] = java.util.Collections.unmodifiableList(deduped)
        }
        return java.util.Collections.unmodifiableMap(out)
    }

    /**
     * Computes the earliest future `confirmedGone` TTL expiry for [machineId] by scanning ONLY the
     * bounded [presenceByKey] cache (`<= PRESENCE_CACHE_MAX_ENTRIES = 64`), NEVER the unbounded
     * discovered-port list (`P1-05`, `R4`, `P2-06(R21)`).
     */
    fun nextConfirmedGoneExpiryMs(
        machineId: String,
        presenceByKey: Map<String, SpatialPortPresenceEntry>,
        nowMs: Long,
    ): Long? {
        if (machineId.isBlank() || presenceByKey.isEmpty()) return null
        val prefix = "$machineId:"
        var earliest: Long? = null
        for ((key, entry) in presenceByKey) {
            if (!entry.confirmedGone || !key.startsWith(prefix)) continue
            val expiry = entry.checkedAtMs + PRESENCE_GONE_TTL_MS
            if (expiry > nowMs && (earliest == null || expiry < earliest)) {
                earliest = expiry
            }
        }
        return earliest
    }

    /**
     * Single-pass O(S + P log P) projection building BOTH sorted listening-port lists and O(1)
     * `port -> title` lookup maps per machine across active agent sessions (`P1-03`, `R4`).
     */
    fun buildDiscoveredPortsIndex(
        sessions: List<Session>,
        excludedSessionKeys: Set<SessionKey> = emptySet(),
    ): DiscoveredPortsProjection {
        if (sessions.isEmpty()) return DiscoveredPortsProjection.EMPTY
        val grouped = HashMap<String, LinkedHashMap<Int, ListeningPort>>()
        for (session in sessions) {
            if (session.assistant ||
                session.archived ||
                session.sourceKind == SpatialSessionStreamCoordinator.READ_ONLY_ARCHIVED_STUB_SOURCE_KIND ||
                (excludedSessionKeys.isNotEmpty() && session.key in excludedSessionKeys)
            ) {
                continue
            }
            val mid = session.machineId
            if (mid.isBlank()) continue
            val ports = session.ports ?: continue
            if (ports.isEmpty()) continue
            val byPort = grouped.getOrPut(mid) { LinkedHashMap() }
            for (lp in ports) {
                if (lp.port !in 1..65535) continue
                val existing = byPort[lp.port]
                if (existing == null || (existing.title.isNullOrBlank() && !lp.title.isNullOrBlank())) {
                    byPort[lp.port] = lp
                }
            }
        }
        if (grouped.isEmpty()) return DiscoveredPortsProjection.EMPTY
        val byMachine = HashMap<String, List<ListeningPort>>(grouped.size)
        val listedPortMapByMachine = HashMap<String, Map<Int, String?>>(grouped.size)
        for ((mid, byPort) in grouped) {
            val sorted = byPort.values.sortedBy { it.port }
            val portMap = HashMap<Int, String?>(sorted.size)
            for (lp in sorted) {
                portMap[lp.port] = lp.title?.takeIf(String::isNotBlank)
            }
            byMachine[mid] = java.util.Collections.unmodifiableList(sorted)
            listedPortMapByMachine[mid] = java.util.Collections.unmodifiableMap(portMap)
        }
        return DiscoveredPortsProjection(
            byMachine = java.util.Collections.unmodifiableMap(byMachine),
            listedPortMapByMachine = java.util.Collections.unmodifiableMap(listedPortMapByMachine),
        )
    }

    /**
     * Single-pass O(S + P log P) projection grouping discovered listening dev-server ports by
     * `machineId` across all non-archived sessions (`R4`), deduplicated by port (preferring entries
     * with a non-blank `<title>`) and sorted ascending per machine.
     */
    fun discoveredPortsByMachine(sessions: List<Session>): Map<String, List<ListeningPort>> {
        if (sessions.isEmpty()) return emptyMap()
        val grouped = HashMap<String, LinkedHashMap<Int, ListeningPort>>()
        for (session in sessions) {
            if (session.archived) continue
            val mid = session.machineId
            if (mid.isBlank()) continue
            val ports = session.ports ?: continue
            if (ports.isEmpty()) continue
            val byPort = grouped.getOrPut(mid) { LinkedHashMap() }
            for (lp in ports) {
                if (lp.port !in 1..65535) continue
                val existing = byPort[lp.port]
                if (existing == null || (existing.title.isNullOrBlank() && !lp.title.isNullOrBlank())) {
                    byPort[lp.port] = lp
                }
            }
        }
        return grouped.mapValues { (_, byPort) -> byPort.values.sortedBy { it.port } }
    }

    /**
     * Aggregates discovered listening dev-server ports across all non-archived sessions on [machineId],
     * deduplicated by port (preferring entries with a non-blank `<title>`) and sorted ascending.
     */
    fun discoveredPortsForMachine(machineId: String, sessions: List<Session>): List<ListeningPort> {
        if (machineId.isBlank()) return emptyList()
        val byPort = LinkedHashMap<Int, ListeningPort>()
        for (session in sessions) {
            if (session.machineId != machineId || session.archived) continue
            for (lp in session.ports.orEmpty()) {
                if (lp.port !in 1..65535) continue
                val existing = byPort[lp.port]
                if (existing == null || (existing.title.isNullOrBlank() && !lp.title.isNullOrBlank())) {
                    byPort[lp.port] = lp
                }
            }
        }
        return byPort.values.sortedBy { it.port }
    }

    fun listedPortMapForMachine(machineId: String, sessions: List<Session>): Map<Int, String?> =
        discoveredPortsForMachine(machineId, sessions).associate { it.port to it.title?.takeIf(String::isNotBlank) }

    /**
     * Shared listed-first port status projection in the Machines workbench:
     * a currently listed port in `Session.ports` is `Live` unless explicitly invalidated by a confirmed
     * 404 (`PortGone`) open/recheck; unlisted ports fall back to cached probe presence.
     */
    fun resolvePortUiStatus(
        machineId: String,
        port: Int,
        listedPorts: Map<Int, String?>,
        presenceByKey: Map<String, SpatialPortPresenceEntry>,
        nowMs: Long? = null,
    ): SpatialPortUiStatus {
        val rawEntry = presenceByKey[portKey(machineId, port)]
        val entry = if (rawEntry != null && (nowMs == null || isPresenceFresh(rawEntry, nowMs))) rawEntry else null
        if (port in listedPorts) {
            if (entry != null && !entry.listening && entry.confirmedGone) {
                return SpatialPortUiStatus.Gone
            }
            val title = listedPorts[port]?.takeIf(String::isNotBlank) ?: entry?.title?.takeIf(String::isNotBlank)
            return SpatialPortUiStatus.Live(title)
        }
        return when {
            entry == null -> SpatialPortUiStatus.Unknown
            entry.listening -> SpatialPortUiStatus.Live(entry.title?.takeIf(String::isNotBlank))
            else -> SpatialPortUiStatus.Gone
        }
    }

    /**
     * Bounded LRU per-machine entry updater (`P1-09(R18)`, `R4`): keeps custom draft / error / feedback
     * maps strictly bounded (`<= maxEntries`, default 16) so every keystroke copies at most a tiny
     * constant-sized map regardless of total computer roster size!
     */
    fun <V> putBoundedMachineEntry(
        existing: Map<String, V>,
        machineId: String,
        value: V,
        maxEntries: Int = CUSTOM_DRAFT_MAX_ENTRIES,
    ): Pair<Map<String, V>, Set<String>> {
        val cap = maxEntries.coerceAtLeast(1)
        val out = LinkedHashMap<String, V>(minOf(existing.size + 1, cap))
        for ((k, v) in existing) {
            if (k != machineId) out[k] = v
        }
        out[machineId] = value
        var evicted: MutableSet<String>? = null
        val iter = out.entries.iterator()
        while (out.size > cap && iter.hasNext()) {
            val dropped = iter.next().key
            iter.remove()
            if (evicted == null) evicted = HashSet()
            evicted.add(dropped)
        }
        return out to (evicted ?: emptySet())
    }

    /**
     * Inserts [entry] for [key] into a bounded LRU presence cache (`PRESENCE_CACHE_MAX_ENTRIES`),
     * pruning expired entries first so presence memory never grows unbounded (`web/src/lib/port-presence.ts`).
     */
    fun putBoundedPresence(
        existing: Map<String, SpatialPortPresenceEntry>,
        key: String,
        entry: SpatialPortPresenceEntry,
        nowMs: Long,
        maxEntries: Int = PRESENCE_CACHE_MAX_ENTRIES,
    ): Map<String, SpatialPortPresenceEntry> {
        val out = LinkedHashMap<String, SpatialPortPresenceEntry>(minOf(existing.size + 1, maxEntries))
        for ((k, v) in existing) {
            if (k != key && isPresenceFresh(v, nowMs)) {
                out[k] = v
            }
        }
        out[key] = entry
        val iter = out.entries.iterator()
        while (out.size > maxEntries && iter.hasNext()) {
            val _ = iter.next()
            iter.remove()
        }
        return out
    }

    /**
     * Sanitizes WebView- and hub-provided error descriptions (`P2-06(R19)`, `P2-11(R22)`): normalizes
     * diagnostic escapes (`\uXXXX`, `\/`) BEFORE stripping embedded URLs, applies the shared
     * credential/secret redactor, and enforces a final URL-free pass so neither raw nor escaped URLs
     * ever reach published state or rendered error cards.
     */
    fun sanitizeWebErrorDetail(raw: String?): String? {
        if (raw.isNullOrBlank()) return null
        val firstLine = raw.lineSequence().firstOrNull { it.isNotBlank() }?.trim() ?: return null
        // P1-02(R26): Delegate to the single ordered sanitizer so sensitive headers/schemes are masked
        // BEFORE opaque URI stripping across both preview and management surfaces.
        val redacted = SpatialMachineManagementModel.redactErrorText(firstLine) ?: return null
        val finalStripped = SpatialMachineManagementModel.stripDiagnosticAbsoluteUris(redacted)
            .replace(Regex("""\s+"""), " ")
            .trim()
        return finalStripped.takeIf(String::isNotEmpty)
    }

    /**
     * Escapes literal `[` / `]` in post-authority URL components (`path`, `query`, `fragment`) per
     * RFC 3986 while preserving bracketed IPv6 literals inside the authority, so `java.net.URI`
     * parses URLs carrying bracketed IPv6 query values cleanly in O(n) with a zero-alloc fast path.
     */
    fun normalizeUrlForUri(raw: String): String {
        val trimmed = raw.trim()
        val schemeEnd = trimmed.indexOf("://")
        if (schemeEnd <= 0) return trimmed
        val scheme = trimmed.substring(0, schemeEnd)
        if (!scheme.equals("http", ignoreCase = true) && !scheme.equals("https", ignoreCase = true)) {
            return trimmed
        }
        val authorityStart = schemeEnd + 3
        var tailStart = -1
        for (idx in authorityStart until trimmed.length) {
            val ch = trimmed[idx]
            if (ch == '/' || ch == '?' || ch == '#') {
                tailStart = idx
                break
            }
        }
        if (tailStart < 0) return trimmed
        var needsEscape = false
        for (idx in tailStart until trimmed.length) {
            val ch = trimmed[idx]
            if (ch == '[' || ch == ']') {
                needsEscape = true
                break
            }
        }
        if (!needsEscape) return trimmed
        return buildString(trimmed.length + 8) {
            append(trimmed, 0, tailStart)
            for (idx in tailStart until trimmed.length) {
                when (val ch = trimmed[idx]) {
                    '[' -> append("%5B")
                    ']' -> append("%5D")
                    else -> append(ch)
                }
            }
        }
    }

    /**
     * Pure literal IPv4/IPv6 and DNS-root-dot host canonicalizer (NO DNS lookups, `P1-04(R19)`):
     * normalizes trailing DNS dots (`localhost.`, `dev.localhost.`), browser-recognized numeric IPv4
     * literal forms (`0`, `2130706433`, `0x7f000001`, `0177.0.0.1`, `127.1`, `127.x.y.z`, `0.0.0.0`),
     * and ALL valid IPv6 literals (`[::]`, `[::1]`, `[::ffff:127.0.0.1]`, `[0:0:0:0:0:0:0:1]`).
     */
    private fun canonicalLiteralHost(rawHost: String): String {
        val stripped = rawHost.trim().removePrefix("[").removeSuffix("]").lowercase(Locale.ROOT)
        if (stripped.isEmpty()) return ""
        val noZone = stripped.substringBefore('%')
        val noDot = noZone.trimEnd('.')
        if (noDot.isEmpty()) return ""
        if (':' in noDot) {
            parseIpv6Bytes(noDot)?.let { bytes ->
                if (bytes.all { it == 0.toByte() }) return "::"
                val isLoopbackV6 = (0 until 15).all { bytes[it] == 0.toByte() } && bytes[15] == 1.toByte()
                if (isLoopbackV6) return "::1"
                val isV4Mapped = (0 until 10).all { bytes[it] == 0.toByte() } &&
                    bytes[10] == 0xff.toByte() && bytes[11] == 0xff.toByte()
                if (isV4Mapped) {
                    val b0 = bytes[12].toInt() and 0xff
                    val b1 = bytes[13].toInt() and 0xff
                    val b2 = bytes[14].toInt() and 0xff
                    val b3 = bytes[15].toInt() and 0xff
                    if (b0 == 127) return "127.0.0.1"
                    if (b0 == 0 && b1 == 0 && b2 == 0 && b3 == 0) return "0.0.0.0"
                    return "$b0.$b1.$b2.$b3"
                }
                return formatCanonicalIpv6(bytes)
            }
        } else if (noDot[0].isDigit()) {
            parseIpv4Bytes(noDot)?.let { b ->
                if (b[0] == 127) return "127.0.0.1"
                if (b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0) return "0.0.0.0"
                return "${b[0]}.${b[1]}.${b[2]}.${b[3]}"
            }
        }
        return noDot
    }

    private fun formatCanonicalIpv6(bytes: ByteArray): String = buildString(39) {
        for (i in 0 until 8) {
            if (i > 0) append(':')
            val word = ((bytes[i * 2].toInt() and 0xff) shl 8) or (bytes[i * 2 + 1].toInt() and 0xff)
            append(word.toString(16))
        }
    }

    private fun parseIpv4Part(part: String): Long? {
        if (part.isEmpty()) return null
        return when {
            part.startsWith("0x") || part.startsWith("0X") -> {
                val hex = part.substring(2)
                if (hex.isEmpty() || hex.length > 8) null else hex.toLongOrNull(16)
            }
            part.length > 1 && part[0] == '0' -> {
                if (part.length > 12 || !part.all { it in '0'..'7' }) null else part.toLongOrNull(8)
            }
            else -> {
                if (part.length > 10 || !part.all(Char::isDigit)) null else part.toLongOrNull(10)
            }
        }
    }

    /**
     * Parses browser-recognized IPv4 numeric literal forms (1 to 4 dot-separated decimal, `0x` hex,
     * or leading-`0` octal components per WHATWG URL / POSIX `inet_aton`) without DNS lookups.
     */
    private fun parseIpv4Bytes(host: String): IntArray? {
        if (host.isEmpty()) return null
        val parts = host.split('.')
        if (parts.isEmpty() || parts.size > 4) return null
        val nums = LongArray(parts.size) { idx -> parseIpv4Part(parts[idx]) ?: return null }
        val addr: Long = when (nums.size) {
            1 -> {
                if (nums[0] !in 0L..0xffffffffL) return null
                nums[0]
            }
            2 -> {
                if (nums[0] !in 0L..0xffL || nums[1] !in 0L..0xffffffL) return null
                (nums[0] shl 24) or nums[1]
            }
            3 -> {
                if (nums[0] !in 0L..0xffL || nums[1] !in 0L..0xffL || nums[2] !in 0L..0xffffL) return null
                (nums[0] shl 24) or (nums[1] shl 16) or nums[2]
            }
            4 -> {
                if (nums.any { it !in 0L..0xffL }) return null
                (nums[0] shl 24) or (nums[1] shl 16) or (nums[2] shl 8) or nums[3]
            }
            else -> return null
        }
        return intArrayOf(
            ((addr ushr 24) and 0xffL).toInt(),
            ((addr ushr 16) and 0xffL).toInt(),
            ((addr ushr 8) and 0xffL).toInt(),
            (addr and 0xffL).toInt(),
        )
    }

    private fun parseIpv4StrictDottedQuad(host: String): IntArray? {
        val parts = host.split('.')
        if (parts.size != 4) return null
        val out = IntArray(4)
        for (i in 0 until 4) {
            val part = parts[i]
            if (part.isEmpty() || part.length > 3 || !part.all(Char::isDigit)) return null
            val v = part.toIntOrNull() ?: return null
            if (v !in 0..255) return null
            out[i] = v
        }
        return out
    }

    private fun parseIpv6Bytes(host: String): ByteArray? {
        if (host.isEmpty()) return null
        val doubleColon = host.indexOf("::")
        if (doubleColon != host.lastIndexOf("::")) return null
        fun parseGroups(segment: String): List<Int>? {
            if (segment.isEmpty()) return emptyList()
            val tokens = segment.split(':')
            val out = ArrayList<Int>(tokens.size + 1)
            for (idx in tokens.indices) {
                val tok = tokens[idx]
                if (tok.isEmpty()) return null
                if ('.' in tok) {
                    if (idx != tokens.lastIndex) return null
                    val v4 = parseIpv4StrictDottedQuad(tok) ?: return null
                    out.add((v4[0] shl 8) or v4[1])
                    out.add((v4[2] shl 8) or v4[3])
                } else {
                    if (tok.length > 4) return null
                    val v = tok.toIntOrNull(16) ?: return null
                    if (v !in 0..0xffff) return null
                    out.add(v)
                }
            }
            return out
        }
        val words: List<Int> = if (doubleColon >= 0) {
            val left = parseGroups(host.substring(0, doubleColon)) ?: return null
            val right = parseGroups(host.substring(doubleColon + 2)) ?: return null
            val missing = 8 - (left.size + right.size)
            if (missing < 1) return null
            ArrayList<Int>(8).apply {
                addAll(left)
                repeat(missing) { add(0) }
                addAll(right)
            }
        } else {
            val all = parseGroups(host) ?: return null
            if (all.size != 8) return null
            all
        }
        val bytes = ByteArray(16)
        for (i in 0 until 8) {
            bytes[i * 2] = ((words[i] ushr 8) and 0xff).toByte()
            bytes[i * 2 + 1] = (words[i] and 0xff).toByte()
        }
        return bytes
    }

    private fun isNonExternalLocalHost(rawHost: String): Boolean {
        val canon = canonicalLiteralHost(rawHost)
        return canon in NON_EXTERNAL_LOCAL_HOSTS || canon.endsWith(".localhost")
    }

    private fun extractUriHost(uri: URI): String? {
        uri.host?.trim()?.takeIf(String::isNotEmpty)?.let { return it }
        val auth = uri.rawAuthority?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val hostPort = auth.substringAfterLast('@')
        if (hostPort.isEmpty()) return null
        return if (hostPort.startsWith("[")) {
            val close = hostPort.indexOf(']')
            if (close > 1) hostPort.substring(0, close + 1) else null
        } else {
            hostPort.substringBefore(':').takeIf(String::isNotEmpty)
        }
    }

    /**
     * Strict authority & port parser (`P2-08(R19)`):
     * - Supplies the scheme default (`443` for `https`, `80` for `http`) ONLY when no port delimiter is present.
     * - Rejects explicit port `0`, negative ports, out-of-range ports (`> 65535`), empty trailing `:`,
     *   non-digit ports, and malformed authorities!
     */
    internal fun strictAuthorityPort(uri: URI): Int? {
        val scheme = uri.scheme?.lowercase(Locale.ROOT) ?: return null
        if (scheme != "http" && scheme != "https") return null
        val auth = uri.rawAuthority?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val hostPort = auth.substringAfterLast('@')
        if (hostPort.isEmpty()) return null
        val portToken: String? = if (hostPort.startsWith("[")) {
            val close = hostPort.indexOf(']')
            if (close <= 1) return null
            when {
                close == hostPort.lastIndex -> null
                hostPort[close + 1] == ':' -> hostPort.substring(close + 2)
                else -> return null
            }
        } else {
            val firstColon = hostPort.indexOf(':')
            val lastColon = hostPort.lastIndexOf(':')
            if (firstColon != lastColon) return null
            if (firstColon == 0) return null
            if (firstColon > 0) hostPort.substring(firstColon + 1) else null
        }
        if (portToken == null) {
            if (uri.port != -1) return null
            return if (scheme == "https") 443 else 80
        }
        if (portToken.isEmpty() || portToken.length > 5 || !portToken.all(Char::isDigit)) return null
        val parsed = portToken.toIntOrNull() ?: return null
        if (parsed !in 1..65535) return null
        return parsed
    }

    /**
     * Pins a validated `PortForwarder` loopback URL (e.g. `http://localhost:45173/app`) strictly to
     * `127.0.0.1:<localPort>` (`P1-11(R18)`): `PortForwarder` ALWAYS binds IPv4 `127.0.0.1:<localPort>`
     * while IPv6 `[::1]:<localPort>` is best-effort (`PortForwarder.kt:83-90`). Pinning WebView URLs
     * to `127.0.0.1` guarantees WebView connects strictly to our bound IPv4 forwarder listener and
     * NEVER resolves `localhost` or navigates to an unrelated local `[::1]:<localPort>` service!
     */
    fun pinForwardedLoopbackToIpv4(localUrl: String): Pair<String, Int>? {
        // P2-05(R32): Normalize literal brackets/unsafe URI characters identically to `normalizePreviewPath`
        // and `isAllowedForwardedLoopbackUrl` so paths like `/docs/[slug]` never fail post-open parsing!
        val uri = runCatching { URI(normalizeUrlForUri(localUrl)) }.getOrNull() ?: return null
        if (!uri.rawUserInfo.isNullOrEmpty()) return null
        val scheme = uri.scheme?.lowercase(Locale.ROOT) ?: return null
        if (scheme != "http" && scheme != "https") return null
        val host = uri.host?.lowercase(Locale.ROOT) ?: return null
        if (host !in LOOPBACK_HOSTS) return null
        val port = strictAuthorityPort(uri)?.takeIf { uri.port == it } ?: return null
        val path = uri.rawPath?.takeIf(String::isNotEmpty) ?: "/"
        val query = uri.rawQuery?.let { "?$it" }.orEmpty()
        val fragment = uri.rawFragment?.let { "#$it" }.orEmpty()
        return "$scheme://$BOUND_IPV4_LOOPBACK_HOST:$port$path$query$fragment" to port
    }

    /**
     * Strict WebView containment check (`P1-11(R18)`, `P2-08(R19)`): permits navigating ONLY to the
     * guaranteed-bound IPv4 loopback address `127.0.0.1` on the exact [expectedLocalPort] owned by
     * `PortForwarder`, rejecting `localhost`, `[::1]`, userinfo, explicit `:0`, and malformed authorities!
     */
    fun isAllowedForwardedLoopbackUrl(url: String?, expectedLocalPort: Int?): Boolean {
        if (url.isNullOrBlank() || expectedLocalPort == null || expectedLocalPort !in 1..65535) return false
        val uri = runCatching { URI(normalizeUrlForUri(url)) }.getOrNull() ?: return false
        if (!uri.rawUserInfo.isNullOrEmpty()) return false
        val scheme = uri.scheme?.lowercase(Locale.ROOT) ?: return false
        if (scheme != "http" && scheme != "https") return false
        val host = uri.host?.lowercase(Locale.ROOT) ?: return false
        if (host != BOUND_IPV4_LOOPBACK_HOST) return false
        val port = strictAuthorityPort(uri) ?: return false
        return uri.port == expectedLocalPort && port == expectedLocalPort
    }

    /**
     * Unified WebView request/navigation containment policy (`P1-03`, `P1-04(R19)`, `P2-08(R19)`):
     * - Blocks every main-frame navigation (GET, POST form submission, redirect, JS navigation)
     *   whose target is outside the active bound IPv4 loopback origin (`127.0.0.1:<expectedLocalPort>`),
     *   or any network request in Demo mode.
     * - Blocks `file:` / `content:` / `javascript:` and non-HTTP(S)/data/blob schemes on subresources/subframes.
     * - Enforces the exact `127.0.0.1:<expectedLocalPort>` bound-host-and-port allowlist on ALL loopback /
     *   unspecified local HTTP(S) subresources and subframes (`localhost`, `[::1]`, `127.x`, `0.0.0.0`,
     *   `*.localhost`, numeric IPv4/IPv6 loopback forms, wrong ports, explicit `:0`), while still permitting
     *   ordinary remote CDN/API HTTP(S) subresources with valid authorities!
     */
    fun shouldBlockPreviewWebRequest(
        url: String?,
        expectedLocalPort: Int?,
        isDemo: Boolean,
        demoBaseUrl: String?,
        isForMainFrame: Boolean,
    ): Boolean {
        val trimmed = url?.trim().orEmpty()
        if (trimmed.isEmpty()) return isForMainFrame
        if (trimmed.equals("about:blank", ignoreCase = true)) return false
        val normalized = normalizeUrlForUri(trimmed)
        val uri = runCatching { URI(normalized) }.getOrNull() ?: return true
        val scheme = uri.scheme?.lowercase(Locale.ROOT) ?: return true
        if (scheme == "file" || scheme == "content" || scheme == "javascript") return true
        if (isDemo) {
            // Demo preview uses self-contained loadDataWithBaseURL; allow only the exact synthetic base URL.
            if (!isForMainFrame) return scheme != "data"
            val base = demoBaseUrl?.trim()
            return base == null || !trimmed.equals(base, ignoreCase = true)
        }
        if (isForMainFrame) {
            return !isAllowedForwardedLoopbackUrl(normalized, expectedLocalPort)
        }
        if (scheme == "data" || scheme == "blob") return false
        if (scheme != "http" && scheme != "https") return true
        // P1-04(R19) & P2-08(R19): Validate authority/port strictly on HTTP(S) subresources & subframes
        // and enforce exact IPv4 127.0.0.1:<expectedLocalPort> containment for ANY local/loopback host!
        if (strictAuthorityPort(uri) == null) return true
        val host = extractUriHost(uri) ?: return true
        if (isNonExternalLocalHost(host)) {
            return !isAllowedForwardedLoopbackUrl(normalized, expectedLocalPort)
        }
        return false
    }

    /**
     * Isolates main-frame TLS errors from subresource TLS errors (`P2-06`, `P2-08`):
     * callers MUST still call `SslErrorHandler.cancel()` unconditionally (fail-closed),
     * while reporting a fatal preview failure ONLY when the TLS error URL matches the active
     * forwarded loopback main-frame document URL (so same-port different-host or different-path
     * loopback subresources such as `https://127.0.0.1:45173/font.woff2` never destroy a valid preview!).
     */
    fun isMainFrameSslError(
        errorUrl: String?,
        pageUrl: String?,
        expectedLocalPort: Int?,
        trackedMainFrameUrl: String? = null,
    ): Boolean {
        val err = errorUrl?.trim()?.takeIf(String::isNotEmpty) ?: return false
        if (!isAllowedForwardedLoopbackUrl(err, expectedLocalPort)) return false
        val mainDoc = trackedMainFrameUrl?.trim()?.takeIf(String::isNotEmpty)
            ?: pageUrl?.trim()?.takeIf(String::isNotEmpty)
            ?: return false
        return normalizedDocumentKey(err) != null && normalizedDocumentKey(err) == normalizedDocumentKey(mainDoc)
    }

    private fun normalizedDocumentKey(rawUrl: String): String? {
        val uri = runCatching { URI(normalizeUrlForUri(rawUrl)) }.getOrNull() ?: return null
        val scheme = uri.scheme?.lowercase(Locale.ROOT) ?: return null
        val host = uri.host?.lowercase(Locale.ROOT) ?: return null
        val port = strictAuthorityPort(uri) ?: return null
        val path = uri.rawPath?.takeIf(String::isNotEmpty) ?: "/"
        val query = uri.rawQuery?.let { "?$it" }.orEmpty()
        return "$scheme://$host:$port$path$query"
    }

    fun extractValidatedLocalPort(localUrl: String): Int? {
        val uri = runCatching { URI(localUrl.trim()) }.getOrNull() ?: return null
        if (!uri.rawUserInfo.isNullOrEmpty()) return null
        val scheme = uri.scheme?.lowercase(Locale.ROOT) ?: return null
        if (scheme != "http" && scheme != "https") return null
        val host = uri.host?.lowercase(Locale.ROOT) ?: return null
        if (host !in LOOPBACK_HOSTS) return null
        return strictAuthorityPort(uri)?.takeIf { uri.port == it }
    }

    fun isPresenceFresh(entry: SpatialPortPresenceEntry, nowMs: Long): Boolean {
        val ttl = if (entry.listening) PRESENCE_LIVE_TTL_MS else PRESENCE_GONE_TTL_MS
        return nowMs - entry.checkedAtMs < ttl
    }

    fun formatPortChipLabel(port: Int, path: String = "/", title: String? = null, stoppedLabel: String? = null): String {
        val shortPath = path.takeIf { it != "/" }.orEmpty().let {
            if (it.length > 24) it.take(23) + "…" else it
        }
        val detail = stoppedLabel?.takeIf(String::isNotBlank) ?: title?.trim()?.takeIf(String::isNotBlank)
        return ":$port$shortPath" + (detail?.let { " · $it" } ?: "")
    }

    fun classifyOpenError(error: Throwable): Pair<SpatialPortPreviewErrorKind, String?> {
        if (error is PortGone) return SpatialPortPreviewErrorKind.PortGone to null
        if (error is UnsupportedOperationException) return SpatialPortPreviewErrorKind.Unsupported to null
        val hubFailure = error as? HubFailure
        val kind = when {
            hubFailure?.status == 404 -> SpatialPortPreviewErrorKind.PortGone
            hubFailure?.status == 401 || hubFailure?.status == 403 -> SpatialPortPreviewErrorKind.Forbidden
            hubFailure?.kind == HubError.Incompatible || hubFailure?.status == 405 || hubFailure?.status == 501 ->
                SpatialPortPreviewErrorKind.Unsupported
            hubFailure?.kind in setOf(
                HubError.NoNetwork,
                HubError.Unreachable,
                HubError.ConnectionRefused,
                HubError.Timeout,
            ) -> SpatialPortPreviewErrorKind.HubOffline
            else -> SpatialPortPreviewErrorKind.Failed
        }
        val rawDetail = hubFailure?.userMessage?.takeIf(String::isNotBlank)
            ?: hubFailure?.detail?.takeIf(String::isNotBlank)
            ?: hubFailure?.message?.takeUnless { it == hubFailure.kind.name }
        val detail = sanitizeWebErrorDetail(rawDetail)
        return kind to detail
    }

    /**
     * Generates a localized, XSS-safe self-contained HTML preview for offline Demo mode so users
     * and visual QA can exercise the Spatial Dev-Server Preview Deck in Light & Dark Cloud Crystal.
     */
    fun buildDemoPreviewHtml(
        machineName: String,
        port: Int,
        path: String,
        title: String?,
        darkTheme: Boolean,
        strings: SpatialDemoPreviewStrings,
    ): String {
        val rawTitle = title?.takeIf(String::isNotBlank) ?: String.format(Locale.ROOT, strings.defaultTitleFmt, port)
        val safeTitle = escapeHtml(rawTitle)
        val safeMachine = escapeHtml(machineName)
        val safePath = escapeHtml(path)
        val safeBadge = escapeHtml(strings.badge)
        val safeDescription = escapeHtml(String.format(Locale.ROOT, strings.descriptionFmt, machineName))
        val safeStatusOk = escapeHtml(strings.statusOk)
        val safeHmrReady = escapeHtml(strings.hmrReady)
        val bg = if (darkTheme) "#141821" else "#F7F9FC"
        val card = if (darkTheme) "#1D2432" else "#FFFFFF"
        val border = if (darkTheme) "#2E3A50" else "#DCE4F0"
        val ink = if (darkTheme) "#F2F5FA" else "#151C28"
        val muted = if (darkTheme) "#9BA8BD" else "#5A677D"
        val accent = if (darkTheme) "#6CB4FF" else "#1D6CE0"
        return """
            <!doctype html>
            <html>
            <head>
              <meta charset="utf-8" />
              <meta name="viewport" content="width=device-width, initial-scale=1.0" />
              <title>$safeTitle</title>
              <style>
                * { box-sizing: border-box; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; }
                body { margin: 0; padding: 24px; background: $bg; color: $ink; }
                .card { background: $card; border: 1px solid $border; border-radius: 16px; padding: 20px; max-width: 720px; margin: 0 auto; }
                .badge { display: inline-block; padding: 4px 10px; border-radius: 999px; font-size: 12px; font-weight: 600; color: $accent; border: 1px solid $border; margin-bottom: 12px; }
                h1 { margin: 0 0 8px 0; font-size: 22px; }
                p { margin: 0 0 16px 0; color: $muted; font-size: 14px; line-height: 1.5; }
                .meta { display: flex; gap: 12px; flex-wrap: wrap; font-family: ui-monospace, monospace; font-size: 13px; color: $muted; }
                .pill { background: $bg; border: 1px solid $border; border-radius: 8px; padding: 6px 10px; }
              </style>
            </head>
            <body>
              <div class="card">
                <div class="badge">$safeBadge</div>
                <h1>$safeTitle</h1>
                <p>$safeDescription</p>
                <div class="meta">
                  <div class="pill">http://localhost:$port$safePath</div>
                  <div class="pill">$safeMachine</div>
                  <div class="pill">$safeStatusOk</div>
                  <div class="pill">$safeHmrReady</div>
                </div>
              </div>
            </body>
            </html>
        """.trimIndent()
    }

    private fun escapeHtml(raw: String): String = buildString(raw.length) {
        for (ch in raw) {
            when (ch) {
                '&' -> append("&amp;")
                '<' -> append("&lt;")
                '>' -> append("&gt;")
                '"' -> append("&quot;")
                '\'' -> append("&#39;")
                else -> append(ch)
            }
        }
    }
}
