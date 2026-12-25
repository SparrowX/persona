package persona.feature.chat

import android.app.Application
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import androidx.test.core.app.ApplicationProvider
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertHasClickAction
import androidx.compose.ui.test.assertHasNoClickAction
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.core.content.IntentCompat
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.io.IOException
import kotlinx.coroutines.CompletableDeferred
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Item
import persona.core.contracts.SessionKey
import persona.core.contracts.Visualization
import persona.core.contracts.api.HubCodedFailure
import persona.core.designsystem.LocalViewBlocks
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.ViewBlocks

/** The card of an HTML page a reply shows (#41216): it always keeps its title, loading and when the page can't be read. */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class ReplyPageCardTest {
    @get:Rule val rule = createComposeRule()

    private val page = Item("a1#1", 2, role = "assistant", kind = "visualization",
        visualization = Visualization("latency-by-region.html", title = "Latency by region"))
    private val reply = Item("a1#0", 2, role = "assistant", kind = "text",
        text = "Europe is: its p95 rose from 301 ms to 412 ms since Monday, over the 300 ms target. The other regions are steady.")

    private class Refused(override val code: String?, override val rawBody: String?) : IOException("refused"), HubCodedFailure {
        override val status = 409
    }

    private val away = Refused("runtime_away",
        """{"error":"Orca isn’t running on that computer. Open Orca there to see this page.","code":"runtime_away","reason":"orca_away_page"}""")

    private fun actions(load: (suspend (Item) -> String)?) = ChatRowActions(SessionKey("studio", "s1"), fullText = { it.text.orEmpty() },
        openPath = null, photos = null, pictures = { emptyList() }, openImages = { _, _ -> }, menu = null, retryLineId = null, onRetry = {}, page = load)

    /** Stands for the app's sandbox: says what it was given, and a tap closes it when it fills the screen. */
    private val blocks = ViewBlocks(parse = { _, _ -> null }, draw = {}, page = { title, html, fullScreen, onFullScreen ->
        Text(html, Modifier.height(200.dp))
        if (fullScreen) Text("$title fills the screen", Modifier.clickable { onFullScreen(false) })
    })

    @Composable
    private fun Card(item: Item, dark: Boolean = false, picture: Boolean = false, load: (suspend (Item) -> String)?) {
        PersonaTheme(darkTheme = dark, reduceMotion = true) {
            CompositionLocalProvider(LocalChatRowActions provides actions(load), LocalViewBlocks provides blocks, LocalInPicture provides picture) {
                ReplyPageCard(item)
            }
        }
    }

    private fun spinner() = rule.onNodeWithContentDescription("Loading")

    @Test fun thePageIsReadAndOpensFullScreenFromItsTitle() {
        val read = CompletableDeferred<String>()
        val asked = mutableListOf<String>()
        val load: suspend (Item) -> String = { asked += it.id; read.await() }
        rule.setContent { Card(page, load = load) }
        rule.onNodeWithText("Latency by region").assertHasNoClickAction()
        spinner().assertExists()

        read.complete("<h1>Latency</h1>")
        rule.waitForIdle()
        rule.onNodeWithText("<h1>Latency</h1>").assertExists()
        spinner().assertDoesNotExist()
        rule.onNodeWithText("Latency by region").assertHasClickAction().performClick()
        rule.onNodeWithText("Latency by region fills the screen").performClick()
        rule.onNodeWithText("Latency by region fills the screen").assertDoesNotExist()
        assertEquals(listOf("a1#1"), asked)
    }

    @Test fun aPageThatCannotBeReadKeepsItsTitleAndCanBeTriedAgain() {
        var error: Exception? = away
        rule.setContent { Card(page) { error?.let { e -> throw e }; "<h1>Latency</h1>" } }
        rule.onNodeWithText("Latency by region").assertExists()
        rule.onNodeWithText("Orca isn’t running on that computer. Open Orca there to see this page.").assertExists()

        error = Refused("not_found", """{"error":"Not found","code":"not_found"}""")
        rule.onNodeWithText("Retry").performClick()
        rule.onNodeWithText("This page couldn't be loaded.").assertExists()
        rule.onNodeWithText("Not found").assertDoesNotExist()

        error = null
        rule.onNodeWithText("Retry").performClick()
        rule.onNodeWithText("<h1>Latency</h1>").assertExists()
        rule.onNodeWithText("Retry").assertDoesNotExist()
    }

    /** The rows' actions are made again whenever the conversation changes: no reason to read a page twice. */
    @Test fun otherChangesInTheChatDoNotReadThePageAgain() {
        var reads = 0
        var loads by mutableStateOf<suspend (Item) -> String>({ reads++; "<h1>Latency</h1>" })
        rule.setContent { Card(page, load = loads) }
        rule.onNodeWithText("<h1>Latency</h1>").assertExists()
        loads = { reads++; "<h1>Again</h1>" }
        rule.waitForIdle()
        rule.onNodeWithText("<h1>Latency</h1>").assertExists()
        assertEquals(1, reads)
    }

    /** Scrolled away and back: the card takes the page's room at once, so nothing around it moves while it is read again. */
    @Test fun aPageScrolledBackToKeepsItsRoom() {
        var read = CompletableDeferred("<h1>Latency</h1>")
        var there by mutableStateOf(true)
        rule.setContent {
            val rows = rememberSaveableStateHolder()
            if (there) rows.SaveableStateProvider("a1#1") { Card(page) { read.await() } }
        }
        val height = rule.onNodeWithTag(REPLY_PAGE_TAG).fetchSemanticsNode().size.height
        there = false
        rule.waitForIdle()
        read = CompletableDeferred()
        there = true
        spinner().assertExists()
        assertEquals(height, rule.onNodeWithTag(REPLY_PAGE_TAG).fetchSemanticsNode().size.height)
    }

    /** A long chat full of pages reads the ones on screen (and what the list prepares next to them), not all of them. */
    @Test fun onlyThePagesNearTheScreenAreRead() {
        val asked = mutableSetOf<String>()
        rule.setContent {
            LazyColumn(Modifier.height(800.dp)) {
                items(60) { n -> Card(page.copy(id = "a$n#1")) { asked += it.id; "<h1>$n</h1>" } }
            }
        }
        rule.waitForIdle()
        // Before its page is read a card is its title alone: that many fit, and none further down is asked for.
        assertTrue("$asked", asked.size in 3..20)
    }

    @Test fun aSharedPictureNamesThePageAndRunsNothing() {
        var reads = 0
        rule.setContent { Card(page.copy(visualization = Visualization("/home/example/pages/errors.html")), picture = true) { reads++; "" } }
        rule.onNodeWithText("errors.html").assertExists()
        assertEquals(0, reads)
    }

    /** What an earlier engine wrote is only read: the page is named, with no spinner and no Retry that could not work. */
    @Test fun whereRowsHaveNoActionsThePageIsNamed() {
        rule.setContent { Card(page, load = null) }
        rule.onNodeWithText("Latency by region").assertHasNoClickAction()
        spinner().assertDoesNotExist()
        rule.onNodeWithText("Retry").assertDoesNotExist()
    }

    @Test fun theReaderIsToldOnlyWhatTheyCanActOn() {
        assertEquals("That computer is offline.", pageRemedy(IOException("send", Refused("node_unreachable", """{"error":"That computer is offline."}"""))))
        assertNull(pageRemedy(Refused("internal", """{"error":"Something went wrong"}""")))
        assertNull(pageRemedy(Refused("runtime_away", "not json")))
        assertNull(pageRemedy(IOException("no network")))
    }

    @Test fun searchAndExportsNameThePage() {
        assertEquals(listOf("event" to "Latency by region"), page.searchFields())
        val other = page.copy(id = "b1#1", seq = 5, visualization = Visualization("later.html"))
        val untitled = page.copy(id = "a1#2", visualization = Visualization("errors.html"))
        assertEquals("[Latency by region]\n[errors.html]", pageNames(reply, listOf(reply, page, untitled, other)) { "[$it]" })
        assertEquals("", pageNames(reply.copy(seq = 9), listOf(page)) { "[$it]" })
    }

    /** Copy in the long-press menu and in the bar below a reply, and a forward, name the pages after the words. */
    @Test fun copiesAndForwardsNameThePages() {
        val target = MessageTarget(reply.id, "Europe is slow.", user = false, starItem = reply)
        val menu = MessageMenuState()
        val rows = ChatRowActions(SessionKey("m", "s"), fullText = { "" }, openPath = null, photos = null, pictures = { emptyList() }, openImages = { _, _ -> },
            menu = menu, retryLineId = null, onRetry = {}, items = { listOf(reply, page) })
        var resources: android.content.res.Resources? = null
        rule.setContent {
            resources = androidx.compose.ui.platform.LocalResources.current
            PersonaTheme {
                CompositionLocalProvider(LocalChatRowActions provides rows) {
                    ReplyActionFooter(reply, target, streaming = false, usage = null)
                    MessageMenuSheet(menu, writes = true, onQuote = {}, onEdit = {}, onContext = {}, onForward = null, onNotice = {})
                }
            }
        }
        val clipboard = ApplicationProvider.getApplicationContext<android.content.Context>().getSystemService(android.content.ClipboardManager::class.java)
        val copied = { clipboard.primaryClip?.getItemAt(0)?.text?.toString() }
        rule.onNodeWithTag("reply-action-${reply.id}-copy").performClick()
        rule.runOnIdle { assertEquals("Europe is slow.\n\n[Page: Latency by region]", copied()); clipboard.clearPrimaryClip() }
        rule.runOnIdle { menu.actionRows!!(target).first { it.first == MessageAction.Copy }.second.onClick() }
        rule.runOnIdle { assertEquals("Europe is slow.\n\n[Page: Latency by region]", copied()) }
        assertEquals("**Slow.**\n\n[Page: Latency by region]", withPageNames("**Slow.**\n", reply, listOf(reply, page), resources!!))
        assertEquals("Plain. ", withPageNames("Plain. ", reply, listOf(reply), resources!!))
    }

    /** Only trailing space leaves the words; leading indentation stays, and a reply with no words gives the names alone. */
    @Test fun withPageNamesKeepsLeadingSpacesAndHandlesNoWordsOrPages() {
        val secondPage = page.copy(id = "a1#2", visualization = Visualization("errors.html"))
        val res = ApplicationProvider.getApplicationContext<android.content.Context>().resources
        assertEquals("    val x = 1\n\n[Page: Latency by region]", withPageNames("    val x = 1\n", reply, listOf(reply, page), res))
        assertEquals("  - outer\n    - inner\n\n[Page: Latency by region]\n[Page: errors.html]",
            withPageNames("  - outer\n    - inner  \n", reply, listOf(reply, page, secondPage), res))
        assertEquals("[Page: Latency by region]\n[Page: errors.html]", withPageNames("", reply, listOf(reply, page, secondPage), res))
        assertEquals("[Page: Latency by region]", withPageNames("   \n  ", reply, listOf(reply, page), res))
        assertEquals("  Plain. ", withPageNames("  Plain. ", reply, listOf(reply), res))
        assertEquals("", withPageNames("", reply, listOf(reply), res))
    }

    /** Share Text on the message picture page sends the words with the reply's pages, while the picture keeps only the words. */
    @Test fun shareTextOnThePicturePageNamesThePagesAndLeavesThePictureAlone() {
        val secondPage = page.copy(id = "a1#2", visualization = Visualization("errors.html"))
        val target = MessageTarget(reply.id, "Europe is slow.", user = false, starItem = reply)
        val source = ShareCardSource("Claude", null, "persona › release")
        val menu = MessageMenuState()
        val rows = ChatRowActions(SessionKey("m", "s"), fullText = { "" }, openPath = null, photos = null, pictures = { emptyList() }, openImages = { _, _ -> },
            menu = menu, retryLineId = null, onRetry = {}, items = { listOf(reply, page, secondPage) })
        val app = ApplicationProvider.getApplicationContext<Application>()
        rule.setContent {
            PersonaTheme {
                CompositionLocalProvider(LocalChatRowActions provides rows) {
                    MessageMenuSheet(menu, writes = true, onQuote = {}, onEdit = {}, onContext = {}, onForward = null, onNotice = {}, share = source)
                }
            }
        }
        rule.runOnIdle { menu.actionRows!!(target).first { it.first == MessageAction.Share }.second.onClick() }
        rule.waitUntil(5_000) { rule.onAllNodesWithTag("share-card").fetchSemanticsNodes().isNotEmpty() }
        rule.onNodeWithText("Europe is slow.").assertExists()
        rule.onNodeWithText("Latency by region", substring = true).assertDoesNotExist()
        rule.onNodeWithText("errors.html", substring = true).assertDoesNotExist()

        rule.onNodeWithContentDescription(app.getString(R.string.chat_share_card_share_text)).performClick()
        rule.waitForIdle()
        val chooser = shadowOf(app).nextStartedActivity
        assertNotNull("Share Text must start a share chooser", chooser)
        assertEquals(Intent.ACTION_CHOOSER, chooser.action)
        val send = IntentCompat.getParcelableExtra(chooser, Intent.EXTRA_INTENT, Intent::class.java)
        assertNotNull("Chooser must wrap an ACTION_SEND intent", send)
        assertEquals(Intent.ACTION_SEND, send!!.action)
        assertEquals("text/plain", send.type)
        assertEquals("Europe is slow.\n\n[Page: Latency by region]\n[Page: errors.html]", send.getStringExtra(Intent.EXTRA_TEXT))
    }

    /**
     * PNGs in `build/reply-page-shots/` (or `persona.shots`): the card with its page, loading and refused, light and dark.
     * `persona.page.<light|dark>` names a picture of the page as a browser draws it, since Robolectric has no WebView.
     */
    @Test fun shots() {
        var dark by mutableStateOf(false)
        val pictures = listOf("light", "dark").associateWith { theme ->
            System.getProperty("persona.page.$theme")?.let { BitmapFactory.decodeFile(it) }
        }
        val drawn = ViewBlocks(parse = { _, _ -> null }, draw = {}, page = { _, _, _, _ ->
            pictures.getValue(if (PersonaTheme.palette.dark) "dark" else "light")
                ?.let { Image(it.asImageBitmap(), null, Modifier.fillMaxWidth(), contentScale = ContentScale.FillWidth) }
        })
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true) {
                Column(Modifier.testTag("shot").width(400.dp).background(PersonaTheme.palette.background).padding(Tokens.Space.l),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.l)) {
                    CompositionLocalProvider(LocalViewBlocks provides drawn) {
                        CompositionLocalProvider(LocalChatRowActions provides actions { "" }) {
                            MessageContent(reply, user = false)
                            ReplyPageCard(page)
                        }
                        CompositionLocalProvider(LocalChatRowActions provides actions { CompletableDeferred<String>().await() }) { ReplyPageCard(page) }
                        CompositionLocalProvider(LocalChatRowActions provides actions { throw away }) { ReplyPageCard(page) }
                        CompositionLocalProvider(LocalChatRowActions provides actions { throw IOException("gone") }) { ReplyPageCard(page) }
                    }
                }
            }
        }
        val out = File(System.getProperty("persona.shots") ?: "build/reply-page-shots").also { it.mkdirs() }
        for (d in listOf(false, true)) {
            dark = d
            rule.waitForIdle()
            val file = File(out, "reply-page-${if (d) "dark" else "light"}.png")
            file.outputStream().use { rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap().compress(Bitmap.CompressFormat.PNG, 100, it) }
            assertTrue(file.length() > 0)
        }
    }
}
