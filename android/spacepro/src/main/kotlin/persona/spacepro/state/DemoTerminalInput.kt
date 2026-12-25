package persona.spacepro.state

/**
 * Typing into a Demo Mode terminal. Text joins the command on the current `$ ` prompt line, the way a shell echoes it;
 * Enter submits the line and starts a new prompt. Keys follow the `POST …/keys` order: the text first, then the keys.
 */
object DemoTerminalInput {
    const val PROMPT = "$ "
    const val QUEUED = "[demo] command queued on workstation"

    /** The bytes to draw, the command line typed so far, and the authoritative cursor offset within [line]. */
    data class Result(val bytes: String, val line: String, val cursorCol: Int = line.length)

    fun apply(line: String, keys: List<String>, text: String, cursorCol: Int = line.length): Result {
        val out = StringBuilder()
        var current = line
        var cursor = cursorCol.coerceIn(0, current.length)
        // P2-01(R7): Keep cursor aligned to Unicode code-point boundaries (never split surrogate pairs).
        if (cursor in 1 until current.length &&
            Character.isLowSurrogate(current[cursor]) &&
            Character.isHighSurrogate(current[cursor - 1])
        ) {
            cursor -= 1
        }
        var mutatedMidLine = false

        fun insertText(piece: String) {
            if (piece.isEmpty()) return
            if (cursor == current.length) {
                current += piece
                cursor = current.length
                if (!mutatedMidLine) out.append(piece)
            } else {
                current = current.substring(0, cursor) + piece + current.substring(cursor)
                cursor += piece.length
                mutatedMidLine = true
            }
        }

        fun submit() {
            if (mutatedMidLine) {
                out.clear()
                out.append("\r\u001b[2K$PROMPT$current")
                mutatedMidLine = false
            }
            out.append(if (current.isBlank()) "\r\n$PROMPT" else "\r\n$QUEUED\r\n$PROMPT")
            current = ""
            cursor = 0
        }

        // Text typed: insert at cursor; a newline inside it submits like Enter.
        text.replace("\r\n", "\n").replace('\r', '\n').split('\n').forEachIndexed { index, part ->
            if (index > 0) submit()
            insertText(part)
        }
        for (key in keys) {
            when (key) {
                "enter" -> submit()
                "backspace" -> if (cursor > 0) {
                    val cp = Character.codePointBefore(current, cursor)
                    val step = Character.charCount(cp)
                    if (cursor == current.length && !mutatedMidLine) {
                        current = current.substring(0, cursor - step)
                        cursor = current.length
                        out.append("\b \b")
                    } else {
                        current = current.substring(0, cursor - step) + current.substring(cursor)
                        cursor -= step
                        mutatedMidLine = true
                    }
                }
                "tab" -> insertText("  ")
                "esc" -> if (!mutatedMidLine) out.append("^[")
                "ctrl+c" -> {
                    out.append("^C\r\n$PROMPT")
                    current = ""
                    cursor = 0
                    mutatedMidLine = false
                }
                "ctrl+d" -> {
                    out.append("^D\r\n[demo] EOF\r\n$PROMPT")
                    current = ""
                    cursor = 0
                    mutatedMidLine = false
                }
                "ctrl+l" -> {
                    out.clear()
                    out.append("\u001b[2J\u001b[H$PROMPT$current")
                    mutatedMidLine = false
                }
                "ctrl+z" -> {
                    out.append("^Z\r\n[demo] suspended\r\n$PROMPT")
                    current = ""
                    cursor = 0
                    mutatedMidLine = false
                }
                "up" -> if (!mutatedMidLine) out.append("\u001b[A")
                "down" -> if (!mutatedMidLine) out.append("\u001b[B")
                "right" -> if (cursor < current.length) {
                    val cp = Character.codePointAt(current, cursor)
                    cursor += Character.charCount(cp)
                    if (!mutatedMidLine) out.append("\u001b[C")
                }
                "left" -> if (cursor > 0) {
                    val cp = Character.codePointBefore(current, cursor)
                    cursor -= Character.charCount(cp)
                    if (!mutatedMidLine) out.append("\u001b[D")
                }
                else -> Unit
            }
        }
        if (mutatedMidLine) {
            out.clear()
            out.append("\r\u001b[2K$PROMPT$current")
        }
        return Result(out.toString(), current, cursor)
    }
}
