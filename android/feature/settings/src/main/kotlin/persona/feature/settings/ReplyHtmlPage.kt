package persona.feature.settings

import android.content.Context
import android.view.View
import android.webkit.WebView
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.node.Ref
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.webkit.WebViewCompat
import kotlinx.coroutines.delay
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rowPadding

/** How often a page that waits for one of the [AssistantHtmlSandbox.MostRunning] places asks again. */
private const val PlaceRetryMillis = 1_000L

/** The height of a page that has not said how tall it is. */
private const val FirstHeightDp = 160

/**
 * An HTML page a reply shows (`ViewBlocks.page`; docs/android/android.md "Pages in a reply (#41216)"), in the sandbox of an
 * assistant's HTML card ([AssistantHtmlSandbox]) while it is on screen. Nothing in it answers: of all it may ask for,
 * only the height it reports is taken. A page taller than a card may be is cut there, and says that there is more.
 */
@Composable
internal fun ReplyHtmlPage(title: String, html: String, fullScreen: Boolean, onFullScreen: (Boolean) -> Unit) {
    if (!AssistantHtmlSandbox.runnable()) {
        PageNote(stringResource(R.string.settings_page_cannot_run))
        return
    }
    val onExpand = { onFullScreen(true) }
    // Kept with the row, so a page scrolled back to has its height before it has drawn again.
    var height by rememberSaveable(html) { mutableIntStateOf(FirstHeightDp) }
    // The page keeps its room whether it runs or not: the words around it stay where they are.
    Box(Modifier.fillMaxWidth().height(height.dp)) { RunningPage(html, paused = fullScreen) { height = it } }
    if (height >= AssistantHtmlSandbox.MaxHeightDp) {
        JButton(stringResource(R.string.settings_page_whole), onExpand, Modifier.padding(horizontal = Tokens.Space.s),
            kind = JButtonKind.Quiet, size = JButtonSize.Small, icon = PersonaIcons.expandMessage)
    }
    if (fullScreen) HtmlFullScreenModal(title, { onFullScreen(false) }) { RunningPage(html, fills = true) }
}

/** The page in its own WebView over all the room it is given; [onHeight] is told how tall what it draws is. */
@Composable
private fun RunningPage(html: String, fills: Boolean = false, paused: Boolean = false, onHeight: (Int) -> Unit = {}) {
    val palette = PersonaTheme.palette
    val shapes = PersonaTheme.shapes
    val surface = if (fills) palette.background else palette.surface.compositeOver(palette.background)
    // Its script may have drawn with the old colors: the page starts again when the theme changes.
    val theme = remember(palette, shapes, surface) { HtmlThemeTokens.from(palette, shapes).on(surface) }
    var run by remember(html) { mutableIntStateOf(0) }
    var stopped by remember(html, run) { mutableStateOf(false) }
    val runs = rememberRunningPlace(wanted = !stopped && !paused)
    RowView(
        PageRun(html, run, theme).takeIf { runs == true },
        make = { context, page ->
            WebView(context).also { view ->
                view.setBackgroundColor(surface.toArgb()) // not white until the page has drawn
                AssistantHtmlSandbox.configure(view, blocked = {}, gone = { stopped = true })
                val policy = HtmlBridgePolicy()
                WebViewCompat.addWebMessageListener(view, AssistantHtmlSandbox.BridgeObject, setOf("*")) { _, message, _, isMainFrame, _ ->
                    policy.readResize(message.data, isMainFrame, instance = 0, current = 0)?.let(onHeight)
                }
                AssistantHtmlSandbox.load(view, page.html, bridge = true, theme = page.theme)
            }
        },
        release = { view ->
            val _ = runCatching { WebViewCompat.removeWebMessageListener(view, AssistantHtmlSandbox.BridgeObject) }
            view.stopLoading()
            view.loadUrl("about:blank")
            view.destroy()
        },
        modifier = Modifier.fillMaxSize(),
    )
    when {
        stopped -> PageNote(stringResource(R.string.settings_card_html_stopped)) { run++ }
        runs == false -> PageNote(stringResource(R.string.settings_card_html_too_many))
    }
}

/** One run of a page, in a view of its own. */
private data class PageRun(val html: String, val run: Int, val theme: HtmlThemeTokens)

/**
 * The Android view [make] makes for [of] in a row of a lazy list; none while [of] is null.
 *
 * A view that is to go gives up the focus first, which a tap in it gave it, and goes a step later. Android looks for the next
 * view to focus the moment one that has it is taken out: the list measures itself for that search while the row is still
 * losing the view, and the next frame fails on the view that is gone (Compose 1.12, "LayoutNode should be attached to an
 * owner"). Where it does not fail, the composer gets the focus and the keyboard opens.
 */
@Composable
internal fun <T : Any, V : View> RowView(of: T?, make: (Context, T) -> V, release: (V) -> Unit, modifier: Modifier = Modifier) {
    var shown by remember { mutableStateOf(of) }
    val held = remember { Ref<V>() }
    LaunchedEffect(of) {
        if (shown != of) {
            held.value?.isFocusable = false
            shown = of
        }
    }
    shown?.let { now ->
        key(now) {
            AndroidView(
                factory = { context -> make(context, now).also { held.value = it } },
                modifier = modifier,
                onRelease = { view ->
                    if (held.value === view) held.value = null
                    release(view)
                },
            )
        }
    }
}

/**
 * Whether a page has one of the [AssistantHtmlSandbox.MostRunning] places: it takes one as soon as one is free and gives it
 * back when it is no longer [wanted]. Null before it has asked, so nothing is said of waiting that was not.
 */
@Composable
internal fun rememberRunningPlace(wanted: Boolean): Boolean? {
    var held by remember { mutableStateOf<Boolean?>(null) }
    LaunchedEffect(wanted) {
        while (wanted && held != true) {
            val got = AssistantHtmlSandbox.claim()
            held = got
            if (!got) delay(PlaceRetryMillis)
        }
    }
    DisposableEffect(wanted) {
        onDispose {
            if (held == true) AssistantHtmlSandbox.release()
            held = null
        }
    }
    return held.takeIf { wanted }
}

@Composable
private fun PageNote(text: String, onRetry: (() -> Unit)? = null) {
    Column(
        Modifier.fillMaxWidth().padding(horizontal = rowPadding, vertical = Tokens.Space.m),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Text(text, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
        if (onRetry != null) {
            JButton(stringResource(R.string.settings_card_html_retry), onRetry, kind = JButtonKind.Quiet, size = JButtonSize.Small, icon = PersonaIcons.retry)
        }
    }
}
