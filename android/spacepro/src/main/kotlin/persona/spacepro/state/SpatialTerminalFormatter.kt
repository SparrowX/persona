package persona.spacepro.state

import persona.core.domain.ShareRedact
import persona.core.terminal.ScrollbackGrid
import persona.core.terminal.TermCell
import persona.core.terminal.TermColor
import persona.core.terminal.TermRow
import persona.core.terminal.TermStyle
import persona.core.terminal.TerminalCursor
import persona.core.terminal.TerminalText
import persona.spacepro.ui.SpatialTerminalAnsiTokens

/** Compact style run on one rendered terminal line, coalescing adjacent cells with identical attributes. */
data class TerminalStyleSpan(
    val start: Int,
    val end: Int,
    val style: TermStyle,
    val isCursor: Boolean = false,
)

/** One terminal line preserving readable monospace characters plus coalesced ANSI SGR / cursor spans. */
data class TerminalStyledLine(
    val text: String,
    val spans: List<TerminalStyleSpan> = emptyList(),
)

/**
 * Projects [ScrollbackGrid] (`scrollback` + live `screen`) into immutable, ANSI-styled lines
 * with readable Light & Dark Cloud Crystal palette mapping (Wave 4).
 */
internal object SpatialTerminalFormatter {
    const val DEFAULT_MAX_SCROLLBACK_LINES = 500

    fun projectGrid(
        grid: ScrollbackGrid,
        isLive: Boolean,
        maxScrollbackLines: Int = DEFAULT_MAX_SCROLLBACK_LINES,
        controlState: SpatialTerminalControlState = SpatialTerminalControlState.Unknown,
        controlError: String? = null,
    ): TerminalSnapshot {
        val scrollbackRows = grid.scrollback
        val keptScrollback = if (scrollbackRows.size > maxScrollbackLines) {
            scrollbackRows.subList(scrollbackRows.size - maxScrollbackLines, scrollbackRows.size)
        } else {
            scrollbackRows
        }
        val cursor = grid.cursor
        val shown = TerminalText.shownRows(grid.screen, cursor?.row)
        val visibleScreen = grid.screen.take(shown)

        val totalRows = keptScrollback.size + visibleScreen.size
        val plainLines = ArrayList<String>(totalRows)
        val styledLines = ArrayList<TerminalStyledLine>(totalRows)

        for (row in keptScrollback) {
            val styled = formatRow(row, cursorCol = null)
            plainLines += styled.text
            styledLines += styled
        }
        visibleScreen.forEachIndexed { rowIdx, row ->
            val cursorCol = cursor?.takeIf { it.row == rowIdx }?.col
            val styled = formatRow(row, cursorCol = cursorCol)
            plainLines += styled.text
            styledLines += styled
        }
        val droppedScrollback = (scrollbackRows.size - keptScrollback.size).coerceAtLeast(0)
        return TerminalSnapshot(
            cols = grid.cols,
            rows = grid.rows,
            lines = plainLines,
            isLive = isLive,
            styledLines = styledLines,
            scrollbackCount = keptScrollback.size,
            droppedScrollbackCount = droppedScrollback,
            cursorRow = cursor?.let { keptScrollback.size + it.row },
            cursorCol = cursor?.col,
            controlState = controlState,
            controlError = controlError,
        )
    }

    /**
     * Projects full parsed screen rows (e.g. from `TerminalGrid.rows(screen.text)`) without clamping
     * to the current viewport height or width, preserving all captured lines for scrolling and copying.
     */
    fun projectRows(
        rows: List<TermRow>,
        isLive: Boolean,
        controlState: SpatialTerminalControlState = SpatialTerminalControlState.Unknown,
        controlError: String? = null,
    ): TerminalSnapshot {
        val shown = TerminalText.shownRows(rows)
        val visible = rows.take(shown)
        val plainLines = ArrayList<String>(visible.size)
        val styledLines = ArrayList<TerminalStyledLine>(visible.size)
        var maxCols = 0
        for (row in visible) {
            val styled = formatRow(row, cursorCol = null)
            plainLines += styled.text
            styledLines += styled
            if (styled.text.length > maxCols) maxCols = styled.text.length
        }
        return TerminalSnapshot(
            cols = maxCols.coerceAtLeast(TerminalGeometry.DEFAULT_COLS),
            rows = visible.size.coerceAtLeast(1),
            lines = plainLines,
            isLive = isLive,
            styledLines = styledLines,
            scrollbackCount = 0,
            droppedScrollbackCount = 0,
            cursorRow = null,
            cursorCol = null,
            controlState = controlState,
            controlError = controlError,
        )
    }

    /**
     * Projects a tall Demo [TerminalGrid] (rebuilt from a bounded transcript) into a viewport-sized
     * [TerminalSnapshot] preserving repeated identical scrollback lines, wrapped long prompts, ANSI styles,
     * and exact cursor coordinates (`P2-01(R4)` / `P2-08(R4)`).
     */
    fun projectTallGrid(
        rows: List<TermRow>,
        cursor: TerminalCursor?,
        viewportCols: Int,
        viewportRows: Int,
        isLive: Boolean,
        maxScrollbackLines: Int = DEFAULT_MAX_SCROLLBACK_LINES,
        controlState: SpatialTerminalControlState = SpatialTerminalControlState.Unknown,
        controlError: String? = null,
    ): TerminalSnapshot {
        val shown = TerminalText.shownRows(rows, cursor?.row).coerceAtLeast(1)
        val screenStart = (shown - viewportRows).coerceAtLeast(0)
        val rawScrollback = if (screenStart > 0) rows.subList(0, screenStart) else emptyList()
        val keptScrollback = if (rawScrollback.size > maxScrollbackLines) {
            rawScrollback.subList(rawScrollback.size - maxScrollbackLines, rawScrollback.size)
        } else {
            rawScrollback
        }
        val visibleScreen = rows.subList(screenStart, shown.coerceAtMost(rows.size))
        val totalRows = keptScrollback.size + visibleScreen.size
        val plainLines = ArrayList<String>(totalRows)
        val styledLines = ArrayList<TerminalStyledLine>(totalRows)
        val keptStart = rawScrollback.size - keptScrollback.size
        keptScrollback.forEachIndexed { idx, row ->
            // P2-02(R9): Preserve the visible cursor span even when mid-line editing enters scrollback rows.
            val absRow = keptStart + idx
            val cursorCol = cursor?.takeIf { it.row == absRow }?.col
            val styled = formatRow(row, cursorCol = cursorCol)
            plainLines += styled.text
            styledLines += styled
        }
        visibleScreen.forEachIndexed { rowIdx, row ->
            val absRow = screenStart + rowIdx
            val cursorCol = cursor?.takeIf { it.row == absRow }?.col
            val styled = formatRow(row, cursorCol = cursorCol)
            plainLines += styled.text
            styledLines += styled
        }
        val droppedScrollback = (rawScrollback.size - keptScrollback.size).coerceAtLeast(0)
        return TerminalSnapshot(
            cols = viewportCols.coerceAtLeast(1),
            rows = viewportRows.coerceAtLeast(1),
            lines = plainLines,
            isLive = isLive,
            styledLines = styledLines,
            scrollbackCount = keptScrollback.size,
            droppedScrollbackCount = droppedScrollback,
            cursorRow = cursor?.let { (it.row - screenStart + keptScrollback.size).coerceAtLeast(0) },
            cursorCol = cursor?.col?.coerceIn(0, (viewportCols - 1).coerceAtLeast(0)),
            controlState = controlState,
            controlError = controlError,
        )
    }

    /** Formats a single [TermRow] into readable monospace text + coalesced [TerminalStyleSpan] runs. */
    fun formatRow(row: TermRow, cursorCol: Int? = null): TerminalStyledLine {
        var end = row.size
        while (end > 0 && row[end - 1].isBlank) end--
        if (cursorCol != null && cursorCol >= end) {
            end = cursorCol + 1
        }
        if (end <= 0) return TerminalStyledLine(text = "", spans = emptyList())

        val sb = StringBuilder(end)
        val spans = ArrayList<TerminalStyleSpan>()
        var runStart = -1
        var runStyle: TermStyle? = null
        var runCursor = false

        fun flushRun(currentOffset: Int) {
            val st = runStyle
            if (runStart >= 0 && currentOffset > runStart && (st != null && st != DEFAULT_STYLE || runCursor)) {
                spans += TerminalStyleSpan(
                    start = runStart,
                    end = currentOffset,
                    style = st ?: DEFAULT_STYLE,
                    isCursor = runCursor,
                )
            }
            runStart = -1
            runStyle = null
            runCursor = false
        }

        for (col in 0 until end) {
            val cell = if (col < row.size) row[col] else TermCell.Blank
            // Skip continuation cells emitted after wide CJK glyphs (width == 0)
            if (cell.width == 0) continue
            val isCursor = cursorCol != null && col == cursorCol
            val rawChar = if (cell.style.hidden) " " else cell.text.ifEmpty { " " }
            val shown = TerminalText.readable(rawChar)
            val charStart = sb.length
            sb.append(shown)

            val needsSpan = cell.style != DEFAULT_STYLE || isCursor
            if (!needsSpan) {
                flushRun(charStart)
            } else if (runStart >= 0 && runStyle == cell.style && runCursor == isCursor) {
                // Extend active span seamlessly
            } else {
                flushRun(charStart)
                runStart = charStart
                runStyle = cell.style
                runCursor = isCursor
            }
        }
        flushRun(sb.length)
        return TerminalStyledLine(text = sb.toString(), spans = spans)
    }

    /** Returns credential-redacted plain text ready for the system clipboard. */
    fun copyableText(snapshot: TerminalSnapshot?): String {
        if (snapshot == null) return ""
        val copyLines = snapshot.copyLines
        if (copyLines != null) {
            if (copyLines.isEmpty()) return ""
            return ShareRedact.stripHubCredentialsInText(copyLines.joinToString("\n").trimEnd())
        }
        val rawLines = snapshot.lines
        if (rawLines.isEmpty()) return ""
        val cols = snapshot.cols
        if (cols <= 0 || rawLines.size == 1) {
            return ShareRedact.stripHubCredentialsInText(rawLines.joinToString("\n").trimEnd())
        }
        // P2-01(R26) / P1-01(R28) / P2-01..P2-04(R28) / R29 / P1-1..P1-4,P2-6(R30) / R31:
        // True O(n) single-pass using TerminalGrid's exact grapheme-width parsing (parsed once per row).
        // - Exact wrap check: width == cols, or width == cols - 1 only when the next row begins with a wide glyph
        //   (including VS16/ZWJ emoji clusters).
        // - Unambiguous syntactic value continuation (`=`/`?`/`&` after URL/query marker) runs BEFORE rejecting
        //   `nextFirstToken.contains("://")` so redirect URL query values (`&next=\nhttps://b.test&sig=...`) redact.
        // - `?`/`&` continuation requires a URL-like tail and excludes shell `&&` so ordinary hard breaks stay intact.
        // - Standalone adjacent URL lines (`/path?k=v`, `https://...`) without a trailing `=`/`?`/`&` stay separate.
        val rowWidths = IntArray(rawLines.size)
        val firstCellWidth = IntArray(rawLines.size)
        for (idx in rawLines.indices) {
            val parsed = persona.core.terminal.TerminalGrid.rows(rawLines[idx])
            rowWidths[idx] = parsed.lastOrNull()?.size ?: 0
            firstCellWidth[idx] = parsed.firstOrNull()?.firstOrNull()?.width ?: 0
        }
        fun isExactWrap(idx: Int): Boolean {
            if (idx >= rawLines.lastIndex) return false
            val w = rowWidths[idx]
            return w >= cols || (w == cols - 1 && firstCellWidth[idx + 1] == 2)
        }
        val out = ArrayList<String>(rawLines.size)
        val activeBuf = StringBuilder(rawLines[0])
        var activeTailStart = lastTokenStartIndex(rawLines[0])
        var i = 0
        while (i < rawLines.size) {
            val nextIdx = i + 1
            val nextLine = if (nextIdx < rawLines.size) rawLines[nextIdx] else null
            val shouldJoin = nextLine != null && shouldJoinUrlWrap(
                line = activeBuf,
                tailStart = activeTailStart,
                nextLine = nextLine,
                exactWrap = isExactWrap(i),
            )
            if (shouldJoin && nextLine != null) {
                val baseLen = activeBuf.length
                activeBuf.append(nextLine)
                val nextWs = lastTokenStartIndex(nextLine)
                activeTailStart = if (nextWs > 0) baseLen + nextWs else activeTailStart
                i = nextIdx
                continue
            }
            out.add(ShareRedact.stripHubCredentialsInText(activeBuf.toString()))
            if (nextLine != null) {
                activeBuf.setLength(0)
                activeBuf.append(nextLine)
                activeTailStart = lastTokenStartIndex(nextLine)
            }
            i = nextIdx
        }
        return out.joinToString("\n").trimEnd()
    }

    private fun lastTokenStartIndex(text: String): Int {
        for (idx in text.length - 1 downTo 0) {
            val ch = text[idx]
            if (ch == ' ' || ch == '\t') return idx + 1
        }
        return 0
    }

    private fun tailContainsUrlOrQuery(buf: CharSequence, tailStart: Int): Boolean {
        val len = buf.length
        for (idx in tailStart until len) {
            val ch = buf[idx]
            if (ch == '?' || ch == '&') return true
            if (ch == ':' && idx + 2 < len && buf[idx + 1] == '/' && buf[idx + 2] == '/') return true
        }
        return false
    }

    private fun shouldJoinUrlWrap(
        line: CharSequence,
        tailStart: Int,
        nextLine: String,
        exactWrap: Boolean,
    ): Boolean {
        if (line.isEmpty() || nextLine.isEmpty()) return false
        if (line.last().isWhitespace() || nextLine.first().isWhitespace()) return false
        val hasUrlOrQuery = tailContainsUrlOrQuery(line, tailStart)
        val lastChar = line.last()
        // Unambiguous syntactic value continuation works even when projectRows pads cols to 88
        // and even when the query value itself is a nested URL (`&next=\nhttps://b.test&sig=...`).
        if (hasUrlOrQuery && (lastChar == '=' || lastChar == '?' || lastChar == '&')) {
            return true
        }
        // Never glue a fresh standalone absolute/relative URL token onto a previous line, while still
        // allowing an intermediate wrapped row whose FIRST token finishes the previous URL (`FIRST https://...`).
        val nextFirstToken = nextLine.substringBefore(' ').substringBefore('\t')
        if (nextFirstToken.contains("://")) return false
        if (nextFirstToken.startsWith('/') && (nextFirstToken.contains('?') || nextFirstToken.contains('&'))) return false
        // Syntactic `?`/`&` continuation requires a URL-like tail and excludes shell `&&`.
        val tailLooksPath = tailStart < line.length && line[tailStart] == '/'
        if ((hasUrlOrQuery || tailLooksPath) &&
            (nextLine.startsWith('?') || (nextLine.startsWith('&') && !nextLine.startsWith("&&")))
        ) {
            return true
        }
        return exactWrap && hasUrlOrQuery
    }

    /**
     * Maps a [TermColor] to an ARGB 32-bit `Long` calibrated for crisp legibility on both
     * Light and Dark Cloud Crystal terminal surfaces. Returns `null` for [TermColor.Standard].
     */
    fun resolveColorArgb(color: TermColor, isDark: Boolean): Long? = when (color) {
        TermColor.Standard -> null
        is TermColor.Indexed -> resolveIndexedColor(color.index, isDark)
        is TermColor.Rgb -> {
            val r = color.red.coerceIn(0, 255)
            val g = color.green.coerceIn(0, 255)
            val b = color.blue.coerceIn(0, 255)
            0xFF000000L or (r.toLong() shl 16) or (g.toLong() shl 8) or b.toLong()
        }
    }

    private fun resolveIndexedColor(index: Int, isDark: Boolean): Long {
        val i = index.coerceIn(0, 255)
        if (i < 16) return SpatialTerminalAnsiTokens.forTheme(isDark)[i]
        if (i < 232) {
            val c = i - 16
            val r = CUBE_LEVELS[c / 36]
            val g = CUBE_LEVELS[(c / 6) % 6]
            val b = CUBE_LEVELS[c % 6]
            return 0xFF000000L or (r.toLong() shl 16) or (g.toLong() shl 8) or b.toLong()
        }
        val gray = 8 + (i - 232) * 10
        return 0xFF000000L or (gray.toLong() shl 16) or (gray.toLong() shl 8) or gray.toLong()
    }

    private val DEFAULT_STYLE = TermStyle()

    private val CUBE_LEVELS = intArrayOf(0, 95, 135, 175, 215, 255)
}
