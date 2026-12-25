package persona.spacepro.state

import persona.core.contracts.api.PaneGitOp
import persona.core.contracts.api.PaneGitResult
import persona.spacepro.R

/** One match hit in the terminal scrollback buffer using literal case-insensitive substring matching. */
data class TerminalSearchMatch(
    val lineIndex: Int,
    val start: Int,
    val end: Int,
)

/** One quick control key chip shown in the spatial terminal control key deck. */
data class TerminalDeckKey(
    val labelRes: Int,
    val wireKey: String,
)

/**
 * Pure domain helpers for Wave 47 Terminal Panes v2:
 * font zoom math, bounded literal scrollback search, control key deck definitions,
 * `terminal_fit` feature gate, git receipt formatting, and launcher validation.
 */
object SpatialTerminalV2Model {
    const val TERMINAL_FIT_FEATURE = "terminal_fit"

    const val MIN_FONT_ZOOM = 0.75f
    const val MAX_FONT_ZOOM = 1.75f
    const val DEFAULT_FONT_ZOOM = 1.0f
    const val FONT_ZOOM_STEP = 0.125f

    const val MAX_SCROLLBACK_SEARCH_MATCHES = 500
    const val MAX_LAUNCHER_LENGTH = 64
    const val MAX_GIT_MESSAGE_LENGTH = 160
    const val MAX_GIT_OUTPUT_PREVIEW_LENGTH = 400

    /** Compact ordered control key deck using exact `POST .../keys` wire names (`TerminalKeyMapper`). */
    val controlKeyDeck: List<TerminalDeckKey> = listOf(
        TerminalDeckKey(R.string.spacepro_key_enter, "enter"),
        TerminalDeckKey(R.string.spacepro_key_tab, "tab"),
        TerminalDeckKey(R.string.spacepro_key_esc, "esc"),
        TerminalDeckKey(R.string.spacepro_key_ctrl_c, "ctrl+c"),
        TerminalDeckKey(R.string.spacepro_key_ctrl_d, "ctrl+d"),
        TerminalDeckKey(R.string.spacepro_key_ctrl_l, "ctrl+l"),
        TerminalDeckKey(R.string.spacepro_key_ctrl_z, "ctrl+z"),
        TerminalDeckKey(R.string.spacepro_key_up, "up"),
        TerminalDeckKey(R.string.spacepro_key_down, "down"),
        TerminalDeckKey(R.string.spacepro_key_left, "left"),
        TerminalDeckKey(R.string.spacepro_key_right, "right"),
    )

    val defaultLaunchers: List<String> = listOf("claude", "codex")

    fun clampFontZoom(raw: Float): Float =
        if (!raw.isFinite()) DEFAULT_FONT_ZOOM else raw.coerceIn(MIN_FONT_ZOOM, MAX_FONT_ZOOM)

    fun stepFontZoom(current: Float, deltaSteps: Int): Float =
        clampFontZoom(clampFontZoom(current) + deltaSteps * FONT_ZOOM_STEP)

    fun formatFontZoomPercent(zoom: Float): String =
        "${Math.round(clampFontZoom(zoom) * 100f)}%"

    /**
     * Finds literal case-insensitive substring matches across [lines], strictly capped at [maxMatches]
     * to keep highlight and scroll work bounded on full scrollback buffers.
     */
    fun findScrollbackMatches(
        lines: List<String>,
        rawQuery: String,
        maxMatches: Int = MAX_SCROLLBACK_SEARCH_MATCHES,
    ): List<TerminalSearchMatch> {
        val query = rawQuery.trim()
        if (query.isEmpty() || maxMatches <= 0 || lines.isEmpty()) return emptyList()
        val results = ArrayList<TerminalSearchMatch>()
        for (lineIdx in lines.indices) {
            val line = lines[lineIdx]
            var searchFrom = 0
            while (searchFrom <= line.length - query.length) {
                val hit = line.indexOf(query, startIndex = searchFrom, ignoreCase = true)
                if (hit < 0) break
                results.add(TerminalSearchMatch(lineIdx, hit, hit + query.length))
                if (results.size >= maxMatches) return results
                searchFrom = hit + query.length
            }
        }
        return results
    }

    /** Wraps the active match selection safely across `[0, matchCount)`, returning `-1` when empty. */
    fun stepMatchIndex(current: Int, matchCount: Int, delta: Int): Int {
        if (matchCount <= 0) return -1
        val normalized = if (current in 0 until matchCount) current else 0
        val offset = ((normalized + delta) % matchCount + matchCount) % matchCount
        return offset
    }

    /** Validates an agent launcher name before invoking `POST /api/v1/machines/{mid}/panes/agent`. */
    fun isValidLauncher(raw: String): Boolean {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return false
        if (trimmed.codePointCount(0, trimmed.length) > MAX_LAUNCHER_LENGTH) return false
        return trimmed.none { ch -> ch == '\n' || ch == '\r' || ch.isISOControl() || ch.isWhitespace() }
    }

    fun sanitizeDiagnostic(raw: String?, maxChars: Int): String {
        val trimmed = raw?.trim().orEmpty()
        if (trimmed.isEmpty()) return ""
        val redacted = SpatialMachineManagementModel.redactErrorText(trimmed).orEmpty()
        return if (redacted.length > maxChars) redacted.take(maxChars) + "…" else redacted
    }

    /** Exact allowlist of recognized `POST /api/v1/machines/{mid}/panes/git` outcome codes. */
    val knownGitOutcomes: Set<String> = setOf(
        PaneGitResult.OUTCOME_FETCHED,
        PaneGitResult.OUTCOME_UP_TO_DATE,
        PaneGitResult.OUTCOME_PULLED,
        PaneGitResult.OUTCOME_NOTHING_TO_PUSH,
        PaneGitResult.OUTCOME_PUSHED,
    )

    /** Returns a localized-safe allowlisted outcome code, or `""` when omitted or unknown (never synthesizes success). */
    fun normalizeOutcome(@Suppress("UNUSED_PARAMETER") op: PaneGitOp, result: PaneGitResult): String {
        val outcome = result.outcome.trim()
        return if (outcome in knownGitOutcomes) outcome else ""
    }

    /** True only when [raw] matches a valid launcher advertised as `canRunHere == true` in [launchers]. */
    fun isLauncherAllowed(raw: String, launchers: List<persona.core.contracts.api.AgentLauncher>?): Boolean {
        if (!isValidLauncher(raw)) return false
        val name = raw.trim()
        return launchers?.any { it.name == name && it.canRunHere } == true
    }
}
