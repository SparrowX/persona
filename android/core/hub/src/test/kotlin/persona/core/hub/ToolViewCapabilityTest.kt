package persona.core.hub

import kotlinx.coroutines.test.runTest
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.SessionKey
import persona.core.contracts.VisualizationsFeature
import persona.core.contracts.api.ItemsQuery

class ToolViewCapabilityTest {
    private val key = SessionKey("demo", "session")
    private val capabilities = mutableListOf<String?>()

    private fun transport(drawsPages: Boolean) = HubChatTransport(send = { path, _, _, headers ->
        capabilities += headers["X-Persona-Features"]
        val item = """{"id":"result","kind":"tool_result","tool_views":[{"title":"Backup route"}]}"""
        val json = if (path.endsWith("/full")) item else """{"items":[$item]}"""
        Response.Builder().request(Request.Builder().url("https://example.com$path").build())
            .protocol(Protocol.HTTP_1_1).code(200).message("OK")
            .body(json.toResponseBody("application/json".toMediaType())).build()
    }, drawsPages = drawsPages)

    @Test fun transcriptRequestsAdvertiseToolViews() = runTest {
        val transport = transport(drawsPages = false)
        assertEquals("Backup route", transport.items(key, ItemsQuery()).items.single().toolViews.single().title)
        assertEquals("Backup route", transport.fullItem(key, "result").toolViews.single().title)
        assertEquals(listOf("tool_views", "tool_views"), capabilities)
    }

    /**
     * What is read is kept, so a read says itself that the app draws a reply's pages (#41216): to one that comes before the
     * socket's hello the hub would name them in the reply's words.
     */
    @Test fun transcriptRequestsSayThatTheAppDrawsPages() = runTest {
        val transport = transport(drawsPages = true)
        transport.items(key, ItemsQuery())
        transport.fullItem(key, "result")
        transport.branch(key, "edited")
        assertEquals(List(3) { "tool_views,visualizations" }, capabilities)
    }

    /** The app that draws them says so in its hello; one built on the same connection that does not is told in words. */
    @Test fun onlyAnAppThatDeclaresPagesSaysThatItDrawsThem() {
        fun declared(vararg features: String) = OkHttpHubConnection(
            HubConnectionConfig("test-hub", null, "token", emptyList(), "test", clientFeatures = features.toSet()),
            HubNetwork("offline", available = false),
        ).use { HubChatTransport(it).itemFeatures["X-Persona-Features"] }
        assertEquals("tool_views,visualizations", declared("managers", VisualizationsFeature))
        assertEquals("tool_views", declared("managers"))
    }

    @Test fun aReplysPageIsReadByItsItem() = runTest {
        val paths = mutableListOf<String>()
        val transport = HubChatTransport(send = { path, _, _, _ ->
            paths += path
            Response.Builder().request(Request.Builder().url("https://example.com$path").build())
                .protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body("<h1>Latency</h1>".toResponseBody("text/html; charset=utf-8".toMediaType())).build()
        })
        assertEquals("<h1>Latency</h1>", transport.visualization(key, "a1#1"))
        assertEquals(listOf("/api/v1/sessions/demo/session/items/a1%231/visualization"), paths)
    }
}
