package persona.core.designsystem

import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.BlendMode
import androidx.compose.ui.graphics.CompositingStrategy
import androidx.compose.ui.graphics.drawscope.DrawScope
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.layout.layout
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.TextUnit
import kotlin.math.roundToInt

// The bots at the top of the Agents list (docs/android/android-design.md 2.4): people-like rows among the sessions, told
// apart by a letter on a color of their own, their words on the sessions' columns.

/** What a mark at a corner of the letter reaches past the circle, and the ring cut out of the circle around it. */
private val CornerOut = Tokens.Space.Standard.xxs
private val CornerRim = Tokens.Size.lineMedium
/** The agent's mark reaches further out, clear of a wide letter. */
private val MarkOut = Tokens.Size.bar

/** A line's height by its text's size, about what the sessions' Latin titles and messages take. */
private const val LineShare = 1.3f

/**
 * A line of a bot's row in [size] text: as high in every script and while it is empty, its content in the middle. Text
 * otherwise takes its font's own height, more for Chinese and Japanese, so the rows below would move as a bot goes from a
 * state's word to a message in another language.
 */
private fun Modifier.evenLine(size: TextUnit): Modifier = layout { measurable, constraints ->
    val line = measurable.measure(constraints.copy(minHeight = 0, maxHeight = Constraints.Infinity))
    val height = (size.toPx() * LineShare).roundToInt()
    layout(line.width, height) { line.place(0, (height - line.height) / 2) }
}

/**
 * One of the user's bots: its letter on the color its [id] gives it on every client ([managerHue]), its [name], and one
 * line of what matters now: [statusText], its state in the state's color, or [preview], words of its own. At the end how
 * many of its items need the user ([waiting]), else [time]. The line keeps its place while there is nothing to say, so
 * the rows below never move as a bot's state changes. The state sits on the letter's corner while the bot needs the user
 * or works (working turns in Brief and Board, as their sessions' marks do), one that is out of reach is faded, and Board
 * colors the strip's edge. The [agentMark] is a badge on the letter in Glass and stands before it in the other two, as
 * the sessions' rows have theirs. TalkBack reads [spoken] as one.
 */
@OptIn(ExperimentalFoundationApi::class)
@Composable
fun AgentBotRow(
    id: String,
    name: String,
    status: Status,
    spoken: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    agentMark: AgentMarkSpec? = null,
    statusText: String? = null,
    preview: String? = null,
    waiting: Int = 0,
    time: String? = null,
    position: GroupPosition = GroupPosition.Single,
    selected: Boolean = false,
) {
    val palette = PersonaTheme.palette
    val tone = palette.status(status)
    val reach = if (PersonaTheme.style == AppStyle.Glass) Tokens.Space.s else Tokens.Space.flush
    val click = Modifier.selectedRow(selected, reach = reach).combinedClickable(role = Role.Button, onClick = onClick)
        .clearAndSetSemantics { contentDescription = spoken }
    val words: @Composable (Modifier) -> Unit = { place -> BotWords(name, status, statusText, preview, waiting, time, place) }
    when (PersonaTheme.style) {
        AppStyle.Board -> Row(modifier.fillMaxWidth().boardStrip(tone.dot, position.last).then(click), verticalAlignment = Alignment.CenterVertically) {
            agentMark?.let { Spacer(Modifier.width(Tokens.Space.s)); JAgentMark(it) }
            Box(Modifier.width(Holder), contentAlignment = Alignment.CenterEnd) { BotFace(id, name, status, Tokens.Size.iconS, Tokens.Size.dotS) }
            words(Modifier.weight(1f).padding(horizontal = Tokens.Space.m - Tokens.Space.xxs, vertical = Tokens.Space.s - Tokens.Space.xxs))
        }
        AppStyle.Brief -> Row(modifier.fillMaxWidth().then(click).ruleAbove(position, Tokens.Size.markS + Tokens.Space.xs + markSize + Tokens.Space.s - Tokens.Space.xxs)
            .padding(vertical = Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
            agentMark?.let { JAgentMark(it); Spacer(Modifier.width(Tokens.Space.xs)) }
            Box(Modifier.width(markSize), contentAlignment = Alignment.Center) { BotFace(id, name, status, HomeTokens.assistantAvatarSmall, Tokens.Size.dotL) }
            words(Modifier.weight(1f).padding(start = Tokens.Space.s - Tokens.Space.xxs))
        }
        // The letter is wider than a session's mark and its gap narrower: the words start where the sessions' do.
        AppStyle.Glass -> Row(modifier.fillMaxWidth().then(click).ruleAbove(position, markSize + Tokens.Space.m)
            .padding(vertical = Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
            Box(Modifier.width(markSize + Tokens.Space.m)) { BotFace(id, name, status, HomeTokens.assistantAvatarSmall, Tokens.Size.dotL, agentMark) }
            words(Modifier.weight(1f))
        }
    }
}

/** The name with the count or the time at its end, and the line under it. */
@Composable
private fun BotWords(name: String, status: Status, statusText: String?, preview: String?, waiting: Int, time: String?, modifier: Modifier) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    Column(modifier) {
        Row(Modifier.evenLine(type.label.fontSize), verticalAlignment = Alignment.CenterVertically) {
            Text(name, Modifier.weight(1f), style = type.label.copy(fontWeight = if (waiting > 0 || status == Status.NeedsYou) FontWeight.SemiBold else FontWeight.Medium),
                color = palette.ink, maxLines = 1, overflow = TextOverflow.Ellipsis)
            if (waiting > 0) { Spacer(Modifier.width(Tokens.Space.s)); JToneCount(waiting, Status.NeedsYou) }
            else if (!time.isNullOrEmpty()) { Spacer(Modifier.width(Tokens.Space.s)); Text(time, style = type.micro, color = palette.ink3, maxLines = 1) }
        }
        // In the sessions' words: their state in its color, what they say quiet (Brief writes Working in ink).
        Text((statusText ?: preview).orEmpty(), Modifier.evenLine(type.caption.fontSize), maxLines = 1, overflow = TextOverflow.Ellipsis,
            style = type.caption.copy(fontWeight = if (statusText != null) FontWeight.Medium else FontWeight.Normal),
            color = if (statusText == null) palette.ink2 else if (PersonaTheme.style == AppStyle.Brief && status == Status.Working) palette.ink
                else palette.status(status).text)
    }
}

/** A bot's letter ([LetterDisc]) with its state's [dot] at the top corner and the [mark] of its agent at the bottom one. */
@Composable
private fun BotFace(id: String, name: String, status: Status, size: Dp, dot: Dp, mark: AgentMarkSpec? = null) {
    val ink = PersonaTheme.palette.ink
    val rtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    val active = status == Status.NeedsYou || status == Status.Working
    val dotHole = dot + CornerRim * 2
    val markHole = Tokens.Size.markXS + CornerRim * 2
    val fade = if (status == Status.Offline) HomeTokens.assistantOfflineAlpha else 1f
    // A hole of a corner mark's size and place, so what lies behind shows around it (the page, a selected row, a strip).
    fun DrawScope.hole(width: Dp, out: Dp, top: Boolean) {
        val radius = width.toPx() / 2
        val reach = out.toPx() - radius
        drawCircle(ink, radius, Offset(if (rtl) -reach else this.size.width + reach, if (top) -reach else this.size.height + reach), blendMode = BlendMode.Clear)
    }
    Box(Modifier.size(size)) {
        LetterDisc(name, managerHue(id, isDefault = false), size, Modifier.graphicsLayer { compositingStrategy = CompositingStrategy.Offscreen; alpha = fade }
            .drawWithContent {
                drawContent()
                if (active) hole(dotHole, CornerOut, top = true)
                if (mark != null) hole(markHole, MarkOut, top = false)
            })
        if (active) Box(Modifier.align(Alignment.TopEnd).offset(CornerOut, -CornerOut).size(dotHole), contentAlignment = Alignment.Center) {
            JStatusDot(status, size = dot, spinning = status == Status.Working && PersonaTheme.style != AppStyle.Glass)
        }
        if (mark != null) Box(Modifier.align(Alignment.BottomEnd).offset(MarkOut, MarkOut).size(markHole), contentAlignment = Alignment.Center) {
            JAgentMarkGlyph(mark, Tokens.Size.markXS)
        }
    }
}

/** The hairline between two rows, from where their words start ([AgentRow]'s). */
@Composable
private fun Modifier.ruleAbove(position: GroupPosition, start: Dp): Modifier {
    val line = PersonaTheme.palette.line
    return drawBehind { if (!position.first) drawLine(line, Offset(start.toPx(), 0f), Offset(size.width, 0f), Tokens.Size.line.toPx()) }
}
