package persona.core.hub

import persona.core.contracts.Endpoint
import persona.core.contracts.Hello
import persona.core.contracts.JsonCodec
import java.io.File
import java.io.IOException
import java.net.InetAddress
import java.util.Collections
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestCoroutineScheduler
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.*
import okhttp3.*
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okio.ByteString
import org.junit.Assert.*
import org.junit.Test

/**
 * The Android side of I8_ResumedNeedsCursor (#40625): an absent or empty hello event_stream never resumes, clears
 * any cursor and asks for a full refetch, matching Rust, Apple and Web and spec/fixtures/sync-driver/event_cursor.json.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class EventCursorResumeTest {
    @Test fun emptyAndMismatchedStreamMatrixNeverResumes() {
        Fixture().use { fixture ->
            val base = "https://hub.example:8443/".toHttpUrl()
            val resumeFromCases: List<Pair<String, Long>?> = listOf(null, "" to 7L, "a" to 7L)
            val helloStreams: List<String?> = listOf(null, "", " ", "a", "b")
            val resumedFlags = listOf(false, true)
            for (resumeFrom in resumeFromCases) {
                for (stream in helloStreams) {
                    for (resumed in resumedFlags) {
                        val label = "resumeFrom=$resumeFrom stream=${stream?.let { "\"$it\"" }} resumed=$resumed"
                        val decision = EventStreamRule.resumes(resumed, stream, resumeFrom)
                        val expectedDecision = resumed && resumeFrom?.first == "a" && stream == "a"
                        assertEquals("$label resumed", expectedDecision, decision)
                        if (decision) {
                            // I8_ResumedNeedsCursor: a resumed decision always keeps a non-empty cursor.
                            assertNotNull("$label cursor", resumeFrom)
                            assertTrue("$label stream", resumeFrom!!.first.isNotEmpty())
                            assertEquals("$label kept", resumeFrom, EventStreamRule.afterHello(resumeFrom, stream, 12L, true))
                        }
                        val fresh = EventStreamRule.freshStream(decision, stream)
                        val expectedFresh = if (decision) null else stream?.takeIf { it.isNotEmpty() }
                        assertEquals("$label freshStream", expectedFresh, fresh)
                        val after = EventStreamRule.afterHello(resumeFrom, stream, 12L, decision)
                        val expectedAfter: Pair<String, Long>? = when {
                            stream == null || stream.isEmpty() -> null
                            stream != resumeFrom?.first -> stream to 12L
                            decision -> resumeFrom
                            else -> stream to maxOf(resumeFrom.second, 12L)
                        }
                        assertEquals("$label afterHello", expectedAfter, after)
                        val point = EventStreamRule.resumePoint(after?.first, after?.second ?: 0L)
                        assertEquals("$label resumePoint", expectedAfter?.takeIf { it.first.isNotEmpty() }, point)
                        val url = fixture.connection.socketUrl(base, resumeFrom)
                        if (resumeFrom == null || resumeFrom.first.isEmpty()) {
                            assertNull("$label socketUrl stream", url.queryParameter("event_stream"))
                            assertNull("$label socketUrl seq", url.queryParameter("event_seq"))
                        } else {
                            assertEquals("$label socketUrl stream", resumeFrom.first, url.queryParameter("event_stream"))
                            assertEquals("$label socketUrl seq", resumeFrom.second.toString(), url.queryParameter("event_seq"))
                        }
                    }
                }
            }
        }
    }

    @Test fun whitespaceOnlyStreamIsNonEmptyAndNeverTrimmed() {
        Fixture().use { fixture ->
            val base = "https://hub.example:8443/".toHttpUrl()
            assertEquals(" ", EventStreamRule.streamOf(" "))
            assertEquals("a ", EventStreamRule.streamOf("a "))
            assertNull(EventStreamRule.streamOf(""))
            assertTrue(EventStreamRule.resumes(true, " ", " " to 7L))
            assertFalse(EventStreamRule.resumes(true, " ", "a" to 7L))
            assertFalse(EventStreamRule.resumes(true, " a ", "a" to 7L))
            assertFalse(EventStreamRule.resumes(true, "a ", "a" to 7L))
            assertEquals(" " to 7L, EventStreamRule.resumePoint(" ", 7L))
            assertEquals(" ", EventStreamRule.freshStream(false, " "))
            val url = fixture.connection.socketUrl(base, " " to 7L)
            assertEquals(" ", url.queryParameter("event_stream"))
            assertEquals("7", url.queryParameter("event_seq"))
        }
    }

    @Test fun eventCursorFixtureReplaysEveryCaseWithAndroidRules() {
        val file = File(System.getProperty("persona.repo.root"), "spec/fixtures/sync-driver/event_cursor.json")
        assertTrue("fixture missing: $file", file.isFile)
        val cases = JsonCodec.parseToJsonElement(file.readText()).jsonObject.getValue("cases").jsonArray.map { it.jsonObject }
        assertEquals(
            listOf(
                "resumed_stream_and_replay",
                "new_stream_full_and_unnumbered",
                "config_and_credential",
                "empty_stream_hello_never_resumes",
            ),
            cases.map { it.getValue("name").jsonPrimitive.content },
        )
        for (case in cases) {
            val name = case.getValue("name").jsonPrimitive.content
            val events = case.getValue("input").jsonObject.getValue("events").jsonArray
            val expectedStates = case.getValue("expected").jsonArray
            assertEquals("$name checkpoint count", events.size, expectedStates.size)
            var cursor: Pair<String, Long>? = null
            var resumed = false
            var generation = 0L
            var config: Pair<Long?, Long?>? = null
            var background = false
            var socket = "idle"
            events.forEachIndexed { index, eventEl ->
                val event = eventEl.jsonObject
                val kind = event.getValue("kind").jsonPrimitive.content
                when (kind) {
                    "connect" -> {
                        val nextConfig = event.getValue("config").jsonObject.let { c ->
                            c.getValue("hub").jsonPrimitive.longOrNull to c.getValue("credential").jsonPrimitive.longOrNull
                        }
                        if (config == null || config != nextConfig) cursor = null
                        config = nextConfig
                        resumed = false
                        if (!background) {
                            generation++
                            socket = "connecting"
                        } else {
                            socket = "idle"
                        }
                    }
                    "renew_credential" -> {
                        val old = event.getValue("old").jsonPrimitive.longOrNull
                        val next = event.getValue("new").jsonPrimitive.longOrNull
                        val held = config
                        if (held != null && old == held.second && next != held.second) {
                            config = held.first to next
                            if (!background && socket != "idle") {
                                generation++
                                socket = "connecting"
                            }
                        }
                    }
                    "background" -> {
                        background = true
                        resumed = false
                        if (socket != "idle") {
                            generation++
                            socket = "idle"
                        }
                    }
                    "foreground" -> {
                        background = false
                        if (socket == "idle") {
                            generation++
                            socket = "connecting"
                        }
                    }
                    "frame" -> {
                        val frameGeneration = event.getValue("generation").jsonPrimitive.longOrNull
                        if (frameGeneration == generation) {
                            val meta = event.getValue("meta").jsonObject
                            when (meta.getValue("kind").jsonPrimitive.content) {
                                "hello" -> {
                                    val stream = meta["stream"]?.let { it.jsonPrimitive.contentOrNull }
                                    val seq = meta["seq"]?.let { it.jsonPrimitive.longOrNull } ?: 0L
                                    val helloResumed = meta["resumed"]?.let { it.jsonPrimitive.booleanOrNull } == true
                                    val decision = EventStreamRule.resumes(helloResumed, stream, cursor)
                                    cursor = EventStreamRule.afterHello(cursor, stream, seq, decision)
                                    resumed = decision
                                    socket = "connected"
                                }
                                "broadcast" -> {
                                    val seq = meta["seq"]?.let { it.jsonPrimitive.longOrNull }
                                    val held = cursor
                                    if (held != null && seq != null && seq > held.second) cursor = held.first to seq
                                }
                            }
                        }
                    }
                    else -> error("unknown event kind $kind in $name")
                }
                val checkpoint = expectedStates[index].jsonObject
                val state = checkpoint.getValue("state").jsonObject
                val expectedCursor = state["cursor"]?.takeIf { it !is JsonNull }?.jsonObject?.let { c ->
                    c.getValue("stream").jsonPrimitive.content to c.getValue("seq").jsonPrimitive.long
                }
                val label = "$name event $index ($kind)"
                assertEquals("$label cursor", expectedCursor, cursor)
                assertEquals("$label resumed", state.getValue("resumed").jsonPrimitive.boolean, resumed)
                assertEquals("$label generation", state.getValue("generation").jsonPrimitive.long, generation)
                val expectedConfig = state["config"]?.takeIf { it !is JsonNull }?.jsonObject?.let { c ->
                    c.getValue("hub").jsonPrimitive.longOrNull to c.getValue("credential").jsonPrimitive.longOrNull
                }
                assertEquals("$label config", expectedConfig, config)
                assertEquals("$label background", state.getValue("background").jsonPrimitive.boolean, background)
                assertEquals("$label socket", state.getValue("socket").jsonPrimitive.content, socket)
                checkpoint.getValue("actions").jsonArray.forEach { actionEl ->
                    val action = actionEl.jsonObject
                    when (action["kind"]?.jsonPrimitive?.contentOrNull) {
                        "did_connect" -> assertEquals("$label refetch", !resumed, action.getValue("refetch").jsonPrimitive.boolean)
                        "open_socket" -> {
                            val query = action.getValue("query").jsonArray.associate { pairEl ->
                                val pair = pairEl.jsonArray
                                pair[0].jsonPrimitive.content to pair[1].jsonPrimitive.content
                            }
                            val stream = cursor?.takeIf { it.first.isNotEmpty() }?.first
                            assertEquals("$label open stream", stream, query["event_stream"])
                            assertEquals("$label open seq", cursor?.takeIf { it.first.isNotEmpty() }?.second?.toString(), query["event_seq"])
                        }
                    }
                }
            }
        }
    }

    @Test fun freshConnectionEmptyOrMissingStreamHelloNeverResumesAndNextSocketOmitsQuery() = runBlocking {
        val hellos = listOf(
            """{"type":"hello","hub_id":"test-hub","event_stream":"","event_seq":12,"resumed":true}""",
            """{"type":"hello","hub_id":"test-hub","event_seq":12,"resumed":true}""",
        )
        for (body in hellos) {
            val readyResumed = Collections.synchronizedList(mutableListOf<Boolean>())
            Fixture(readyResumed).use { fixture ->
                fixture.hello = { body }
                val first = fixture.start()
                fixture.awaitCondition { readyResumed.size == 1 }
                assertNull(body, first.request.url.queryParameter("event_stream"))
                assertNull(body, first.request.url.queryParameter("event_seq"))
                assertFalse(body, fixture.connection.resumed)
                assertNull(body, fixture.connection.resumePoint)
                assertFalse(body, fixture.connection.lastHello?.resumed == true)
                assertFalse(body, fixture.connection.currentHello.value?.hello?.resumed == true)
                assertEquals(body, listOf(false), readyResumed.toList())
                first.fail()
                fixture.advance(1_000)
                val second = fixture.awaitSocket(2)
                assertNull(body, second.request.url.queryParameter("event_stream"))
                assertNull(body, second.request.url.queryParameter("event_seq"))
                fixture.awaitCondition { readyResumed.size == 2 }
                assertFalse(body, fixture.connection.resumed)
                assertNull(body, fixture.connection.resumePoint)
                assertFalse(body, fixture.connection.lastHello?.resumed == true)
                assertFalse(body, fixture.connection.currentHello.value?.hello?.resumed == true)
                assertEquals(body, listOf(false, false), readyResumed.toList())
            }
        }
    }

    @Test fun emptyStreamResumedHelloClearsEstablishedCursorStartsOverAndOmitsQuery() = runBlocking {
        val readyResumed = Collections.synchronizedList(mutableListOf<Boolean>())
        Fixture(readyResumed).use { fixture ->
            fixture.hello = { """{"type":"hello","hub_id":"test-hub","event_stream":"a","event_seq":7,"resumed":false}""" }
            val first = fixture.start()
            fixture.awaitCondition { readyResumed.size == 1 && fixture.connection.resumePoint == ("a" to 7L) }
            assertFalse(fixture.connection.resumed)
            val stuck = CompletableDeferred<Unit>()
            val got = mutableListOf<String>()
            val watcher = CoroutineScope(StandardTestDispatcher(fixture.scheduler) + Job()).launch {
                fixture.connection.events.collect { event ->
                    got += event::class.simpleName.orEmpty()
                    stuck.await()
                }
            }
            fixture.scheduler.runCurrent()
            try {
                first.receive("""{"event_seq":8,"type":"todos"}""")
                first.receive("""{"event_seq":9,"type":"inbox"}""")
                first.receive("""{"event_seq":10,"type":"inbox"}""")
                fixture.pump(100)
                // The hub announces resumed but sends no stream: the client starts over and refetches.
                fixture.hello = { """{"type":"hello","hub_id":"test-hub","event_stream":"","event_seq":12,"resumed":true}""" }
                first.close(1001, "hub restarting")
                fixture.pump(2_000)
                val second = fixture.awaitSocket(2)
                assertEquals("a", second.request.url.queryParameter("event_stream"))
                assertEquals("10", second.request.url.queryParameter("event_seq"))
                fixture.awaitCondition { readyResumed.size == 2 }
                assertFalse(fixture.connection.resumed)
                assertNull(fixture.connection.resumePoint)
                assertFalse(fixture.connection.lastHello?.resumed == true)
                assertFalse(fixture.connection.currentHello.value?.hello?.resumed == true)
                assertEquals(listOf(false, false), readyResumed.toList())
                stuck.complete(Unit)
                fixture.pump(100)
                // The old socket's queued inbox frame is dropped because this socket started over.
                assertEquals(listOf("TodosEvent", "InboxEvent", "Hello"), got)
                // The empty stream leaves no cursor for the following socket to resume from.
                second.fail()
                fixture.advance(1_000)
                val third = fixture.awaitSocket(3)
                assertNull(third.request.url.queryParameter("event_stream"))
                assertNull(third.request.url.queryParameter("event_seq"))
                fixture.awaitCondition { readyResumed.size == 3 }
                assertFalse(fixture.connection.resumed)
                assertNull(fixture.connection.resumePoint)
                assertEquals(listOf(false, false, false), readyResumed.toList())
            } finally {
                watcher.cancel()
            }
        }
        Unit
    }

    @Test fun mismatchedStreamResumedHelloStartsOverFromTheNewStream() = runBlocking {
        val readyResumed = Collections.synchronizedList(mutableListOf<Boolean>())
        Fixture(readyResumed).use { fixture ->
            fixture.hello = { """{"type":"hello","hub_id":"test-hub","event_stream":"a","event_seq":7,"resumed":false}""" }
            val first = fixture.start()
            fixture.awaitCondition { readyResumed.size == 1 && fixture.connection.resumePoint == ("a" to 7L) }
            fixture.hello = { """{"type":"hello","hub_id":"test-hub","event_stream":"b","event_seq":3,"resumed":true}""" }
            first.fail()
            fixture.advance(1_000)
            val second = fixture.awaitSocket(2)
            assertEquals("a", second.request.url.queryParameter("event_stream"))
            assertEquals("7", second.request.url.queryParameter("event_seq"))
            fixture.awaitCondition { readyResumed.size == 2 && fixture.connection.resumePoint == ("b" to 3L) }
            assertFalse(fixture.connection.resumed)
            assertFalse(fixture.connection.lastHello?.resumed == true)
            assertFalse(fixture.connection.currentHello.value?.hello?.resumed == true)
            assertEquals(listOf(false, false), readyResumed.toList())
            second.receive("""{"event_seq":4,"type":"todos"}""")
            fixture.scheduler.runCurrent()
            fixture.awaitCondition { fixture.connection.resumePoint == ("b" to 4L) }
            second.fail()
            fixture.advance(1_000)
            val third = fixture.awaitSocket(3)
            assertEquals("b", third.request.url.queryParameter("event_stream"))
            assertEquals("4", third.request.url.queryParameter("event_seq"))
        }
        Unit
    }

    @Test fun matchingNonEmptyStreamResumedHelloKeepsCursorAndResumes() = runBlocking {
        val readyResumed = Collections.synchronizedList(mutableListOf<Boolean>())
        Fixture(readyResumed).use { fixture ->
            fixture.hello = { """{"type":"hello","hub_id":"test-hub","event_stream":"a","event_seq":7,"resumed":false}""" }
            val first = fixture.start()
            fixture.awaitCondition { readyResumed.size == 1 && fixture.connection.resumePoint == ("a" to 7L) }
            fixture.hello = { """{"type":"hello","hub_id":"test-hub","event_stream":"a","event_seq":12,"resumed":true}""" }
            first.fail()
            fixture.advance(1_000)
            val second = fixture.awaitSocket(2)
            assertEquals("a", second.request.url.queryParameter("event_stream"))
            assertEquals("7", second.request.url.queryParameter("event_seq"))
            fixture.awaitCondition { readyResumed.size == 2 }
            assertTrue(fixture.connection.resumed)
            assertEquals(true, fixture.connection.lastHello?.resumed)
            assertEquals(true, fixture.connection.currentHello.value?.hello?.resumed)
            assertEquals(listOf(false, true), readyResumed.toList())
            // A resumed hello leaves the cursor to the replay; the broadcasts that follow move it.
            assertEquals("a" to 7L, fixture.connection.resumePoint)
            second.receive("""{"event_seq":8,"type":"todos"}""")
            second.receive("""{"event_seq":9,"type":"inbox"}""")
            fixture.scheduler.runCurrent()
            fixture.awaitCondition { fixture.connection.resumePoint == ("a" to 9L) }
            second.close(1001, "hub restarting")
            fixture.pump(2_000)
            val third = fixture.awaitSocket(3)
            assertEquals("a", third.request.url.queryParameter("event_stream"))
            assertEquals("9", third.request.url.queryParameter("event_seq"))
        }
        Unit
    }

    @Test fun sameSocketRepeatedHellosKeepLiveCursorAndNormalizeDispatchedHello() = runBlocking {
        val readyResumed = Collections.synchronizedList(mutableListOf<Boolean>())
        Fixture(readyResumed).use { fixture ->
            fixture.hello = { """{"type":"hello","hub_id":"test-hub","event_stream":"first","event_seq":11,"resumed":false}""" }
            val socket = fixture.start()
            fixture.awaitCondition { readyResumed.size == 1 && fixture.connection.resumePoint == ("first" to 11L) }
            val hellos = mutableListOf<Hello>()
            val watcher = CoroutineScope(StandardTestDispatcher(fixture.scheduler) + Job()).launch {
                fixture.connection.events.collect { if (it is Hello) hellos += it }
            }
            fixture.scheduler.runCurrent()
            try {
                // A lower full hello on the same stream must not move the live cursor backwards.
                socket.receive("""{"type":"hello","hub_id":"test-hub","event_stream":"first","event_seq":2,"resumed":false}""")
                fixture.scheduler.runCurrent()
                fixture.awaitCondition { hellos.size == 1 }
                assertEquals("first" to 11L, fixture.connection.resumePoint)
                assertEquals(2L, fixture.connection.lastHello?.eventSeq)
                assertEquals(2L, fixture.connection.currentHello.value?.hello?.eventSeq)

                socket.receive("""{"type":"hello","hub_id":"test-hub","event_stream":"first","event_seq":20,"resumed":false}""")
                fixture.scheduler.runCurrent()
                fixture.awaitCondition { hellos.size == 2 }
                assertEquals("first" to 20L, fixture.connection.resumePoint)

                // A mismatched wire resumed=true is dispatched as resumed=false and starts over at the new stream.
                socket.receive("""{"type":"hello","hub_id":"test-hub","event_stream":"second","resumed":true}""")
                fixture.scheduler.runCurrent()
                fixture.awaitCondition { hellos.size == 3 }
                assertEquals("second" to 0L, fixture.connection.resumePoint)
                assertFalse(fixture.connection.resumed)
                assertFalse(fixture.connection.lastHello?.resumed == true)
                assertFalse(fixture.connection.currentHello.value?.hello?.resumed == true)
                assertFalse(hellos.last().resumed == true)

                socket.receive("""{"event_seq":3,"type":"todos"}""")
                fixture.scheduler.runCurrent()
                fixture.awaitCondition { fixture.connection.resumePoint == ("second" to 3L) }

                // An empty stream hello clears the cursor and never reaches listeners as resumed=true.
                socket.receive("""{"type":"hello","hub_id":"test-hub","event_stream":"","event_seq":99,"resumed":true}""")
                fixture.scheduler.runCurrent()
                fixture.awaitCondition { hellos.size == 4 }
                assertNull(fixture.connection.resumePoint)
                assertFalse(fixture.connection.resumed)
                assertFalse(fixture.connection.lastHello?.resumed == true)
                assertFalse(fixture.connection.currentHello.value?.hello?.resumed == true)
                assertFalse(hellos.last().resumed == true)

                // A missing stream hello behaves the same.
                socket.receive("""{"type":"hello","hub_id":"test-hub","event_seq":5,"resumed":true}""")
                fixture.scheduler.runCurrent()
                fixture.awaitCondition { hellos.size == 5 }
                assertNull(fixture.connection.resumePoint)
                assertFalse(fixture.connection.resumed)
                assertFalse(fixture.connection.lastHello?.resumed == true)
                assertFalse(fixture.connection.currentHello.value?.hello?.resumed == true)
                assertFalse(hellos.last().resumed == true)
            } finally {
                watcher.cancel()
            }
        }
        Unit
    }

    @Test fun privateExtensionFramesAndInactiveStreamsDoNotMoveTheCursor() = runBlocking {
        val readyResumed = Collections.synchronizedList(mutableListOf<Boolean>())
        Fixture(readyResumed).use { fixture ->
            fixture.hello = { """{"type":"hello","hub_id":"test-hub","event_stream":"a","event_seq":7,"resumed":false}""" }
            val socket = fixture.start()
            fixture.awaitCondition { readyResumed.size == 1 && fixture.connection.resumePoint == ("a" to 7L) }
            fixture.connection.phoneMessageHandler = { raw -> raw["type"]?.jsonPrimitive?.contentOrNull == "extension_ui_stream" }
            socket.receive("""{"type":"extension_ui_stream","event_seq":300}""")
            fixture.scheduler.runCurrent()
            assertEquals("a" to 7L, fixture.connection.resumePoint)
            assertEquals(7L, lastEventSeqOf(fixture.connection))

            socket.receive("""{"event_seq":8,"type":"todos"}""")
            fixture.scheduler.runCurrent()
            fixture.awaitCondition { fixture.connection.resumePoint == ("a" to 8L) }
            assertEquals(8L, lastEventSeqOf(fixture.connection))

            socket.receive("""{"type":"hello","hub_id":"test-hub","event_stream":"","event_seq":12,"resumed":true}""")
            fixture.scheduler.runCurrent()
            fixture.awaitCondition { fixture.connection.resumePoint == null && lastEventSeqOf(fixture.connection) == 0L }
            assertFalse(fixture.connection.resumed)
            assertFalse(fixture.connection.lastHello?.resumed == true)
            assertFalse(fixture.connection.currentHello.value?.hello?.resumed == true)

            // No active stream: a numbered frame leaves no dirty sequence behind.
            socket.receive("""{"event_seq":77,"type":"todos"}""")
            fixture.scheduler.runCurrent()
            assertNull(fixture.connection.resumePoint)
            assertEquals(0L, lastEventSeqOf(fixture.connection))

            socket.receive("""{"type":"hello","hub_id":"test-hub","event_stream":"c","event_seq":5,"resumed":false}""")
            fixture.scheduler.runCurrent()
            fixture.awaitCondition { fixture.connection.resumePoint == ("c" to 5L) }
            assertEquals(5L, lastEventSeqOf(fixture.connection))
        }
        Unit
    }

    @Test fun eventCursorEmptyStreamFixtureReplaysOnLiveConnection() = runBlocking {
        val testCase = fixtureCase("empty_stream_hello_never_resumes")
        val events = testCase.getValue("input").jsonObject.getValue("events").jsonArray.map { it.jsonObject }
        val expected = testCase.getValue("expected").jsonArray.map { it.jsonObject.getValue("state").jsonObject }
        val readyResumed = Collections.synchronizedList(mutableListOf<Boolean>())
        Fixture(readyResumed).use { fixture ->
            val firstMeta = events[1].getValue("meta").jsonObject
            fixture.hello = { helloWire(firstMeta) }
            val socket = fixture.start()
            fixture.awaitCondition { readyResumed.size == 1 }
            assertEquals(expectedCursorOf(expected[1]), fixture.connection.resumePoint)
            assertEquals(expected[1].getValue("resumed").jsonPrimitive.boolean, fixture.connection.resumed)
            assertFalse(fixture.connection.lastHello?.resumed == true)
            assertFalse(fixture.connection.currentHello.value?.hello?.resumed == true)
            for (index in 2 until events.size) {
                val meta = events[index].getValue("meta").jsonObject
                socket.receive(helloWire(meta))
                fixture.scheduler.runCurrent()
                val state = expected[index]
                val cursor = expectedCursorOf(state)
                val resumed = state.getValue("resumed").jsonPrimitive.boolean
                fixture.awaitCondition { fixture.connection.resumePoint == cursor && fixture.connection.resumed == resumed }
                assertEquals(expectedCursorOf(state), fixture.connection.resumePoint)
                assertEquals(resumed, fixture.connection.resumed)
                if (meta["resumed"]?.jsonPrimitive?.booleanOrNull == true) {
                    assertFalse(fixture.connection.lastHello?.resumed == true)
                    assertFalse(fixture.connection.currentHello.value?.hello?.resumed == true)
                }
            }
            assertEquals(listOf(false), readyResumed.toList())
        }
        Unit
    }

    @Test fun eventCursorNewStreamFixtureReplaysOnLiveConnection() = runBlocking {
        val testCase = fixtureCase("new_stream_full_and_unnumbered")
        val events = testCase.getValue("input").jsonObject.getValue("events").jsonArray.map { it.jsonObject }
        val expected = testCase.getValue("expected").jsonArray.map { it.jsonObject.getValue("state").jsonObject }
        val readyResumed = Collections.synchronizedList(mutableListOf<Boolean>())
        Fixture(readyResumed).use { fixture ->
            fixture.hello = { helloWire(events[1].getValue("meta").jsonObject) }
            val socket = fixture.start()
            fixture.awaitCondition { readyResumed.size == 1 && fixture.connection.resumePoint == ("first" to 11L) }
            assertEquals(expectedCursorOf(expected[1]), fixture.connection.resumePoint)
            assertEquals(expected[1].getValue("resumed").jsonPrimitive.boolean, fixture.connection.resumed)
            for (index in 2..8) {
                val meta = events[index].getValue("meta").jsonObject
                when (meta.getValue("kind").jsonPrimitive.content) {
                    "hello" -> socket.receive(helloWire(meta))
                    "broadcast" -> socket.receive("""{"type":"todos","event_seq":${meta.getValue("seq").jsonPrimitive.long}}""")
                }
                fixture.scheduler.runCurrent()
                val state = expected[index]
                val cursor = expectedCursorOf(state)
                val resumed = state.getValue("resumed").jsonPrimitive.boolean
                fixture.awaitCondition { fixture.connection.resumePoint == cursor && fixture.connection.resumed == resumed }
                assertEquals(expectedCursorOf(state), fixture.connection.resumePoint)
                assertEquals(resumed, fixture.connection.resumed)
                if (meta["resumed"]?.jsonPrimitive?.booleanOrNull == true) {
                    assertFalse(fixture.connection.lastHello?.resumed == true)
                    assertFalse(fixture.connection.currentHello.value?.hello?.resumed == true)
                }
            }
            // The final same-config reconnect opens without a resume query because the cursor is null.
            fixture.hello = { """{"type":"hello","hub_id":"test-hub","features":[]}""" }
            socket.fail()
            fixture.advance(1_000)
            val second = fixture.awaitSocket(2)
            assertNull(second.request.url.queryParameter("event_stream"))
            assertNull(second.request.url.queryParameter("event_seq"))
            fixture.awaitCondition { readyResumed.size == 2 }
            assertNull(fixture.connection.resumePoint)
            assertFalse(fixture.connection.resumed)
            assertEquals(listOf(false, false), readyResumed.toList())
        }
        Unit
    }

    @Test fun diagnosticRejectionNormalizesLastHelloWithoutResuming() = runBlocking {
        Fixture().use { fixture ->
            fixture.hello = { """{"type":"hello","event_stream":"","resumed":true,"features":[],"min_client_protocol":99}""" }
            fixture.start()
            fixture.awaitCondition { fixture.connection.lastHello != null }
            assertFalse(fixture.connection.lastHello?.resumed == true)
            assertNull(fixture.connection.currentHello.value)
            assertNull(fixture.connection.resumePoint)
            assertFalse(fixture.connection.resumed)
        }
        Unit
    }

    private fun fixtureCase(name: String): JsonObject {
        val file = File(System.getProperty("persona.repo.root"), "spec/fixtures/sync-driver/event_cursor.json")
        assertTrue("fixture missing: $file", file.isFile)
        val cases = JsonCodec.parseToJsonElement(file.readText()).jsonObject.getValue("cases").jsonArray.map { it.jsonObject }
        return cases.first { it.getValue("name").jsonPrimitive.content == name }
    }

    private fun helloWire(meta: JsonObject): String = buildJsonObject {
        put("type", "hello")
        put("hub_id", "test-hub")
        meta["stream"]?.let { put("event_stream", it.jsonPrimitive.content) }
        meta["seq"]?.let { put("event_seq", it.jsonPrimitive.long) }
        meta["resumed"]?.let { put("resumed", it.jsonPrimitive.boolean) }
    }.toString()

    private fun expectedCursorOf(state: JsonObject): Pair<String, Long>? =
        state["cursor"]?.takeIf { it !is JsonNull }?.jsonObject?.let { cursor ->
            cursor.getValue("stream").jsonPrimitive.content to cursor.getValue("seq").jsonPrimitive.long
        }

    private fun lastEventSeqOf(connection: OkHttpHubConnection): Long {
        val field = OkHttpHubConnection::class.java.getDeclaredField("lastEventSeq")
        field.isAccessible = true
        return (field.get(connection) as java.util.concurrent.atomic.AtomicLong).get()
    }

    private class Fixture(
        private val readyResumed: MutableList<Boolean> = Collections.synchronizedList(mutableListOf()),
    ) : AutoCloseable {
        val scheduler = TestCoroutineScheduler()
        val sockets = mutableListOf<FakeSocket>()
        @Volatile var hello: () -> String = { """{"type":"hello","hub_id":"test-hub","features":[]}""" }
        private val server = MockWebServer().apply {
            dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest) = if (request.path == "/api/v1/managers") {
                    MockResponse().setBody("""{"managers":[],"default":"manager-a"}""")
                } else MockResponse().setBody("""{"ok":true,"hub_id":"test-hub"}""")
            }
            start(InetAddress.getLoopbackAddress(), 0)
        }
        val connection = OkHttpHubConnection(
            HubConnectionConfig("test-hub", null, "test-token", listOf(Endpoint(server.url("/").toString(), "lan")), "test"),
            HubNetwork("test-network", transport = HubNetworkTransport.Wifi), dispatcher = StandardTestDispatcher(scheduler),
            clockMillis = { scheduler.currentTime },
            onReady = { ready -> readyResumed += ready.resumed },
            webSocketFactory = object : WebSocket.Factory {
                override fun newWebSocket(request: Request, listener: WebSocketListener): WebSocket {
                    val socket = FakeSocket(request, listener)
                    synchronized(sockets) { sockets += socket }
                    listener.onOpen(socket, Response.Builder().request(request).protocol(Protocol.HTTP_1_1)
                        .code(101).message("Switching Protocols").build())
                    socket.receive(hello())
                    return socket
                }
            },
        )

        suspend fun start() = awaitSocket(1)

        suspend fun awaitSocket(count: Int): FakeSocket {
            withTimeout(5000) {
                while (sockets.size < count) {
                    scheduler.runCurrent()
                    delay(10)
                }
            }
            repeat(5) {
                scheduler.runCurrent()
                delay(5)
            }
            return sockets.last()
        }

        suspend fun awaitCondition(condition: () -> Boolean) {
            withTimeout(5000) {
                while (!condition()) {
                    scheduler.runCurrent()
                    delay(10)
                }
            }
            scheduler.runCurrent()
        }

        fun advance(millis: Long) {
            scheduler.advanceTimeBy(millis)
            scheduler.runCurrent()
        }

        suspend fun pump(millis: Long) {
            var left = millis
            while (left > 0) {
                val step = minOf(50L, left)
                scheduler.advanceTimeBy(step)
                repeat(4) {
                    scheduler.runCurrent()
                    delay(3)
                }
                left -= step
            }
            scheduler.runCurrent()
        }

        override fun close() {
            connection.close()
            scheduler.runCurrent()
            server.close()
        }
    }

    private class FakeSocket(val request: Request, private val listener: WebSocketListener) : WebSocket {
        val sent = mutableListOf<JsonObject>()
        @Volatile var cancelled = false
        fun receive(text: String) = listener.onMessage(this, text)
        fun fail() = listener.onFailure(this, IOException("connection reset"), null)
        override fun request() = request
        override fun queueSize() = 0L
        override fun send(text: String): Boolean {
            sent += JsonCodec.parseToJsonElement(text).jsonObject
            return true
        }
        override fun send(bytes: ByteString) = true
        override fun close(code: Int, reason: String?): Boolean {
            if (reason != null) listener.onClosing(this, code, reason)
            return true
        }
        override fun cancel() {
            cancelled = true
        }
    }
}
