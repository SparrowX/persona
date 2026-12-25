package persona.feature.chat

import android.content.res.Resources
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import kotlinx.coroutines.CancellationException
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.hubCodedFailure
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JCard
import persona.core.designsystem.JIcon
import persona.core.designsystem.JSpinner
import persona.core.designsystem.LocalViewBlocks
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rowPadding

internal const val REPLY_PAGE_TAG = "reply-page"

/** How far the read of a reply's page is. */
private sealed interface PageRead {
    data object Loading : PageRead
    data class Ready(val html: String) : PageRead
    /** [remedy]: what the reader can do about it, in the hub's words; null when there is nothing to say but that it failed. */
    data class Failed(val remedy: String?) : PageRead
}

/**
 * An HTML page a reply shows (a `visualization` item, #41216; web `VisualizationCard`): its title, and the page itself as
 * tall as what it draws, read when the card comes on screen. A tap on the title shows it full screen. While it is read the
 * card is its title alone, and when it can't be read it says so below it: a reply never ends in nothing.
 */
@Composable
internal fun ReplyPageCard(item: Item) {
    val load = LocalChatRowActions.current?.page
    val draw = LocalViewBlocks.current?.page
    val name = item.visualization?.name.orEmpty().ifEmpty { stringResource(R.string.chat_page_untitled) }
    // Nothing runs in a shared picture, nor where rows have no actions (what an earlier engine wrote): the title says it.
    if (load == null || draw == null || LocalInPicture.current) {
        return JCard(Modifier.testTag(REPLY_PAGE_TAG), padding = Dp(0f)) { PageTitle(name) }
    }

    // The rows' actions change with the conversation, which is no reason to read the page again.
    val currentLoad by rememberUpdatedState(load)
    var attempt by remember(item.id) { mutableIntStateOf(0) }
    val retry: () -> Unit = { attempt++ }
    val read by produceState<PageRead>(PageRead.Loading, item.id, attempt) {
        value = PageRead.Loading
        value = try {
            PageRead.Ready(currentLoad(item))
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            PageRead.Failed(pageRemedy(error))
        }
    }
    var fullScreen by rememberSaveable(item.id) { mutableStateOf(false) }
    // Kept with the row: a page scrolled back to takes its room at once, before it is read and drawn again.
    var room by rememberSaveable(item.id) { mutableIntStateOf(0) }
    JCard(Modifier.testTag(REPLY_PAGE_TAG), padding = Dp(0f)) {
        val shown = read
        PageTitle(name, loading = shown == PageRead.Loading, onExpand = if (shown is PageRead.Ready) ({ fullScreen = true }) else null)
        when (shown) {
            PageRead.Loading -> Spacer(Modifier.height(with(LocalDensity.current) { room.toDp() }))
            is PageRead.Ready -> Column(Modifier.fillMaxWidth().onSizeChanged { room = it.height }) {
                draw(name, shown.html, fullScreen) { fullScreen = it }
            }
            is PageRead.Failed -> Column(
                Modifier.padding(start = rowPadding, end = rowPadding, bottom = Tokens.Space.m),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text(shown.remedy ?: stringResource(R.string.chat_page_failed), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
                JButton(stringResource(R.string.chat_page_retry), onClick = retry, kind = JButtonKind.Secondary,
                    size = JButtonSize.Small, icon = PersonaIcons.retry)
            }
        }
    }
}

@Composable
private fun PageTitle(name: String, loading: Boolean = false, onExpand: (() -> Unit)? = null) {
    val palette = PersonaTheme.palette
    val expand = stringResource(R.string.chat_page_full_screen)
    Row(
        Modifier.fillMaxWidth()
            .then(if (onExpand != null) Modifier.clickable(onClickLabel = expand, role = Role.Button, onClick = onExpand) else Modifier)
            .heightIn(min = Tokens.MinTouch.android)
            .padding(horizontal = rowPadding),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        JIcon(PersonaIcons.pluginChart, null, size = Tokens.Space.l, tint = palette.ink3)
        Text(name, Modifier.weight(1f), style = PersonaTheme.type.caption, color = palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
        if (loading) JSpinner(Modifier.size(Tokens.Space.l))
        if (onExpand != null) JIcon(PersonaIcons.expandMessage, null, size = Tokens.Space.l, tint = palette.ink3)
    }
}

/**
 * What the reader can do about a page that can't be read, in the hub's words: Orca, which alone has an Orca chat's pages, is
 * not running there, or the computer can't be reached.
 */
internal fun pageRemedy(error: Throwable): String? {
    val failure = hubCodedFailure(error) ?: return null
    val body = failure.rawBody?.let { runCatching { JsonCodec.parseToJsonElement(it) as? JsonObject }.getOrNull() } ?: return null
    fun words(field: String) = (body[field] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.takeIf { it.isNotBlank() }
    return words("error").takeIf { words("reason") == "orca_away_page" || failure.code == "node_unreachable" }
}

/** [words] of [reply] as they leave the chat (a copy, a share as text, a forward, an export): the pages it shows are named after them. */
internal fun withPageNames(words: String, reply: Item?, items: List<Item>, resources: Resources): String {
    val pages = reply?.let { pageNames(it, items) { name -> resources.getString(R.string.chat_export_page, name) } }.orEmpty()
    if (pages.isEmpty()) return words
    val body = words.trimEnd()
    return if (body.isEmpty()) pages else "$body\n\n$pages"
}

/** The pages [reply] shows, each named on a line of its own, for a copy or an export of its words. */
internal fun pageNames(reply: Item, items: List<Item>, format: (String) -> String): String =
    items.filter { it.kind == "visualization" && it.role == reply.role && it.seq == reply.seq }
        .mapNotNull { it.visualization?.name?.takeIf(String::isNotEmpty) }.joinToString("\n") { format(it) }
